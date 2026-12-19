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
	"github.com/palermostest25/RackPilot/internal/adapters/probe"
	"github.com/palermostest25/RackPilot/internal/adapters/proxmox"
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
	PollInterval        time.Duration
	EvidenceMaxAge      time.Duration
	SilentAfterAck      time.Duration // agent-only systems: silence after ack
	StartFallbackAfter  time.Duration
	IndependentHosts    bool
	GuestBootGrace      time.Duration // startup: let the hypervisor start its own guests first; 0 = never start guests
	ReadinessTimeout    time.Duration
	MaxParallel         int
	ContinueIndependent bool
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

// JobSpec describes a job to create.
type JobSpec struct {
	Kind          string // shutdown | startup
	Targets       []string
	Outlets       []string // startup: outlets to restore
	Reason        string
	RequestedBy   string
	Priority      int
	DryRun        bool
	OccurrenceKey string
	NotBefore     time.Time
	Meta          JobMeta
	PlanOpts      PlanOptions
}

// ErrConflict is returned when an opposing job is active.
var ErrConflict = errors.New("conflicting job active")

// StartupOptions applies the same policy to previews and live jobs.
func (c Config) StartupOptions(opt PlanOptions) PlanOptions {
	opt.IndependentHosts = c.IndependentHosts
	opt.ProxmoxOwnsGuests = c.GuestBootGrace <= 0
	return opt
}

