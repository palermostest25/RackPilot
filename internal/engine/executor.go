// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// OutletController switches commissioned outlets. Implemented by the UPS
// manager (NUT outlet commands) and by the simulator.
type OutletController interface {
	Off(ctx context.Context, o model.Outlet) error
	On(ctx context.Context, o model.Outlet) error
	State(ctx context.Context, o model.Outlet) (string, error) // on | off | unknown
}

// OutletMeter is implemented by controllers that can read an outlet's
// present draw (metering smart plugs).
type OutletMeter interface {
	PowerW(ctx context.Context, o model.Outlet) (float64, error)
}

// Config tunes the executor.
type Config struct {
	PollInterval         time.Duration
	EvidenceMaxAge       time.Duration
	SilentAfterAck       time.Duration // agent-only systems: silence after ack
	StartFallbackAfter   time.Duration
	IndependentHosts     bool
	RecoverBlockedGuests bool
	GuestBootGrace       time.Duration // 0 delegates ordinary guest startup to Proxmox
	ReadinessTimeout     time.Duration
	MaxParallel          int
	ContinueIndependent  bool
	// HostTaskWait is how long a due shutdown waits for a running host task,
	// such as a backup, before it gives up.
	HostTaskWait time.Duration
	// IdleNAS lets a NAS shut down when its host stays on and nothing uses it.
	IdleNAS bool
}

// Executor runs jobs durably.
type Executor struct {
	St      *store.Store
	Bus     *events.Bus
	Reg     *adapters.Registry
	Obs     *Observer
	Outlets OutletController
	// Armed reports the global automation master switch.
	Armed func() bool
	// Cfg returns current configuration (settings may change at runtime).
	Cfg func() Config
	Now func() time.Time

	// Configure these callbacks before Start.
	Suppressed       func(ids []string) bool
	MainsOK          func(model.Domain) bool
	WarningDelivered func(ctx context.Context, jobID string) bool
	// Guests reconciles registered guests with the hypervisor.
	Guests SyncGuests

	// Serialize admission, operator changes and intent commits. Never hold
	// this lock across a power command.
	control sync.Mutex
	stopped bool
	mu      sync.Mutex
	running map[string]context.CancelFunc
	wake    map[string]chan struct{}
	wg      sync.WaitGroup
	base    context.Context
}

// NewExecutor creates an executor.
func NewExecutor(st *store.Store, bus *events.Bus, reg *adapters.Registry, obs *Observer) *Executor {
	return &Executor{St: st, Bus: bus, Reg: reg, Obs: obs, Now: time.Now, running: map[string]context.CancelFunc{}, wake: map[string]chan struct{}{},
		Armed: func() bool { return false },
		Cfg: func() Config {
			return Config{PollInterval: 5 * time.Second, EvidenceMaxAge: 60 * time.Second, SilentAfterAck: 30 * time.Second, StartFallbackAfter: 180 * time.Second, GuestBootGrace: 5 * time.Minute, ReadinessTimeout: 600 * time.Second, MaxParallel: 4, ContinueIndependent: true}
		}}
}

// Start resumes active jobs after a controller restart. Steps whose request
// may or may not have been sent become "unknown" and are never re-sent
// automatically.
func (e *Executor) Start(ctx context.Context, catchUp time.Duration) error {
	e.control.Lock()
	defer e.control.Unlock()
	e.mu.Lock()
	if e.base != nil || len(e.running) > 0 || e.stopped {
		e.mu.Unlock()
		return errors.New("executor already started or stopped")
	}
	e.base = ctx
	e.mu.Unlock()
	active, err := queryJobs(ctx, e.St, "WHERE state IN ('pending','running','blocked')")
	if err != nil {
		return err
	}
	for _, a := range active {
		j, err := LoadJob(ctx, e.St, a.ID)
		if err != nil {
			return err
		}
		window := catchUp
		if j.Meta.ScheduleID != "" {
			if sc, err := store.Get[model.Schedule](ctx, e.St, store.KindSchedule, j.Meta.ScheduleID); err == nil && sc.CatchUpMin > 0 {
				window = time.Duration(sc.CatchUpMin) * time.Minute
			}
		}
		if (j.State == JobPending || j.State == JobRunning) && !IssuedAny(j) && j.Priority < PrioOutage && j.OccurrenceKey != "" && !j.NotBefore.IsZero() && j.Kind == "shutdown" && e.Now().Sub(j.NotBefore) > window {
			_ = SetJobState(ctx, e.St, j.ID, JobCancelled, "missed: controller was not running at the scheduled time (outside catch-up window)", nil, nil)
			e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "job.missed", JobID: j.ID, Message: "scheduled job missed while the controller was down; skipped (no surprise late shutdown)"})
			continue
		}
		changed := false
		for i := range j.Steps {
			if j.Steps[i].State == StepIssuing {
				j.Steps[i].State = StepUnknown
				j.Steps[i].LastError = "controller restarted while this request was being sent: outcome unknown, not re-sent automatically"
				if err := SaveStep(ctx, e.St, j.Steps[i]); err != nil {
					return err
				}
				changed = true
			}
		}
		if j.Priority >= PrioOutage {
			j.Meta.Hold = true
			if err := SetJobState(ctx, e.St, j.ID, j.State, "", &j.Meta, nil); err != nil {
				return err
			}
		}
		e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "job.reconcile", JobID: j.ID, Message: fmt.Sprintf("controller restart: reconciling %s job (%s)", j.Kind, j.State), Detail: map[string]any{"unknown_steps": changed, "held_for_fresh_telemetry": j.Meta.Hold}})
		e.launch(j.ID)
	}
	return nil
}