// Create admits the entire expanded plan or refuses it on conflict.
func (e *Executor) Create(ctx context.Context, spec JobSpec) (*Job, error) {
	e.control.Lock()
	defer e.control.Unlock()
	if spec.Kind != "shutdown" && spec.Kind != "startup" {
		return nil, errors.New("unknown job kind")
	}
	inv, err := LoadInventory(ctx, e.St)
	if err != nil {
		return nil, err
	}
	targets := spec.Targets
	if spec.PlanOpts.Observed == nil {
		spec.PlanOpts.Observed = e.Obs.States(inv.SortedIDs())
	}
	var plan *Plan
	if spec.Kind == "startup" {
		opts := e.Cfg().StartupOptions(spec.PlanOpts)
		if opts.IndependentHosts && spec.Priority == PrioScheduled && len(spec.Outlets) == 0 {
			spec.Meta.StaggerSec = 0
		}
		plan, err = BuildStartupPlan(inv, targets, spec.Outlets, opts)
	} else {
		spec.PlanOpts.OutletCut = spec.Meta.OutletCut
		plan, err = BuildShutdownPlan(inv, targets, spec.PlanOpts)
	}
	if err != nil {
		return nil, err
	}
	dry := spec.DryRun || !e.Armed()
	if spec.Meta.TestRun && (dry || spec.Meta.OutletCut || len(spec.Outlets) > 0 || len(plan.Excluded) > 0) {
		return nil, errors.New("test plan changed or disarmed")
	}
	var supersede []string
	if !dry {
		active, err := queryJobs(ctx, e.St, "WHERE state IN ('pending','running','blocked') AND dry_run=0")
		if err != nil {
			return nil, err
		}
		scope := map[string]bool{}
		for _, step := range plan.Steps {
			scope[step.SystemID] = true
			if step.Action == ActOutletOn || step.Action == ActOutletOff {
				for _, l := range inv.LoadsOn(step.SystemID) {
					scope[l] = true
				}
			}
		}
		for _, a := range active {
			full, err := LoadJob(ctx, e.St, a.ID)
			if err != nil {
				return nil, err
			}
			conflict := false
			for _, st := range full.Steps {
				if st.Terminal() && a.State == JobBlocked && (a.ID == spec.Meta.ParentJobID || st.State == StepSkipped || st.State == StepAborted) {
					continue
				}
				overlap := scope[st.SystemID]
				if st.Action == ActOutletOff || st.Action == ActOutletOn {
					for _, l := range inv.LoadsOn(st.SystemID) {
						overlap = overlap || scope[l]
					}
				}
				if !overlap {
					continue
				}
				if a.Priority >= spec.Priority || (a.Kind != spec.Kind && spec.Priority < PrioOutage) || (!st.Terminal() && st.State != StepPending) {
					return nil, fmt.Errorf("%w: %s job %s for %s", ErrConflict, a.Kind, a.ID, st.Name)
				}
				conflict = true
			}
			if conflict {
				supersede = append(supersede, a.ID)
			}
		}
	}
	spec.Meta.IncludePaused = spec.PlanOpts.IncludePaused
	now := e.Now().UTC()
	j := &Job{ID: store.NewID("job"), Kind: spec.Kind, OccurrenceKey: spec.OccurrenceKey, State: JobRunning, DryRun: dry,
		Reason: spec.Reason, Priority: spec.Priority, RequestedBy: spec.RequestedBy, PolicyVersion: 1, CreatedAt: now, UpdatedAt: now,
		NotBefore: spec.NotBefore, Meta: spec.Meta, Plan: *plan}
	if j.Meta.Snapshot == nil {
		j.Meta.Snapshot = plan.Snapshot
	}
	if !spec.NotBefore.IsZero() && spec.NotBefore.After(now) {
		j.State = JobPending
	}
	for _, ps := range plan.Steps {
		st := Step{JobID: j.ID, Idx: ps.Idx, Stage: ps.Stage, SystemID: ps.SystemID, Name: ps.Name, Action: ps.Action, State: StepPending, MaxAttempts: ps.MaxAttempts, Depends: ps.Depends, TimeoutSec: ps.TimeoutSec}
		if st.MaxAttempts <= 0 {
			st.MaxAttempts = 1
		}
		if ps.Blocked != "" {
			st.State, st.BlockedBy = StepBlocked, ps.Blocked
		}
		j.Steps = append(j.Steps, st)
	}
	j.Meta.InventoryHash = inventoryHash(inv, j)
	if err := InsertJob(ctx, e.St, j); err != nil {
		return nil, err
	}
	for _, id := range supersede {
		if err := e.abortPending(ctx, id, "superseded by higher-priority job "+j.ID); err != nil {
			_ = SetJobState(ctx, e.St, j.ID, JobCancelled, "failed to supersede previous job", nil, nil)
			return nil, err
		}
	}
	mode := "armed"
	if j.DryRun {
		mode = "dry run"
	}
	e.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "job.created", Actor: spec.RequestedBy, JobID: j.ID, Target: j.Kind,
		Message: fmt.Sprintf("%s job created (%s): %s", j.Kind, mode, spec.Reason),
		Detail:  map[string]any{"steps": len(j.Steps), "excluded": len(plan.Excluded), "not_before": spec.NotBefore, "plan": plan.Describe()}})
	e.launch(j.ID)
	return j, nil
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
		if (j.State == JobPending || (j.State == JobRunning && !IssuedAny(j))) && j.Priority < PrioOutage && j.OccurrenceKey != "" && !j.NotBefore.IsZero() && !(j.Kind == "startup" && j.Meta.TestRun) && e.Now().Sub(j.NotBefore) > window {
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
			res, err := e.St.DB.ExecContext(ctx, "UPDATE jobs SET state=?,updated_at=? WHERE id=? AND state=? AND not_before=?", JobRunning, e.Now().UnixMilli(), id, JobPending, ms(j.NotBefore))
			if err != nil {
				return
			}
			if n, _ := res.RowsAffected(); n != 1 {
				continue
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
		e.tick(ctx, j, inv, cfg, &lastIssue)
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

const guestWaitDetail = "waiting for Proxmox to start it on boot"

// startInProgress reports whether an earlier startup step may still change
// by itself (pending, sent, or being sent).
func startInProgress(s *Step) bool {
	switch s.State {
	case StepPending, StepIssuing, StepIssued:
		return true
	}
	return false
}

func (e *Executor) methods(s model.System, action Action) []model.Method {
	if action == ActStart {
		return s.MethodsFor(model.RoleStart)
	}
	return s.MethodsFor(model.RoleShutdown)
}

func (e *Executor) wantState(a Action) model.PowerState {
	if a == ActStart || a == ActOutletOn {
		return model.StateOn
	}
	return model.StateOff
}

func (e *Executor) emitStep(ctx context.Context, j *Job, s *Step, sev model.Severity, cat, msg string) {
	e.Bus.Emit(ctx, events.Event{Severity: sev, Category: cat, JobID: j.ID, Target: s.SystemID, Message: msg,
		Detail: map[string]any{"step": s.Idx, "action": string(s.Action), "method": s.Method, "state": s.State, "attempts": s.Attempts, "dry_run": j.DryRun}})
}

func (e *Executor) issue(ctx context.Context, j *Job, inv *Inventory, s *Step, cfg Config) {
	if err := e.preflight(ctx, j, inv, s, cfg); err != nil {
		s.State, s.LastError = StepBlocked, err.Error()
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", s.Name+": "+s.LastError)
		return
	}
	if s.Action == ActOutletOff || s.Action == ActOutletOn {
		e.issueOutlet(ctx, j, inv, s, cfg)
		return
	}
	sys, ok := inv.Systems[s.SystemID]
	if !ok {
		s.State, s.LastError = StepFailed, "system no longer exists"
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	// Fresh observation first: already in the wanted state means no command.
	obs := e.Obs.Observe(ctx, inv, sys)
	want := e.wantState(s.Action)
	if s.Action == ActStart && !j.DryRun && (obs.State == model.StateBooting || obs.State == model.StateOn || obs.State == model.StateReady) && !e.goalMet(ctx, sys, obs, want, cfg) {
		// BIOS auto-start and hypervisor onboot may already be in progress.
		s.State, s.Op.Noop, s.Op.NoRetry = StepIssued, true, true
		s.IssuedAt = e.Now().UTC()
		s.Deadline = s.IssuedAt.Add(time.Duration(s.TimeoutSec) * time.Second)
		s.LastError = "already powering on, waiting for readiness"
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	if e.goalMet(ctx, sys, obs, want, cfg) {
		s.State, s.Evidence = StepNoop, bestEvidence(obs)
		s.LastError = ""
		if j.DryRun {
			s.State = StepSimulated
			s.LastError = "dry run: already " + string(want)
		}
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevInfo, "step.noop", fmt.Sprintf("%s already %s: no action sent", sys.Name, want))
		return
	}
	// Proxmox starts its own "start at boot" guests, in its own order and with
	// its own delays. Give it time before sending anything for a guest.
	if s.Action == ActStart && sys.Kind == model.KindGuest && !j.DryRun && !s.Override && !s.Waited {
		now := e.Now().UTC()
		wait := cfg.GuestBootGrace
		if wait <= 0 {
			wait, s.Waited = time.Duration(s.TimeoutSec)*time.Second, true
		}
		s.State, s.Op = StepIssued, adapters.OpRef{Noop: true, NoRetry: true, Detail: guestWaitDetail}
		s.IssuedAt, s.Deadline = now, now.Add(wait)
		s.LastError = guestWaitDetail
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	methods := e.methods(sys, s.Action)
	if s.MethodIdx < 0 {
		s.State = StepBlocked
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	if s.MethodIdx >= len(methods) {
		if s.Action == ActStart && len(methods) == 0 && s.MethodIdx == 0 && sys.Kind == model.KindGuest {
			// Guests without explicit start method use the hypervisor.
			methods = []model.Method{{Type: model.MProxmoxGuest, Roles: []string{model.RoleStart}}}
		} else {
			s.State = StepBlocked
			s.LastError = fmt.Sprintf("no usable %s method left (state %s)", s.Action, obs.State)
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", fmt.Sprintf("%s: %s", sys.Name, s.LastError))
			return
		}
	}
	if j.DryRun {
		m := methods[s.MethodIdx]
		s.State, s.Method, s.Evidence = StepSimulated, string(m.Type), bestEvidence(obs)
		s.LastError = fmt.Sprintf("dry run: would %s via %s (currently %s)", s.Action, m.Type, obs.State)
		if s.Action == ActShutdown && sys.Kind == model.KindProxmoxNode {
			s.LastError += "; host shutdown only after every guest is verified stopped"
		}
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevInfo, "step.simulated", sys.Name+": "+s.LastError)
		return
	}
	for s.MethodIdx < len(methods) {
		m := methods[s.MethodIdx]
		a, err := e.Reg.Get(m.Type)
		if err != nil {
			s.MethodIdx++
			continue
		}
		t := TargetFor(inv, sys, m, e.Obs.Secret)
		if m.Type == model.MRelay {
			if err := e.authorizeRelay(ctx, inv, j, s, obs); errors.Is(err, errRelayWait) {
				s.State, s.LastError, s.Deadline = StepPending, err.Error(), e.Now().Add(15*time.Second).UTC()
				_ = SaveStep(ctx, e.St, *s)
				return
			} else if err != nil {
				s.State, s.LastError = StepBlocked, err.Error()
				_ = SaveStep(ctx, e.St, *s)
				e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", sys.Name+": "+s.LastError)
				return
			}
			t.RelayStartAuthorized = true
		}
		delete(t.Method.Params, "planned_full_cluster")
		delete(t.Method.Params, "ignore_vmids")
		if s.Action == ActShutdown && sys.Kind == model.KindProxmoxNode && strings.Contains(j.Plan.stepNote(s.Idx), "full-cluster") {
			t.Method.Params["planned_full_cluster"] = "true"
		}
		// Durable intent before the side effect.
		s.State, s.Method = StepIssuing, string(m.Type)
		s.Attempts++
		if !e.claim(ctx, j, s) {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		var op adapters.OpRef
		if s.Action == ActStart {
			op, err = a.Start(cctx, t)
		} else {
			op, err = a.Shutdown(cctx, t)
		}
		cancel()
		var manual *adapters.ManualError
		switch {
		case err == nil:
			s.State, s.Op, s.IssuedAt, s.LastError = StepIssued, op, e.Now().UTC(), ""
			timeout := time.Duration(s.TimeoutSec) * time.Second
			if s.Action == ActShutdown {
				timeout += 30 * time.Second
			}
			s.Deadline = s.IssuedAt.Add(timeout)
			_ = SaveStep(ctx, e.St, *s)
			msg := fmt.Sprintf("%s requested for %s via %s: %s", s.Action, sys.Name, m.Type, op.Detail)
			e.emitStep(ctx, j, s, model.SevInfo, "step.issued", msg)
			return
		case errors.As(err, &manual):
			s.State, s.LastError, s.IssuedAt = StepManual, manual.Instructions, e.Now().UTC()
			s.Deadline = e.Now().Add(time.Duration(s.TimeoutSec)*time.Second + 30*time.Minute).UTC()
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevWarning, "step.manual", fmt.Sprintf("%s needs a manual %s: %s", sys.Name, s.Action, manual.Instructions))
			return
		case errors.Is(err, adapters.ErrUnsupported) || errors.Is(err, adapters.ErrNotConfigured):
			s.Attempts--
			s.LastError = string(m.Type) + ": " + err.Error()
			s.MethodIdx++
			s.State = StepPending
			_ = SaveStep(ctx, e.St, *s)
			continue
		case proxmox.IsBlocked(err):
			s.State, s.LastError = StepBlocked, err.Error()
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", fmt.Sprintf("%s: %s", sys.Name, err.Error()))
			return
		default:
			s.LastError = err.Error()
			if !op.NoRetry && s.Attempts < s.MaxAttempts && !errors.Is(err, adapters.ErrAmbiguous) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
				s.State = StepPending
				s.Deadline = e.Now().Add(backoff(s.Attempts)).UTC()
				_ = SaveStep(ctx, e.St, *s)
				e.emitStep(ctx, j, s, model.SevWarning, "step.retry", fmt.Sprintf("%s %s failed (attempt %d/%d), retrying: %s", s.Action, sys.Name, s.Attempts, s.MaxAttempts, err))
				return
			}
			s.State = StepBlocked
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", fmt.Sprintf("%s %s failed: %s", s.Action, sys.Name, err))
			return
		}
	}
	s.State = StepBlocked
	if s.LastError == "" {
		s.LastError = "no usable method"
	}
	_ = SaveStep(ctx, e.St, *s)
	e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", fmt.Sprintf("%s: no usable %s method (%s)", sys.Name, s.Action, s.LastError))
}

func backoff(attempt int) time.Duration {
	d := time.Duration(attempt*attempt) * 10 * time.Second
	if d > 2*time.Minute {
		d = 2 * time.Minute
	}
	return d
}

func bestEvidence(o Observation) model.Evidence {
	for _, e := range o.Evidence {
		if e.Trusted && e.State == o.State {
			return e
		}
	}
	if len(o.Evidence) > 0 {
		return o.Evidence[0]
	}
	return model.Evidence{SystemID: o.SystemID, State: o.State, At: o.At, Detail: o.Summary}
}

func (p Plan) stepNote(idx int) string {
	for _, s := range p.Steps {
		if s.Idx == idx {
			return s.Note
		}
	}
	return ""
}

// HasTrustedObserver reports whether any observe method can give trusted
// evidence (hypervisor, BMC). Agent/probe-only systems cannot.
func HasTrustedObserver(s model.System) bool {
	for _, m := range s.Methods {
		if !m.HasRole(model.RoleObserve) {
			continue
		}
		switch m.Type {
		case model.MProxmoxGuest, model.MRedfish, model.MIPMI, model.MDemo:
			return true
		case model.MPiKVM:
			if m.Commissioned {
				return true
			}
		}
	}
	return false
}

func (e *Executor) verify(ctx context.Context, j *Job, inv *Inventory, s *Step, cfg Config) {
	if s.Action == ActOutletOff || s.Action == ActOutletOn {
		return
	}
	sys, ok := inv.Systems[s.SystemID]
	if !ok {
		s.State, s.LastError = StepBlocked, "system removed while verifying"
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	now := e.Now()
	obs := e.Obs.Observe(ctx, inv, sys)
	want := e.wantState(s.Action)
	s.Evidence = bestEvidence(obs)
	if s.Action == ActShutdown {
		if freshOff(obs, cfg) {
			s.State, s.LastError = StepDone, ""
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevInfo, "step.done", fmt.Sprintf("%s confirmed off (%s)", sys.Name, obs.Summary))
			return
		}
		// Systems without any trusted observer: the OS acknowledged and went
		// silent. This alone never authorises a power cut.
		if sys.Kind != model.KindGuest && s.State == StepIssued && !HasTrustedObserver(sys) && obs.State == model.StateUnreachable && now.Sub(s.IssuedAt) >= cfg.SilentAfterAck {
			s.State, s.UpdatedAt = StepDoneUnverified, time.Now().UTC()
			s.LastError = "shutdown acknowledged and system went silent; no independent evidence of power-off. Only an explicit outlet grace rule permits switching"
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevNotice, "step.done", sys.Name+": "+s.LastError)
			return
		}
		if s.Op.Ref != "" && s.State == StepIssued {
			if a, err := e.Reg.Get(model.MethodType(s.Method)); err == nil {
				if m := findMethod(sys, s.Method); m != nil {
					if st, err := a.Poll(ctx, TargetFor(inv, sys, *m, e.Obs.Secret), s.Op); err == nil && st.Done && st.Failed {
						s.LastError = st.Detail
						e.handleShutdownTimeout(ctx, j, sys, s, obs, "hypervisor task failed: "+st.Detail)
						return
					}
				}
			}
		}
	} else {
		if obs.State == model.StateOn || obs.State == model.StateReady {
			if err := e.ready(ctx, sys); err == nil {
				s.State, s.LastError = StepDone, ""
				_ = SaveStep(ctx, e.St, *s)
				e.emitStep(ctx, j, s, model.SevInfo, "step.done", fmt.Sprintf("%s is up and ready", sys.Name))
				return
			} else {
				s.LastError = "powered on, waiting for readiness: " + err.Error()
			}
		}
	}
	if s.State == StepManual {
		if now.After(s.Deadline) {
			s.State = StepBlocked
			s.LastError = "manual step not confirmed in time: " + s.LastError
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", sys.Name+": "+s.LastError)
		}
		return
	}
	// A fallback becomes eligible early only with positive off evidence.
	// Booting, unreachable or powered-on hosts get the entire readiness window.
	methods := e.methods(sys, ActStart)
	canFallback := s.Action == ActStart && freshOff(obs, cfg) && !s.Op.NoRetry && s.MethodIdx+1 < len(methods)
	earlyFallback := canFallback && cfg.StartFallbackAfter > 0 && now.Sub(s.IssuedAt) >= cfg.StartFallbackAfter
	if now.Before(s.Deadline) && !earlyFallback {
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	if s.Action == ActShutdown {
		e.handleShutdownTimeout(ctx, j, sys, s, obs, fmt.Sprintf("still %s after %ds", obs.State, s.TimeoutSec))
		return
	}
	if s.Op.Noop && s.Op.Detail == guestWaitDetail && !s.Waited {
		s.Waited, s.State, s.Op, s.Deadline = true, StepPending, adapters.OpRef{}, time.Time{}
		s.LastError = "Proxmox did not start it by itself in time; sending a start request"
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevNotice, "step.start_guest", sys.Name+": "+s.LastError)
		return
	}
	// Startup deadline: fall back to the next start method only when the
	// system is confirmed still off (never power-cycle).
	if canFallback {
		s.MethodIdx++
		s.State, s.LastError = StepPending, fmt.Sprintf("%s did not power it on; falling back to %s", s.Method, methods[s.MethodIdx].Type)
		s.Deadline = time.Time{}
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevWarning, "step.fallback", sys.Name+": "+s.LastError)
		return
	}
	s.State = StepFailed
	if s.LastError == "" || !strings.HasPrefix(s.LastError, "powered on") {
		s.LastError = fmt.Sprintf("did not reach %s within %ds (observed %s). No power cycling is attempted.", want, s.TimeoutSec, obs.State)
	}
	_ = SaveStep(ctx, e.St, *s)
	e.emitStep(ctx, j, s, model.SevWarning, "step.failed", sys.Name+": "+s.LastError)
}

func (e *Executor) handleShutdownTimeout(ctx context.Context, j *Job, sys model.System, s *Step, obs Observation, why string) {
	if !j.Meta.Stopping && s.Attempts < s.MaxAttempts && !s.Op.NoRetry {
		s.State = StepPending
		s.LastError = why + "; retrying graceful request"
		s.Deadline = e.Now().Add(backoff(s.Attempts)).UTC()
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevWarning, "step.retry", sys.Name+": "+s.LastError)
		return
	}
	s.State = StepBlocked
	s.LastError = why + ". RackPilot does not force-stop. Dependent hosts and outlets stay powered."
	_ = SaveStep(ctx, e.St, *s)
	msg := fmt.Sprintf("%s cannot shut down gracefully: %s", sys.Name, why)
	if sys.Kind == model.KindGuest && sys.ParentID != "" {
		if p, ok := loadInvOrEmpty(ctx, e).Systems[sys.ParentID]; ok {
			msg = fmt.Sprintf("Node %s cannot shut down: %s (VMID %d) %s. Host and outlet remain powered. Open diagnostics / retry graceful / skip.", p.Name, sys.Name, sys.VMID, why)
		}
	}
	e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "step.blocked", JobID: j.ID, Target: s.SystemID, Message: msg,
		Detail: map[string]any{"step": s.Idx, "evidence": obs.Summary, "remediation": "/proxmox/diagnostics/" + s.SystemID}})
}

func loadInvOrEmpty(ctx context.Context, e *Executor) *Inventory {
	i, err := LoadInventory(ctx, e.St)
	if err != nil {
		return &Inventory{Systems: map[string]model.System{}}
	}
	return i
}

func findMethod(s model.System, typ string) *model.Method {
	for i := range s.Methods {
		if string(s.Methods[i].Type) == typ {
			return &s.Methods[i]
		}
	}
	return nil
}

func (e *Executor) ready(ctx context.Context, s model.System) error {
	for _, p := range s.Readiness {
		if e.Reg.Demo {
			return errors.New("network readiness checks disabled in demo")
		}
		if err := probe.Check(ctx, p); err != nil {
			return fmt.Errorf("%s %s: %v", p.Type, p.Target, err)
		}
	}
	return nil
}

func (e *Executor) reconcileUnknown(ctx context.Context, j *Job, inv *Inventory, s *Step, cfg Config) {
	if s.Action == ActOutletOff || s.Action == ActOutletOn {
		if o, ok := inv.Outlets[s.SystemID]; ok && e.Outlets != nil {
			st, err := e.Outlets.State(ctx, o)
			want := "off"
			if s.Action == ActOutletOn {
				want = "on"
			}
			if err == nil && st == want {
				s.State, s.LastError = StepDone, "reconciled after restart: outlet is "+st
				_ = SaveStep(ctx, e.St, *s)
				return
			}
		}
		s.State = StepBlocked
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	sys, ok := inv.Systems[s.SystemID]
	if !ok {
		s.State, s.LastError = StepBlocked, "system removed while reconciling"
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	obs := e.Obs.Observe(ctx, inv, sys)
	want := e.wantState(s.Action)
	if e.goalMet(ctx, sys, obs, want, cfg) {
		s.State, s.Evidence, s.LastError = StepDone, bestEvidence(obs), "reconciled after restart: observed "+string(obs.State)
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevInfo, "step.done", sys.Name+": "+s.LastError)
		return
	}
	s.State = StepBlocked
	s.LastError = fmt.Sprintf("outcome unknown after controller restart (observed %s). Use Retry to send the graceful request again, or Recheck.", obs.State)
	_ = SaveStep(ctx, e.St, *s)
	e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", sys.Name+": "+s.LastError)
}

func (e *Executor) issueOutlet(ctx context.Context, j *Job, inv *Inventory, s *Step, cfg Config) {
	o, ok := inv.Outlets[s.SystemID]
	if !ok {
		s.State, s.LastError = StepFailed, "outlet no longer exists"
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	block := func(msg string) {
		s.State, s.LastError = StepBlocked, msg
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", "outlet "+o.Name+": "+msg)
	}
	if !o.Commissioned {
		block("outlet is not commissioned")
		return
	}
	if s.Action == ActOutletOff {
		switch {
		case !o.CutEnabled || !o.Commissioned:
			block("outlet cut is not enabled and commissioned")
			return
		case o.AlwaysOn || inv.Domains[o.DomainID].AlwaysOn:
			block("outlet is always-on")
			return
		}
		// Every load needs fresh, trusted off evidence now.
		loads := inv.LoadsOn(o.ID)
		if len(loads) == 0 || len(loads) != len(s.Depends) {
			block("outlet load mapping changed")
			return
		}
		var evidence []Observation
		var silent []string
		var waiting bool
		for _, l := range loads {
			ls := inv.Systems[l]
			if ls.ControlPlane || ls.AlwaysOn || inv.Domains[ls.DomainID].AlwaysOn || ls.Paused(e.Now()) || !dependsOn(j, s, l) {
				block("feeds control-plane/always-on system " + ls.Name)
				return
			}
			if j.DryRun {
				continue // the simulation shows the cut; evidence is checked in a live run
			}
			obs := e.Obs.Observe(ctx, inv, ls)
			if freshOff(obs, cfg) {
				evidence = append(evidence, obs)
				continue
			}
			// Owner-set grace: a load that acknowledged its shutdown and then
			// stopped answering counts as off once the grace period passes.
			dep := loadStep(j, s, l)
			until := graceUntil(inv, j, s, dep)
			if until.IsZero() {
				block(fmt.Sprintf("load %s is not confirmed off by independent evidence (observed %s, trusted=%v); not cutting", ls.Name, obs.State, obs.Trusted))
				return
			}
			if obs.State != model.StateUnreachable {
				block(fmt.Sprintf("load %s is no longer silent (observed %s); not cutting", ls.Name, obs.State))
				return
			}
			now := e.Now()
			if wait := until.Sub(now); wait > 0 {
				if s.LastError == "" {
					e.emitStep(ctx, j, s, model.SevInfo, "step.waiting", fmt.Sprintf("outlet %s: %s stopped answering after shutdown, recheck in %s", o.Name, ls.Name, wait.Round(time.Second)))
				}
				s.Deadline = now.Add(min(wait, 15*time.Second)).UTC()
				s.LastError = fmt.Sprintf("waiting %d min after %s stopped answering", o.UnverifiedGraceMin, ls.Name)
				waiting = true
				continue
			}
			silent = append(silent, ls.Name)
		}
		if waiting {
			_ = SaveStep(ctx, e.St, *s)
			return
		}
		for _, obs := range evidence {
			if !freshOff(obs, cfg) {
				block("off evidence expired while checking shared loads")
				return
			}
		}
		if o.StandbyMaxW > 0 && !j.DryRun {
			m, ok := e.Outlets.(OutletMeter)
			if !ok {
				block("standby power limit set but the outlet cannot be metered")
				return
			}
			w, err := m.PowerW(ctx, o)
			if err != nil {
				block("could not read the outlet's power draw: " + err.Error())
				return
			}
			if w > o.StandbyMaxW {
				block(fmt.Sprintf("outlet still draws %.1f W (limit %.1f W): a load is still running; not cutting", w, o.StandbyMaxW))
				return
			}
		}
		if len(silent) > 0 {
			e.emitStep(ctx, j, s, model.SevNotice, "step.grace", fmt.Sprintf("outlet %s: %s silent for %d min after acknowledged shutdown (owner grace rule)", o.Name, strings.Join(silent, ", "), o.UnverifiedGraceMin))
		}
	}
	if j.DryRun {
		s.State, s.LastError = StepSimulated, fmt.Sprintf("dry run: would switch outlet %s %s", o.Name, map[Action]string{ActOutletOff: "OFF", ActOutletOn: "ON"}[s.Action])
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevInfo, "step.simulated", s.LastError)
		return
	}
	if e.Outlets == nil {
		block("no outlet controller available")
		return
	}
	s.State, s.Method = StepIssuing, "outlet:"+o.Source
	s.Attempts++
	if !e.claim(ctx, j, s) {
		return
	}
	s.IssuedAt = e.Now().UTC()
	var err error
	if s.Action == ActOutletOff {
		err = e.Outlets.Off(ctx, o)
	} else {
		err = e.Outlets.On(ctx, o)
	}
	if err != nil {
		// Never retry an outlet toggle blindly.
		block("outlet command failed: " + err.Error())
		return
	}
	want := "off"
	if s.Action == ActOutletOn {
		want = "on"
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(500 * time.Millisecond):
	}
	st, serr := e.Outlets.State(ctx, o)
	if serr != nil || st != want {
		s.State, s.LastError = StepUnknown, fmt.Sprintf("outlet command acknowledged but state reads %q: verify physically", st)
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevWarning, "step.unknown", "outlet "+o.Name+": "+s.LastError)
		return
	}
	s.State, s.LastError = StepDone, ""
	_ = SaveStep(ctx, e.St, *s)
	e.emitStep(ctx, j, s, model.SevNotice, "step.done", fmt.Sprintf("outlet %s switched %s", o.Name, want))
}