// Wait blocks until all job goroutines exit (shutdown/tests).
func (e *Executor) Wait() { e.wg.Wait() }

func (e *Executor) launch(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopped {
		return
	}
	if _, ok := e.running[id]; ok {
		e.poke(id)
		return
	}
	base := e.base
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	e.running[id] = cancel
	e.wake[id] = make(chan struct{}, 1)
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer cancel()
		defer func() {
			e.mu.Lock()
			again := len(e.wake[id]) > 0 && ctx.Err() == nil
			delete(e.running, id)
			delete(e.wake, id)
			e.mu.Unlock()
			if again {
				e.launch(id)
			}
		}()
		e.run(ctx, id)
	}()
}

func (e *Executor) poke(id string) {
	if ch, ok := e.wake[id]; ok {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Poke wakes a job loop (after operator actions), starting it if needed.
func (e *Executor) Poke(id string) {
	e.mu.Lock()
	_, ok := e.running[id]
	if ok {
		e.poke(id)
	}
	e.mu.Unlock()
	if !ok {
		e.launch(id)
	}
}

// Stop cancels all job loops (process shutdown; state stays durable).
func (e *Executor) Stop() {
	e.mu.Lock()
	e.stopped = true
	for _, c := range e.running {
		c()
	}
	e.mu.Unlock()
	e.wg.Wait()
}

func (e *Executor) sleep(ctx context.Context, id string, d time.Duration) {
	e.mu.Lock()
	ch := e.wake[id]
	e.mu.Unlock()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	case <-ch:
	}
}

func (e *Executor) run(ctx context.Context, id string) {
	var lastIssue time.Time
	checkedTasks, waited, replans := false, false, 0
	current := false
	for ctx.Err() == nil {
		cfg := e.Cfg()
		if cfg.PollInterval <= 0 {
			cfg.PollInterval = time.Second
		}
		j, err := LoadJob(ctx, e.St, id)
		if err != nil {
			return
		}
		switch j.State {
		case JobCompleted, JobFailed, JobCancelled, JobAborted:
			return
		case JobPending:
			wait := j.NotBefore.Sub(e.Now())
			if wait > 0 {
				if wait > cfg.PollInterval*6 {
					wait = cfg.PollInterval * 6
				}
				e.sleep(ctx, id, wait)
				continue
			}
			sync := !j.DryRun && j.Kind == "shutdown" && j.Meta.ScheduleID != "" && !j.Meta.TestRun && e.Guests != nil
			if sync && !current {
				current = true
				replans++
				e.replan(ctx, id)
				continue
			}
			// Re-evaluate after suspend or an NTP correction. Serialize the
			// transition with delay, advance and cancel.
			e.control.Lock()
			if sync && replans < 3 && !e.planCurrent(ctx, j) {
				// The guest list changed between planning and this lock.
				e.control.Unlock()
				current = false
				continue
			}
			now := e.Now()
			state, summary, finished := JobRunning, "", int64(0)
			if j.Kind == "shutdown" && j.Meta.CatchUpSec != nil {
				window := time.Duration(*j.Meta.CatchUpSec) * time.Second
				// A zero catch-up setting still permits normal timer jitter.
				if now.Sub(j.NotBefore) > max(window, time.Second) || j.Meta.WakeAt != nil && !now.Before(*j.Meta.WakeAt) {
					state, summary, finished = JobCancelled, "missed: shutdown window expired", ms(now)
				}
			}
			res, err := e.St.DB.ExecContext(ctx, "UPDATE jobs SET state=?,updated_at=?,summary=?,finished_at=? WHERE id=? AND state=? AND not_before=? AND not_before<=?", state, ms(now), summary, finished, id, JobPending, ms(j.NotBefore), ms(now))
			e.control.Unlock()
			if err != nil {
				return
			}
			if n, _ := res.RowsAffected(); n != 1 {
				continue
			}
			if state == JobCancelled {
				e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "job.missed", JobID: id, Message: summary})
				return
			}
			e.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "job.started", JobID: id, Message: fmt.Sprintf("%s job started: %s", j.Kind, j.Reason)})
			continue
		}
		if j.Meta.Hold {
			e.sleep(ctx, id, cfg.PollInterval)
			continue
		}
		inv, err := LoadInventory(ctx, e.St)
		if err != nil {
			e.sleep(ctx, id, cfg.PollInterval)
			continue
		}
		if !checkedTasks && j.State == JobRunning && !j.DryRun && j.Kind == "shutdown" && j.Priority == PrioScheduled && !j.Meta.Stopping {
			if err := e.checkNodeTasks(ctx, inv, j); err != nil {
				if ctx.Err() != nil {
					return
				}
				if !j.Meta.TestRun && e.Now().Sub(j.NotBefore) < cfg.HostTaskWait {
					if !waited {
						waited = true
						e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "job.waiting", JobID: id, Message: fmt.Sprintf("Shutdown is waiting up to %d min before stopping any guest. %s", int(cfg.HostTaskWait.Minutes()), err)})
					}
					e.sleep(ctx, id, cfg.PollInterval*2)
					continue
				}
				e.control.Lock()
				current, loadErr := LoadJob(ctx, e.St, id)
				if loadErr == nil && current.State == JobRunning && !current.Meta.Stopping {
					msg := "Shutdown cancelled before stopping guests. " + err.Error()
					if e.abortPending(ctx, id, msg) == nil {
						e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "job.aborted", JobID: id, Message: msg})
					}
				}
				e.control.Unlock()
				return
			}
			checkedTasks = true
		}
		e.tick(ctx, j, inv, cfg, &lastIssue)
		e.releaseNAS(ctx, id, cfg)
		if done := e.finishIfDone(ctx, id); done {
			return
		}
		e.sleep(ctx, id, cfg.PollInterval)
	}
}