// graceUntil is scoped to one acknowledged shutdown and one planned cut.
// A storage server may be asked to shut down after a physical client on
// the very same strip has remained silent for the full owner-set delay.
// This never satisfies guest, unrelated dependency or startup checks.
func graceUntil(inv *Inventory, j *Job, s, dep *Step) time.Time {
	var none time.Time
	if dep == nil || dep.Action != ActShutdown || dep.State != StepDoneUnverified ||
		dep.Attempts == 0 || dep.IssuedAt.IsZero() || dep.UpdatedAt.IsZero() ||
		dep.Evidence.State != model.StateUnreachable || dep.Evidence.Source == "operator" ||
		dep.Method == string(model.MManual) || dep.Method == "" || j.DryRun {
		return none
	}
	client, ok := inv.Systems[dep.SystemID]
	if !ok || client.ParentID != "" || client.Kind == model.KindGuest || client.AlwaysOn || client.ControlPlane || HasTrustedObserver(client) || len(client.OutletIDs) != 1 {
		return none
	}
	o, ok := inv.Outlets[client.OutletIDs[0]]
	if !ok || o.DomainID != client.DomainID || inv.Domains[o.DomainID].AlwaysOn || o.AlwaysOn || !o.CutEnabled || !o.Commissioned || o.UnverifiedGraceMin <= 0 {
		return none
	}
	since := dep.UpdatedAt
	if dep.IssuedAt.After(since) {
		since = dep.IssuedAt
	}
	until := since.Add(time.Duration(o.UnverifiedGraceMin) * time.Minute)
	if s.Action == ActOutletOff && s.SystemID == o.ID {
		return until
	}
	switch client.Kind {
	case model.KindProxmoxNode, model.KindServer, model.KindLinux, model.KindWindows, model.KindMacOS:
	default:
		return none
	}
	storage := inv.Systems[s.SystemID]
	if s.Action != ActShutdown || !j.Meta.OutletCut || !o.SmartPlug() ||
		(storage.Kind != model.KindNAS && storage.Kind != model.KindTrueNAS) ||
		storage.ParentID != "" || storage.DomainID != o.DomainID ||
		len(storage.OutletIDs) != 1 || storage.OutletIDs[0] != o.ID || !dependsOn(j, s, client.ID) {
		return none
	}
	for i := range j.Steps {
		cut := &j.Steps[i]
		if cut.Action == ActOutletOff && cut.SystemID == o.ID && cut.State == StepPending &&
			dependsOn(j, cut, storage.ID) && dependsOn(j, cut, client.ID) {
			return until
		}
	}
	return none
}

// loadStep returns the shutdown step for a load that s depends on.
func loadStep(j *Job, s *Step, systemID string) *Step {
	for _, d := range s.Depends {
		for i := range j.Steps {
			if j.Steps[i].Idx == d && j.Steps[i].SystemID == systemID && j.Steps[i].Action == ActShutdown {
				return &j.Steps[i]
			}
		}
	}
	return nil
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
		// Blocked jobs stay open for operator retry/skip.
		if j.State != JobBlocked {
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

// ---- operator actions ---------------------------------------------------------

// ErrStepState is returned when an operator action does not apply.
var ErrStepState = errors.New("action not valid in the step's current state")

func (e *Executor) mutateStep(ctx context.Context, jobID string, idx int, actor string, fn func(j *Job, s *Step) (string, error)) error {
	e.control.Lock()
	defer e.control.Unlock()
	j, err := LoadJob(ctx, e.St, jobID)
	if err != nil {
		return err
	}
	if j.Meta.Stopping || (j.State != JobBlocked && j.State != JobRunning && j.State != JobPending) {
		return ErrStepState
	}
	for i := range j.Steps {
		if j.Steps[i].Idx == idx {
			msg, err := fn(j, &j.Steps[i])
			if err != nil {
				return err
			}
			if err := SaveStep(ctx, e.St, j.Steps[i]); err != nil {
				return err
			}
			if j.State == JobBlocked {
				if err := SetJobState(ctx, e.St, jobID, JobRunning, "", nil, nil); err != nil {
					return err
				}
			}
			e.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "operator.step", Actor: actor, JobID: jobID, Target: j.Steps[i].SystemID, Message: msg})
			e.unblockDependents(ctx, j)
			e.Poke(jobID)
			return nil
		}
	}
	return store.ErrNotFound
}