// tick advances every step once.
func (e *Executor) tick(ctx context.Context, j *Job, inv *Inventory, cfg Config, lastIssue *time.Time) {
	byIdx := map[int]*Step{}
	for i := range j.Steps {
		byIdx[j.Steps[i].Idx] = &j.Steps[i]
	}
	inflight := 0
	for _, s := range j.Steps {
		if s.IssuedAt.After(*lastIssue) {
			*lastIssue = s.IssuedAt
		}
		if s.State == StepIssued || s.State == StepIssuing || s.State == StepManual {
			inflight++
		}
	}
	maxPar := cfg.MaxParallel
	if j.Meta.MaxParallel > 0 {
		maxPar = j.Meta.MaxParallel
	}
	if maxPar <= 0 {
		maxPar = 4
	}
	stagger := time.Duration(j.Meta.StaggerSec) * time.Second
	for i := range j.Steps {
		s := &j.Steps[i]
		switch s.State {
		case StepPending:
			if ctx.Err() != nil {
				return
			}
			if j.Meta.Stopping {
				s.State = StepAborted
				_ = SaveStep(ctx, e.St, *s)
				continue
			}
			ready, blockedBy := true, ""
			for _, d := range s.Depends {
				if s.Override && s.Action == ActShutdown {
					break // an idle NAS: proven again right before the request
				}
				ds := byIdx[d]
				if ds == nil {
					ready, blockedBy = false, "missing dependency"
					continue
				}
				if until := graceUntil(inv, j, s, ds); !until.IsZero() {
					// Watch even while another load is still shutting down.
					if s.Action == ActOutletOff && s.Deadline.IsZero() && e.Obs.Observe(ctx, inv, inv.Systems[ds.SystemID]).State != model.StateUnreachable {
						blockedBy = ds.Name + " is no longer silent"
					}
					if s.Action == ActShutdown {
						if e.Obs.Observe(ctx, inv, inv.Systems[ds.SystemID]).State != model.StateUnreachable {
							blockedBy = ds.Name + " is no longer silent"
						} else if e.Now().Before(until) {
							ready = false
							if s.LastError == "" {
								s.LastError = "waiting for the shared plug grace period after " + ds.Name + " stopped answering"
								_ = SaveStep(ctx, e.St, *s)
							}
						}
					}
					continue // issueOutlet independently checks all feeds before switching
				}
				if j.Kind == "startup" {
					// Starting is best effort and ordered, never gated: wait
					// only while the earlier system is still being started. A
					// blocked, failed, skipped or unknown one never holds the
					// rest back, and an operator "Start now" waits for nothing.
					if !s.Override && startInProgress(ds) {
						ready = false
					}
					continue
				}
				if !ds.Succeeded() || (ds.State == StepSimulated && !j.DryRun) {
					ready = false
					if ds.Terminal() || ds.State == StepUnknown {
						blockedBy = ds.Name + " (" + ds.State + ")"
					}
				}
			}
			if blockedBy != "" {
				s.State, s.BlockedBy = StepBlocked, "waiting on "+blockedBy
				_ = SaveStep(ctx, e.St, *s)
				e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "step.blocked", JobID: j.ID, Target: s.SystemID, Message: fmt.Sprintf("%s %s blocked: %s", s.Action, s.Name, s.BlockedBy)})
				continue
			}
			if !ready || inflight >= maxPar || groupBusy(inv, j, s) {
				continue
			}
			if !s.Deadline.IsZero() && e.Now().Before(s.Deadline) {
				continue // retry backoff
			}
			if j.Kind == "startup" && stagger > 0 && !lastIssue.IsZero() && e.Now().Sub(*lastIssue) < stagger && !j.DryRun {
				continue
			}
			e.issue(ctx, j, inv, s, cfg)
			if s.State == StepIssued || s.State == StepManual || (s.Action == ActOutletOn && s.State == StepDone) {
				inflight++
				*lastIssue = e.Now()
			}
		case StepIssued, StepManual:
			e.verify(ctx, j, inv, s, cfg)
		case StepIssuing, StepUnknown:
			// A worker never polls concurrently with its own adapter call. A
			// leftover issuing state means the result could not be journalled.
			e.reconcileUnknown(ctx, j, inv, s, cfg)
		}
	}
}