// unblockDependents resets steps that were blocked only because of a
// dependency, so they re-evaluate after the operator fixed it.
func (e *Executor) unblockDependents(ctx context.Context, j *Job) {
	for i := range j.Steps {
		s := &j.Steps[i]
		if s.State == StepBlocked && strings.HasPrefix(s.BlockedBy, "waiting on ") {
			s.State, s.BlockedBy = StepPending, ""
			_ = SaveStep(ctx, e.St, *s)
		}
	}
}

// Retry re-issues a blocked/failed/unknown step (graceful only).
func (e *Executor) Retry(ctx context.Context, jobID string, idx int, actor string) error {
	return e.mutateStep(ctx, jobID, idx, actor, func(j *Job, s *Step) (string, error) {
		if s.State != StepBlocked && s.State != StepFailed && s.State != StepUnknown {
			return "", ErrStepState
		}
		if s.BlockedBy != "" || s.Action == ActOutletOn || s.Action == ActOutletOff {
			return "", fmt.Errorf("%w: this step waits on another step; fix that one first", ErrStepState)
		}
		s.State, s.LastError, s.BlockedBy, s.Deadline = StepPending, "", "", time.Time{}
		if s.Action == ActStart {
			s.Waited = true // an operator retry means now, not another grace period
		}
		if s.Attempts >= s.MaxAttempts {
			s.MaxAttempts = s.Attempts + 1
		}
		return fmt.Sprintf("operator retry of %s %s (graceful)", s.Action, s.Name), nil
	})
}

// StartNow lets the operator start one system immediately. Ordering and every
// other system are ignored. A relay press still refuses a machine that is
// answering, and a request that may already have been sent is never repeated.
func (e *Executor) StartNow(ctx context.Context, jobID string, idx int, actor string) error {
	return e.mutateStep(ctx, jobID, idx, actor, func(j *Job, s *Step) (string, error) {
		if j.Kind != "startup" || s.Action != ActStart {
			return "", ErrStepState
		}
		switch s.State {
		case StepPending, StepBlocked, StepFailed, StepUnknown, StepManual, StepIssued:
		default:
			return "", ErrStepState
		}
		if s.State == StepIssued && !s.Op.Noop {
			return "", fmt.Errorf("%w: a start request was already sent; wait for it or recheck", ErrStepState)
		}
		s.State, s.Override, s.Waited, s.BlockedBy, s.LastError, s.Deadline = StepPending, true, true, "", "", time.Time{}
		s.Op = adapters.OpRef{}
		if s.Attempts >= s.MaxAttempts {
			s.MaxAttempts = s.Attempts + 1
		}
		return fmt.Sprintf("%s chose to start %s now", actor, s.Name), nil
	})
}

// Recheck observes again and completes the step if the goal is met.
func (e *Executor) Recheck(ctx context.Context, jobID string, idx int, actor string) error {
	inv, err := LoadInventory(ctx, e.St)
	if err != nil {
		return err
	}
	return e.mutateStep(ctx, jobID, idx, actor, func(j *Job, s *Step) (string, error) {
		if s.State != StepBlocked && s.State != StepUnknown && s.State != StepManual && s.State != StepFailed {
			return "", ErrStepState
		}
		if s.Action == ActOutletOn || s.Action == ActOutletOff {
			return "", ErrStepState
		}
		sys, ok := inv.Systems[s.SystemID]
		if !ok {
			return "", ErrStepState
		}
		obs := e.Obs.Observe(ctx, inv, sys)
		want := e.wantState(s.Action)
		if e.goalMet(ctx, sys, obs, want, e.Cfg()) {
			s.State, s.Evidence, s.LastError, s.BlockedBy = StepDone, bestEvidence(obs), "confirmed on recheck", ""
			return fmt.Sprintf("recheck: %s is %s", sys.Name, obs.State), nil
		}
		return "", fmt.Errorf("recheck: %s is %s (trusted=%v), not %s", sys.Name, obs.State, obs.Trusted, want)
	})
}