func (e *Executor) finishIfDone(ctx context.Context, id string) bool {
	e.control.Lock()
	defer e.control.Unlock()
	j, err := LoadJob(ctx, e.St, id)
	if err != nil {
		return true
	}
	if j.State == JobCompleted || j.State == JobFailed || j.State == JobCancelled || j.State == JobAborted {
		return true
	}
	counts := map[string]int{}
	open := 0
	for _, s := range j.Steps {
		counts[s.State]++
		if !s.Terminal() {
			open++
		}
	}
	if open > 0 {
		if counts[StepBlocked] > 0 && j.State != JobBlocked {
			_ = SetJobState(ctx, e.St, id, JobBlocked, "", nil, nil)
		}
		return false
	}
	var parts []string
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
	}
	summary := strings.Join(parts, ", ")
	state := JobCompleted
	sev := model.SevNotice
	if len(j.Steps) == 0 && j.Kind == "startup" && j.Meta.ParentJobID != "" && !j.DryRun {
		msg := "No eligible startup steps. Check the paired shutdown and guest states."
		if err := SetJobState(ctx, e.St, id, JobFailed, msg, nil, nil); err != nil {
			return false
		}
		e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "job.failed", JobID: id, Message: msg})
		return true
	}
	if j.Meta.Stopping || counts[StepAborted] > 0 {
		return SetJobState(ctx, e.St, id, JobAborted, summary, nil, nil) == nil
	}
	if j.Meta.TestRun && j.Kind == "shutdown" && (counts[StepBlocked]+counts[StepFailed]+counts[StepSkipped] > 0) {
		// Freeze the failed test before restoring what it actually stopped.
		if err := SetJobState(ctx, e.St, id, JobFailed, summary, nil, nil); err != nil {
			return false
		}
		e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "job.failed", JobID: id, Message: "Test interrupted. Restoring successfully stopped systems. " + summary})
		return true
	}
	if counts[StepBlocked] > 0 {
		// Blocked jobs stay open for operator retry/skip. A job already marked
		// blocked while other steps were still running has no summary yet: it
		// still needs one, and its notification.
		if j.State != JobBlocked || j.Summary == "" {
			_ = SetJobState(ctx, e.St, id, JobBlocked, summary, nil, nil)
			e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "job.blocked", JobID: id, Message: fmt.Sprintf("%s job needs attention: %s", j.Kind, summary)})
		}
		return true
	}
	if counts[StepFailed] > 0 {
		state, sev = JobFailed, model.SevWarning
	}
	_ = SetJobState(ctx, e.St, id, state, summary, nil, nil)
	prefix := ""
	if j.DryRun {
		prefix = "Dry run "
	}
	e.Bus.Emit(ctx, events.Event{Severity: sev, Category: "job." + state, JobID: id, Message: fmt.Sprintf("%s%s job %s: %s", prefix, j.Kind, state, summary)})
	return true
}

// IssuedAny reports whether any step of a job sent a request.
func IssuedAny(j *Job) bool {
	for _, s := range j.Steps {
		if s.Attempts > 0 || s.State == StepIssuing || s.State == StepIssued || s.State == StepUnknown || s.State == StepDone || s.State == StepDoneUnverified || s.State == StepManual {
			return true
		}
	}
	return false
}