// ConfirmManual records an operator attestation for a manual step. It
// completes the OS-level step but is not trusted power-off evidence.
func (e *Executor) ConfirmManual(ctx context.Context, jobID string, idx int, actor string) error {
	return e.mutateStep(ctx, jobID, idx, actor, func(j *Job, s *Step) (string, error) {
		if s.State != StepManual {
			return "", ErrStepState
		}
		s.State = StepDoneUnverified
		s.LastError = "operator " + actor + " confirmed the manual step"
		s.Evidence = model.Evidence{SystemID: s.SystemID, State: e.wantState(s.Action), Source: "operator", At: e.Now().UTC(), Detail: s.LastError}
		return fmt.Sprintf("%s confirmed manual %s of %s", actor, s.Action, s.Name), nil
	})
}

// Skip leaves a system as it is. Everything ordered after it stays blocked
// (a skipped guest keeps its host and outlet powered).
func (e *Executor) Skip(ctx context.Context, jobID string, idx int, actor string) error {
	return e.mutateStep(ctx, jobID, idx, actor, func(j *Job, s *Step) (string, error) {
		if s.Terminal() && s.State != StepBlocked && s.State != StepFailed {
			return "", ErrStepState
		}
		if s.State == StepIssued || s.State == StepIssuing {
			return "", fmt.Errorf("%w: a request was already sent; wait for it or recheck", ErrStepState)
		}
		s.State, s.LastError = StepSkipped, "skipped by "+actor
		return fmt.Sprintf("%s skipped %s %s; dependent steps stay blocked", actor, s.Action, s.Name), nil
	})
}

func (e *Executor) abortPending(ctx context.Context, jobID, why string) error {
	j, err := LoadJob(ctx, e.St, jobID)
	if err != nil {
		return err
	}
	for i := range j.Steps {
		s := &j.Steps[i]
		if s.State == StepPending || s.State == StepBlocked || s.State == StepManual {
			s.State, s.LastError = StepAborted, why
			if err := SaveStep(ctx, e.St, *s); err != nil {
				return err
			}
		}
	}
	open := false
	for _, s := range j.Steps {
		if s.State == StepIssued || s.State == StepIssuing || s.State == StepUnknown {
			open = true
		}
	}
	if !open {
		if err := SetJobState(ctx, e.St, jobID, JobAborted, why, nil, nil); err != nil {
			return err
		}
	} else {
		j.Meta.Stopping = true
		if err := SetJobState(ctx, e.St, jobID, JobRunning, why, &j.Meta, nil); err != nil {
			return err
		}
	}
	e.Poke(jobID)
	return nil
}

// Abort stops issuing new steps. Requests already sent cannot be undone.
func (e *Executor) Abort(ctx context.Context, jobID, actor string) error {
	e.control.Lock()
	defer e.control.Unlock()
	j, err := LoadJob(ctx, e.St, jobID)
	if err != nil {
		return err
	}
	if j.State == JobCompleted || j.State == JobFailed || j.State == JobCancelled || j.State == JobAborted {
		return ErrStepState
	}
	e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "job.aborted", Actor: actor, JobID: jobID, Message: "operator aborted: no new requests will be sent; requests already sent cannot be undone"})
	return e.abortPending(ctx, jobID, "aborted by "+actor)
}

// Cancel cancels a job that has not started yet (warning period).
func (e *Executor) Cancel(ctx context.Context, jobID, actor, why string) error {
	e.control.Lock()
	defer e.control.Unlock()
	j, err := LoadJob(ctx, e.St, jobID)
	if err != nil {
		return err
	}
	if j.State != JobPending {
		started := IssuedAny(j)
		for _, s := range j.Steps {
			if s.State != StepPending && s.State != StepBlocked {
				started = true
			}
		}
		if started || j.State != JobRunning {
			return fmt.Errorf("%w: job already started; use Abort", ErrStepState)
		}
	}
	if err := SetJobState(ctx, e.St, jobID, JobCancelled, why, nil, nil); err != nil {
		return err
	}
	e.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "job.cancelled", Actor: actor, JobID: jobID, Message: "job cancelled: " + why})
	e.Poke(jobID)
	return nil
}

// Delay moves a pending job's start.
func (e *Executor) Delay(ctx context.Context, jobID string, d time.Duration, maxTotal time.Duration, actor string) (time.Time, error) {
	e.control.Lock()
	defer e.control.Unlock()
	j, err := LoadJob(ctx, e.St, jobID)
	if err != nil {
		return time.Time{}, err
	}
	if d <= 0 || d%time.Minute != 0 {
		return time.Time{}, ErrStepState
	}
	if j.State != JobPending {
		return time.Time{}, fmt.Errorf("%w: only jobs in their warning period can be delayed", ErrStepState)
	}
	if j.Priority >= PrioOutage {
		return time.Time{}, errors.New("outage protection cannot be delayed")
	}
	total := time.Duration(j.Meta.DelayedMin)*time.Minute + d
	if maxTotal > 0 && total > maxTotal {
		return time.Time{}, fmt.Errorf("total delay would exceed the configured maximum of %s", maxTotal)
	}
	nb := j.NotBefore.Add(d)
	j.Meta.DelayedMin = int(total / time.Minute)
	if err := SetJobState(ctx, e.St, jobID, JobPending, "", &j.Meta, &nb); err != nil {
		return time.Time{}, err
	}
	e.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "job.delayed", Actor: actor, JobID: jobID, Message: fmt.Sprintf("job delayed by %s to %s", d, nb.Format(time.RFC3339))})
	e.Poke(jobID)
	return nb, nil
}

// Release lifts the post-restart hold (fresh telemetry received).
func (e *Executor) Release(ctx context.Context, jobID string) error {
	e.control.Lock()
	defer e.control.Unlock()
	j, err := LoadJob(ctx, e.St, jobID)
	if err != nil {
		return err
	}
	if !j.Meta.Hold {
		return nil
	}
	j.Meta.Hold = false
	if err := SetJobState(ctx, e.St, jobID, j.State, "", &j.Meta, nil); err != nil {
		return err
	}
	e.Poke(jobID)
	return nil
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
