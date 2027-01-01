// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// Occurrence is one scheduled action, identified by schedule + local date
// of the shutdown + kind. Identity by local date keeps DST transitions from
// producing duplicates or gaps.
type Occurrence struct {
	ScheduleID string    `json:"schedule_id"`
	Date       string    `json:"date"` // YYYY-MM-DD local date of the shutdown
	Kind       string    `json:"kind"` // shutdown | startup
	At         time.Time `json:"at"`
	WarnAt     time.Time `json:"warn_at"`
	Key        string    `json:"key"`
	Skipped    string    `json:"skipped,omitempty"` // reason when not running
	wakeAt     *time.Time
	// Set by NextShutdown: the time the schedule itself gives, and whether
	// the owner moved this occurrence earlier.
	Planned *time.Time `json:"planned,omitempty"`
	Early   bool       `json:"early,omitempty"`
}

// OccKey builds an occurrence key.
func OccKey(scheduleID, date, kind string) string {
	return "sched:" + scheduleID + ":" + date + ":" + kind
}

// LocalInstant returns the instant of HH:MM on a local date. For times that
// do not exist (DST gap) shift forward by the gap; for repeated times the first
// instance is used. Either way the occurrence key stays unique per date.
func LocalInstant(date time.Time, minutes int, loc *time.Location) time.Time {
	wall := time.Date(date.Year(), date.Month(), date.Day(), minutes/60, minutes%60, 0, 0, time.UTC)
	// time.Date does not promise which side of an offset change it selects.
	_, before := wall.Add(-36 * time.Hour).In(loc).Zone()
	_, after := wall.Add(36 * time.Hour).In(loc).Zone()
	first := wall.Add(-time.Duration(before) * time.Second).In(loc)
	if before == after {
		return first
	}
	second := wall.Add(-time.Duration(after) * time.Second).In(loc)
	_, actual := first.Zone()
	if actual == before {
		return first
	}
	if _, actual = second.Zone(); actual == after {
		return second
	}
	return first
}

// Occurrences lists occurrences whose shutdown local date lies in [from, to]
// (inclusive, local dates).
func Occurrences(s model.Schedule, loc *time.Location, from, to time.Time) []Occurrence {
	if s.Timezone != "" {
		if l, err := time.LoadLocation(s.Timezone); err == nil {
			loc = l
		} else {
			return nil
		}
	}
	down, err := model.ParseHHMM(s.ShutdownAt)
	if err != nil {
		return nil
	}
	up, uerr := model.ParseHHMM(s.StartAt)
	exc := map[string]bool{}
	for _, e := range s.Exceptions {
		exc[e] = true
	}
	var out []Occurrence
	d := time.Date(from.In(loc).Year(), from.In(loc).Month(), from.In(loc).Day(), 0, 0, 0, 0, time.UTC)
	end := time.Date(to.In(loc).Year(), to.In(loc).Month(), to.In(loc).Day(), 0, 0, 0, 0, time.UTC)
	for !d.After(end) {
		date := d.Format("2006-01-02")
		if s.Days[int(d.Weekday())] {
			at := LocalInstant(d, down, loc)
			o := Occurrence{ScheduleID: s.ID, Date: date, Kind: "shutdown", At: at, WarnAt: at.Add(-time.Duration(s.WarningMin) * time.Minute), Key: OccKey(s.ID, date, "shutdown")}
			if exc[date] {
				o.Skipped = "exception date"
			} else if s.PauseUntil != nil && at.Before(*s.PauseUntil) {
				o.Skipped = "schedule paused"
			} else if !s.Enabled {
				o.Skipped = "schedule disabled"
			}
			out = append(out, o)
			if s.StartEnabled && uerr == nil {
				sd := d
				if up <= down {
					sd = d.AddDate(0, 0, 1)
				}
				uat := LocalInstant(sd, up, loc)
				out[len(out)-1].wakeAt = &uat
				u := Occurrence{ScheduleID: s.ID, Date: date, Kind: "startup", At: uat, WarnAt: uat, Key: OccKey(s.ID, date, "startup"), Skipped: o.Skipped}
				if !uat.After(at) {
					out[len(out)-1].Skipped = "DST change leaves no shutdown window"
					u.Skipped = out[len(out)-1].Skipped
				}
				out = append(out, u)
			}
		}
		d = time.Date(d.Year(), d.Month(), d.Day()+1, 0, 0, 0, 0, time.UTC)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// OffHoursPerWeek returns hours the schedule keeps targets off in a week
// (used by the energy estimator).
func OffHoursPerWeek(s model.Schedule) float64 {
	if !s.StartEnabled {
		return 0
	}
	down, err1 := model.ParseHHMM(s.ShutdownAt)
	up, err2 := model.ParseHHMM(s.StartAt)
	if err1 != nil || err2 != nil {
		return 0
	}
	per := up - down
	if per <= 0 {
		per += 24 * 60
	}
	n := 0
	for _, d := range s.Days {
		if d {
			n++
		}
	}
	return float64(per*n) / 60
}

// ---- overrides ------------------------------------------------------------------

// Override kinds.
const (
	OvSkip   = "skip"
	OvDelay  = "delay"
	OvMissed = "missed"
	OvPause  = "pause_all"
	// OvEarly holds an RFC 3339 time that replaces a later planned shutdown.
	OvEarly = "early"
	// OvWake holds an RFC 3339 time that replaces a scheduled startup's time.
	OvWake = "wake"
)

// maxEarly bounds how far ahead of the planned time a shutdown or wake may be moved.
const maxEarly = 12 * time.Hour

func earlyOverride(ctx context.Context, st *store.Store, occKey string) (time.Time, bool) {
	v, ok := GetOverride(ctx, st, OvEarly, occKey)
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, v)
	return t, err == nil
}

// WakeOverride returns the overridden wake time for a startup occurrence key, if any.
func WakeOverride(ctx context.Context, st *store.Store, occKey string) (time.Time, bool) {
	v, ok := GetOverride(ctx, st, OvWake, occKey)
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, v)
	return t, err == nil
}

// SetOverride records an override for an occurrence key.
func SetOverride(ctx context.Context, st *store.Store, kind, occKey, value, actor string) error {
	return st.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO overrides(key,kind,value,created_by,created_at) VALUES(?,?,?,?,?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value, created_by=excluded.created_by, created_at=excluded.created_at`,
			kind+":"+occKey, kind, value, actor, time.Now().UnixMilli())
		return err
	})
}

// ClearOverride removes an override.
func ClearOverride(ctx context.Context, st *store.Store, kind, occKey string) error {
	return st.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM overrides WHERE key=?`, kind+":"+occKey)
		return err
	})
}

// GetOverride returns an override value.
func GetOverride(ctx context.Context, st *store.Store, kind, occKey string) (string, bool) {
	var v string
	err := st.DB.QueryRowContext(ctx, `SELECT value FROM overrides WHERE key=?`, kind+":"+occKey).Scan(&v)
	return v, err == nil
}

// ---- scheduler loop -------------------------------------------------------------

// Scheduler turns occurrences into jobs.
type Scheduler struct {
	St  *store.Store
	Ex  *Executor
	Bus *events.Bus
	Loc func() *time.Location
	// CatchUp returns the missed-event window.
	CatchUp func() time.Duration
	// Suppressed reports whether outage handling owns any of these systems.
	Suppressed func(ids []string) bool
	Now        func() time.Time
	Interval   time.Duration
	// CheckLead is how long before a shutdown its checks start.
	CheckLead func() time.Duration
	lastTick  time.Time
	mu        sync.Mutex
	checks    checkState
}

// Run ticks until ctx is done.
func (s *Scheduler) Run(ctx context.Context) {
	iv := s.Interval
	if iv <= 0 {
		iv = 15 * time.Second
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	// Checks talk to the hypervisor and may take a while: they must never
	// hold up the schedule or a phone that wants to skip it.
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { s.runChecks(ctx, iv) })
	s.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Tick(ctx)
		}
	}
}

// Tick evaluates due occurrences once.
func (s *Scheduler) Tick(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Now().Round(0) // compare civil time, even when time.Now carries a monotonic reading
	if !ClockSane(now, s.lastTick) {
		s.Bus.Emit(ctx, events.Event{Severity: model.SevCritical, Category: "scheduler.clock", Message: "system clock looks invalid (" + now.Format(time.RFC3339) + "); schedules are suspended until time is synchronised"})
		return
	}
	s.lastTick = now
	if v, ok := GetOverride(ctx, s.St, OvPause, "all"); ok {
		if until, err := time.Parse(time.RFC3339, v); err != nil || now.Before(until) {
			return
		}
	}
	s.restoreTests(ctx, now)
	_ = s.Ex.CloseSettled(ctx) // retried on the next tick
	scheds, err := store.List[model.Schedule](ctx, s.St, store.KindSchedule)
	if err != nil {
		return
	}
	loc := s.Loc()
	catch := s.CatchUp()
	// The shutdown owns its wake instant, even after a change of timezone,
	// weekdays or exceptions. Older jobs use the original calendar lookup.
	recent, err := queryJobs(ctx, s.St, `WHERE kind='shutdown' AND occurrence_key LIKE 'sched:%:shutdown'
		AND not_before BETWEEN ? AND ? AND state IN ('completed','failed','blocked','aborted')`, ms(now.Add(-60*time.Hour)), ms(now))
	if err != nil {
		return
	}
	for _, sc := range scheds {
		if !sc.Enabled || sc.Validate() != nil {
			continue
		}
		pinned := make(map[string]bool)
		if sc.StartEnabled && (sc.PauseUntil == nil || !now.Before(*sc.PauseUntil)) {
			for _, down := range recent {
				if down.Meta.ScheduleID == sc.ID && down.Meta.WakeAt != nil {
					date := strings.TrimSuffix(strings.TrimPrefix(down.OccurrenceKey, "sched:"+sc.ID+":"), ":shutdown")
					key := OccKey(sc.ID, date, "startup")
					pinned[key] = true
					wakeAt := *down.Meta.WakeAt
					if ov, ok := WakeOverride(ctx, s.St, key); ok {
						wakeAt = ov
					}
					s.handleStartup(ctx, sc, Occurrence{Date: date, At: wakeAt, Key: key}, now)
				}
			}
		}
		for _, o := range Occurrences(sc, loc, now.Add(-36*time.Hour), now.Add(36*time.Hour)) {
			if o.Skipped != "" {
				continue
			}
			if o.Kind == "shutdown" {
				window := catch
				if sc.CatchUpMin > 0 {
					window = time.Duration(sc.CatchUpMin) * time.Minute
				}
				s.handleShutdown(ctx, sc, o, now, window)
			} else if !pinned[o.Key] {
				if ov, ok := WakeOverride(ctx, s.St, o.Key); ok {
					o.At = ov
				}
				s.handleStartup(ctx, sc, o, now)
			}
		}
	}
}

func (s *Scheduler) handleShutdown(ctx context.Context, sc model.Schedule, o Occurrence, now time.Time, catch time.Duration) {
	warnAt := o.WarnAt
	early, hasEarly := earlyOverride(ctx, s.St, o.Key)
	if hasEarly {
		// The warning keeps its lead time ahead of the earlier shutdown.
		if w := early.Add(-o.At.Sub(o.WarnAt)); w.Before(warnAt) {
			warnAt = w
		}
	}
	if now.Before(warnAt) {
		return
	}
	if j, _ := JobByOccurrence(ctx, s.St, o.Key); j != nil {
		return
	}
	if _, skip := GetOverride(ctx, s.St, OvSkip, o.Key); skip {
		return
	}
	if _, missed := GetOverride(ctx, s.St, OvMissed, o.Key); missed {
		return
	}
	delay := 0
	if v, ok := GetOverride(ctx, s.St, OvDelay, o.Key); ok {
		delay, _ = strconv.Atoi(v)
	}
	at := o.At.Add(time.Duration(delay) * time.Minute)
	var earlyFrom *time.Time
	if hasEarly && early.Before(at) {
		planned := at
		at, earlyFrom = early, &planned
	}
	if sc.ActiveSince != nil && at.Before(*sc.ActiveSince) {
		return // Never catch up a shutdown that predates activation.
	}
	effectiveWake := o.wakeAt
	if o.wakeAt != nil {
		if ov, ok := WakeOverride(ctx, s.St, OccKey(sc.ID, o.Date, "startup")); ok {
			effectiveWake = &ov
		}
	}
	if now.Sub(at) > catch || effectiveWake != nil && (!at.Before(*effectiveWake) || !now.Before(*effectiveWake)) {
		_ = SetOverride(ctx, s.St, OvMissed, o.Key, now.Format(time.RFC3339), "scheduler")
		why := "RackPilot was not running at that time"
		if v, ok := GetOverride(ctx, s.St, ovError, o.Key); ok {
			why = v
		}
		s.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "schedule.missed", Target: sc.ID, Message: fmt.Sprintf("%s shutdown at %s did not run. Everything stays on. Reason: %s.", sc.Name, at.In(s.Loc()).Format("Mon 15:04"), strings.TrimRight(why, "."))})
		return
	}
	inv, err := LoadInventory(ctx, s.St)
	if err != nil {
		return
	}
	targets := inv.Expand(sc.Targets)
	if s.Suppressed != nil && s.Suppressed(targets) {
		_ = SetOverride(ctx, s.St, OvSkip, o.Key, "suppressed by outage handling", "scheduler")
		s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.suppressed", Target: sc.ID, Message: sc.Name + ": scheduled shutdown suppressed because outage handling is active for these systems"})
		return
	}
	catchSec := int64(catch / time.Second)
	j, err := s.Ex.Create(ctx, JobSpec{Kind: "shutdown", Targets: targets, Reason: "schedule " + sc.Name, RequestedBy: "schedule:" + sc.ID, Priority: PrioScheduled,
		DryRun: !sc.Armed, OccurrenceKey: o.Key, NotBefore: at, Meta: JobMeta{ScheduleID: sc.ID, ScheduleHash: scheduleHash(sc), OutletCut: sc.OutletCut, DelayedMin: delay, EarlyFrom: earlyFrom, WakeAt: o.wakeAt, CatchUpSec: &catchSec}, PlanOpts: PlanOptions{Kind: "scheduled"}})
	if err != nil {
		if !errors.Is(err, ErrDuplicateOccurrence) {
			_ = SetOverride(ctx, s.St, ovError, o.Key, err.Error(), "scheduler")
			s.alert(ctx, o.Key, err.Error(), events.Event{Severity: model.SevWarning, Category: "schedule.error", Target: sc.ID, Message: fmt.Sprintf("%s shutdown at %s cannot be planned yet. RackPilot keeps trying. Reason: %s.", sc.Name, at.In(s.Loc()).Format("15:04"), strings.TrimRight(err.Error(), "."))})
		}
		return
	}
	mode := ""
	if j.DryRun {
		mode = " (dry run — nothing will be powered off)"
	}
	s.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "schedule.warning", Target: sc.ID, JobID: j.ID,
		Message: fmt.Sprintf("%s: shutdown of %d systems at %s%s", sc.Name, len(j.Steps), at.In(s.Loc()).Format("15:04"), mode),
		Detail:  map[string]any{"occurrence": o.Key, "at": at, "plan": j.Plan.Describe(), "actions": []string{"skip", "delay", "open"}}})
}

func (s *Scheduler) handleStartup(ctx context.Context, sc model.Schedule, o Occurrence, now time.Time) {
	if now.Before(o.At) || now.Sub(o.At) > 12*time.Hour || sc.PauseUntil != nil && now.Before(*sc.PauseUntil) {
		return
	}
	if j, _ := JobByOccurrence(ctx, s.St, o.Key); j != nil {
		return
	}
	if _, skip := GetOverride(ctx, s.St, OvSkip, o.Key); skip {
		return
	}
	down, _ := JobByOccurrence(ctx, s.St, OccKey(sc.ID, o.Date, "shutdown"))
	if down == nil || down.State == JobCancelled || down.State == JobPending {
		return // nothing was shut down
	}
	if down.Meta.WakeAt != nil {
		expected := *down.Meta.WakeAt
		if ov, ok := WakeOverride(ctx, s.St, o.Key); ok {
			expected = ov
		}
		if !expected.Equal(o.At) {
			return
		}
	}
	if !down.DryRun && (!sc.Armed || !s.Ex.Armed()) {
		return // do not consume a live wake key with a dry run
	}
	if down.State == JobRunning {
		return // finish/reconcile shutdown before restarting
	}
	full, err := LoadJob(ctx, s.St, down.ID)
	if err != nil {
		return
	}
	inv, err := LoadInventory(ctx, s.St)
	if err != nil {
		return
	}
	// JobBlocked can be visible while independent steps are still running.
	for _, step := range full.Steps {
		if !step.Terminal() {
			return
		}
	}
	wake := pairedStartup(inv, full, s.Ex.Cfg())
	if s.Suppressed != nil && s.Suppressed(wake.Targets) {
		_ = SetOverride(ctx, s.St, OvSkip, o.Key, "startup suppressed by outage handling", "scheduler")
		return
	}
	if len(wake.Targets) == 0 && len(wake.Outlets) == 0 {
		_ = SetOverride(ctx, s.St, OvSkip, o.Key, "nothing to restore", "scheduler")
		if full.State == JobBlocked || full.State == JobFailed {
			s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.recovery", Target: sc.ID, JobID: full.ID, Message: "Nothing needed starting this morning. Last night's shutdown did not turn anything off."})
		}
		return
	}
	wake.Reason = "schedule " + sc.Name + " wake"
	wake.RequestedBy = "schedule:" + sc.ID
	wake.OccurrenceKey = o.Key
	wake.DryRun = full.DryRun || !sc.Armed
	wake.Meta.ScheduleHash = scheduleHash(sc)
	_, err = s.Ex.Create(ctx, wake)
	if err != nil && !errors.Is(err, ErrDuplicateOccurrence) {
		s.alert(ctx, o.Key, err.Error(), events.Event{Severity: model.SevWarning, Category: "schedule.error", Target: sc.ID, Message: fmt.Sprintf("%s startup at %s has not started. RackPilot keeps trying. Reason: %s.", sc.Name, o.At.In(s.Loc()).Format("15:04"), strings.TrimRight(err.Error(), "."))})
	}
}

// Skip marks an occurrence skipped (cancelling its pending job).
func (s *Scheduler) Skip(ctx context.Context, occKey, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := JobByOccurrence(ctx, s.St, occKey)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(occKey, "sched:") || !strings.HasSuffix(occKey, ":shutdown") || (j != nil && j.Priority >= PrioOutage) {
		return ErrStepState
	}
	if j != nil {
		if j.State != JobPending {
			return fmt.Errorf("%w: the shutdown already started; use Abort", ErrStepState)
		}
		if err := s.Ex.Cancel(ctx, j.ID, actor, "skipped by "+actor); err != nil {
			return err
		}
	}
	if err := SetOverride(ctx, s.St, OvSkip, occKey, "skipped by "+actor, actor); err != nil {
		return err
	}
	s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.skipped", Actor: actor, Message: "occurrence " + occKey + " skipped"})
	return nil
}

// Unskip undoes an owner's Skip before the warning period created a job.
// Skips recorded by the scheduler itself (outage handling) stay.
func (s *Scheduler) Unskip(ctx context.Context, occKey, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := GetOverride(ctx, s.St, OvSkip, occKey)
	if !ok || !strings.HasPrefix(occKey, "sched:") {
		return fmt.Errorf("%w: this shutdown is not skipped", ErrStepState)
	}
	if !strings.HasPrefix(v, "skipped by ") {
		return fmt.Errorf("%w: %s", ErrStepState, v)
	}
	if j, err := JobByOccurrence(ctx, s.St, occKey); err != nil {
		return err
	} else if j != nil {
		return fmt.Errorf("%w: the cancelled shutdown cannot be restored; use Shut down now", ErrStepState)
	}
	if err := ClearOverride(ctx, s.St, OvSkip, occKey); err != nil {
		return err
	}
	s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.unskipped", Actor: actor, Message: "occurrence " + occKey + " no longer skipped"})
	return nil
}

// Delay postpones an occurrence by d (pending job or future occurrence).
func (s *Scheduler) Delay(ctx context.Context, occKey string, d, limit time.Duration, actor string) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d <= 0 || d%time.Minute != 0 || !strings.HasPrefix(occKey, "sched:") || !strings.HasSuffix(occKey, ":shutdown") {
		return time.Time{}, ErrStepState
	}
	if j, err := JobByOccurrence(ctx, s.St, occKey); err != nil {
		return time.Time{}, err
	} else if j != nil {
		return s.Ex.Delay(ctx, j.ID, d, limit, actor)
	}
	o, err := s.occurrence(ctx, occKey)
	if err != nil {
		return time.Time{}, err
	}
	clearEarly := false
	cur := 0
	if v, ok := GetOverride(ctx, s.St, OvDelay, occKey); ok {
		cur, _ = strconv.Atoi(v)
	}
	total := time.Duration(cur)*time.Minute + d
	if early, ok := earlyOverride(ctx, s.St, occKey); ok {
		// Delaying an occurrence moved earlier delays from the early time.
		next := early.Add(d)
		if next.Before(o.At.Add(time.Duration(cur) * time.Minute)) {
			if err := SetOverride(ctx, s.St, OvEarly, occKey, next.Format(time.RFC3339), actor); err != nil {
				return time.Time{}, err
			}
			s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.delayed", Actor: actor, Message: fmt.Sprintf("occurrence %s delayed by %s", occKey, d)})
			return next, nil
		}
		total = max(next.Sub(o.At).Truncate(time.Minute), 0)
		clearEarly = true
	}
	effectiveWake := o.wakeAt
	if o.wakeAt != nil {
		if ov, ok := WakeOverride(ctx, s.St, OccKey(o.ScheduleID, o.Date, "startup")); ok {
			effectiveWake = &ov
		}
	}
	if effectiveWake != nil && !o.At.Add(total).Before(*effectiveWake) {
		return time.Time{}, fmt.Errorf("%w: shutdown must be before the paired startup", ErrStepState)
	}
	if limit > 0 && total > limit {
		return time.Time{}, fmt.Errorf("total delay would exceed %s", limit)
	}
	if clearEarly {
		if err := ClearOverride(ctx, s.St, OvEarly, occKey); err != nil {
			return time.Time{}, err
		}
	}
	if err := SetOverride(ctx, s.St, OvDelay, occKey, strconv.Itoa(int(total/time.Minute)), actor); err != nil {
		return time.Time{}, err
	}
	s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.delayed", Actor: actor, Message: fmt.Sprintf("occurrence %s delayed by %s", occKey, d)})
	return time.Time{}, nil
}

// Early moves a scheduled shutdown to at: now or later, before the planned
// time and at most twelve hours ahead of it. The occurrence key stays, so the
// paired morning start still runs. It returns the new shutdown time.
func (s *Scheduler) Early(ctx context.Context, occKey string, at time.Time, actor string) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !strings.HasPrefix(occKey, "sched:") || !strings.HasSuffix(occKey, ":shutdown") {
		return time.Time{}, ErrStepState
	}
	now := s.Now()
	if at.Before(now) {
		at = now
	}
	at = at.Truncate(time.Second)
	j, err := JobByOccurrence(ctx, s.St, occKey)
	if err != nil {
		return time.Time{}, err
	}
	if j != nil {
		if j.Priority >= PrioOutage {
			return time.Time{}, ErrStepState
		}
		if j.State != JobPending {
			return time.Time{}, fmt.Errorf("%w: tonight's shutdown already started", ErrStepState)
		}
		if j.NotBefore.Sub(at) > maxEarly {
			return time.Time{}, fmt.Errorf("%w: a shutdown can move at most %s earlier", ErrStepState, maxEarly)
		}
		t, err := s.Ex.Advance(ctx, j.ID, at, actor)
		if err != nil {
			return time.Time{}, err
		}
		return t, SetOverride(ctx, s.St, OvEarly, occKey, t.Format(time.RFC3339), actor)
	}
	o, err := s.occurrence(ctx, occKey)
	if err != nil {
		return time.Time{}, err
	}
	for _, k := range []string{OvSkip, OvMissed} {
		if _, ok := GetOverride(ctx, s.St, k, occKey); ok {
			return time.Time{}, fmt.Errorf("%w: this shutdown is skipped", ErrStepState)
		}
	}
	planned := o.At
	if v, ok := GetOverride(ctx, s.St, OvDelay, occKey); ok {
		n, _ := strconv.Atoi(v)
		planned = planned.Add(time.Duration(n) * time.Minute)
	}
	if !at.Before(planned) {
		return time.Time{}, fmt.Errorf("%w: choose a time before the planned %s", ErrStepState, planned.In(s.Loc()).Format("15:04"))
	}
	if planned.Sub(at) > maxEarly {
		return time.Time{}, fmt.Errorf("%w: a shutdown can move at most %s earlier", ErrStepState, maxEarly)
	}
	if err := SetOverride(ctx, s.St, OvEarly, occKey, at.Format(time.RFC3339), actor); err != nil {
		return time.Time{}, err
	}
	s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.early", Actor: actor, Target: o.ScheduleID, Message: fmt.Sprintf("shutdown moved earlier to %s by %s", at.In(s.Loc()).Format("Mon 15:04"), actor)})
	return at, nil
}

// ResetEarly returns an occurrence moved by Early to its planned time.
func (s *Scheduler) ResetEarly(ctx context.Context, occKey, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !strings.HasPrefix(occKey, "sched:") {
		return ErrStepState
	}
	j, err := JobByOccurrence(ctx, s.St, occKey)
	if err != nil {
		return err
	}
	if j != nil {
		if j.State != JobPending {
			return fmt.Errorf("%w: the shutdown already started; use Abort", ErrStepState)
		}
		if full, err := LoadJob(ctx, s.St, j.ID); err == nil && full.Meta.EarlyFrom != nil {
			if _, err := s.Ex.Restore(ctx, j.ID, actor); err != nil {
				return err
			}
		}
	}
	if err := ClearOverride(ctx, s.St, OvEarly, occKey); err != nil {
		return err
	}
	s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.early_reset", Actor: actor, Message: "occurrence " + occKey + " back to its planned time"})
	return nil
}

func parseStartupKey(occKey string) (scheduleID, date string, ok bool) {
	if !strings.HasPrefix(occKey, "sched:") || !strings.HasSuffix(occKey, ":startup") {
		return "", "", false
	}
	rest := strings.TrimSuffix(strings.TrimPrefix(occKey, "sched:"), ":startup")
	i := strings.LastIndex(rest, ":")
	if i <= 0 {
		return "", "", false
	}
	if _, err := time.Parse("2006-01-02", rest[i+1:]); err != nil {
		return "", "", false
	}
	return rest[:i], rest[i+1:], true
}

func (s *Scheduler) wakeBaseline(ctx context.Context, sc model.Schedule, date string) (planned time.Time, downAt time.Time, down *Job, err error) {
	downKey := OccKey(sc.ID, date, "shutdown")
	down, err = JobByOccurrence(ctx, s.St, downKey)
	if err != nil {
		return time.Time{}, time.Time{}, nil, err
	}
	if down != nil {
		if down.State == JobCancelled {
			return time.Time{}, time.Time{}, nil, fmt.Errorf("%w: tonight's shutdown was skipped", ErrStepState)
		}
		downAt = down.NotBefore
		if down.Meta.WakeAt != nil {
			return *down.Meta.WakeAt, downAt, down, nil
		}
	} else {
		for _, k := range []string{OvSkip, OvMissed} {
			if _, ok := GetOverride(ctx, s.St, k, downKey); ok {
				return time.Time{}, time.Time{}, nil, fmt.Errorf("%w: tonight's shutdown was skipped", ErrStepState)
			}
		}
	}
	day, err := time.Parse("2006-01-02", date)
	if err != nil {
		return time.Time{}, time.Time{}, nil, ErrStepState
	}
	var oDown, oUp *Occurrence
	for _, o := range Occurrences(sc, s.Loc(), day.Add(-36*time.Hour), day.Add(36*time.Hour)) {
		if o.Key == downKey {
			oc := o
			oDown = &oc
		} else if o.Key == OccKey(sc.ID, date, "startup") {
			oc := o
			oUp = &oc
		}
	}
	if oUp == nil || oUp.Skipped != "" {
		return time.Time{}, time.Time{}, nil, ErrStepState
	}
	if down == nil {
		if oDown == nil || oDown.Skipped != "" {
			return time.Time{}, time.Time{}, nil, ErrStepState
		}
		downAt = oDown.At
		if v, ok := GetOverride(ctx, s.St, OvDelay, downKey); ok {
			n, _ := strconv.Atoi(v)
			downAt = downAt.Add(time.Duration(n) * time.Minute)
		}
		if t, ok := earlyOverride(ctx, s.St, downKey); ok && t.Before(downAt) {
			downAt = t
		}
	}
	return oUp.At, downAt, down, nil
}

// SetWake moves a scheduled startup occurrence earlier or later (up to 12 hours
// from its planned time). Works both before shutdown and while asleep.
func (s *Scheduler) SetWake(ctx context.Context, occKey string, at time.Time, actor string) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	scID, date, ok := parseStartupKey(occKey)
	if !ok {
		return time.Time{}, ErrStepState
	}
	sc, err := store.Get[model.Schedule](ctx, s.St, store.KindSchedule, scID)
	if err != nil {
		return time.Time{}, err
	}
	if !sc.Enabled || !sc.StartEnabled {
		return time.Time{}, fmt.Errorf("%w: automatic wake-up is not enabled", ErrStepState)
	}
	if j, err := JobByOccurrence(ctx, s.St, occKey); err != nil {
		return time.Time{}, err
	} else if j != nil {
		return time.Time{}, fmt.Errorf("%w: wake-up already started or finished", ErrStepState)
	}
	if _, skip := GetOverride(ctx, s.St, OvSkip, occKey); skip {
		return time.Time{}, fmt.Errorf("%w: this wake-up is skipped", ErrStepState)
	}
	now := s.Now()
	at = at.Truncate(time.Minute)
	if !at.After(now) {
		return time.Time{}, fmt.Errorf("%w: choose a future time", ErrStepState)
	}
	planned, downAt, down, err := s.wakeBaseline(ctx, sc, date)
	if err != nil {
		return time.Time{}, err
	}
	if (down == nil || down.State == JobPending) && !at.After(downAt) {
		return time.Time{}, fmt.Errorf("%w: wake-up must be after shutdown", ErrStepState)
	}
	if at.Sub(planned) > maxEarly || planned.Sub(at) > maxEarly {
		return time.Time{}, fmt.Errorf("%w: wake-up can move at most %s from the usual time", ErrStepState, maxEarly)
	}
	if at.Equal(planned.Truncate(time.Minute)) {
		if err := ClearOverride(ctx, s.St, OvWake, occKey); err != nil {
			return time.Time{}, err
		}
		s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.wake_reset", Actor: actor, Target: sc.ID, Message: "wake-up " + occKey + " back to its planned time"})
		return planned, nil
	}
	if err := SetOverride(ctx, s.St, OvWake, occKey, at.Format(time.RFC3339), actor); err != nil {
		return time.Time{}, err
	}
	s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.wake_changed", Actor: actor, Target: sc.ID, Message: fmt.Sprintf("wake-up moved to %s by %s", at.In(s.Loc()).Format("Mon 15:04"), actor)})
	return at, nil
}

// ResetWake returns an overridden wake-up occurrence to its planned time.
func (s *Scheduler) ResetWake(ctx context.Context, occKey, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	scID, date, ok := parseStartupKey(occKey)
	if !ok {
		return ErrStepState
	}
	sc, err := store.Get[model.Schedule](ctx, s.St, store.KindSchedule, scID)
	if err != nil {
		return err
	}
	if j, err := JobByOccurrence(ctx, s.St, occKey); err != nil {
		return err
	} else if j != nil {
		return fmt.Errorf("%w: wake-up already started or finished", ErrStepState)
	}
	planned, downAt, down, err := s.wakeBaseline(ctx, sc, date)
	if err != nil {
		return err
	}
	if (down == nil || down.State == JobPending) && !planned.After(downAt) {
		return fmt.Errorf("%w: the usual wake-up time is before shutdown", ErrStepState)
	}
	if down != nil && down.State != JobPending && !planned.After(s.Now()) {
		return fmt.Errorf("%w: the usual wake-up time has already passed", ErrStepState)
	}
	if err := ClearOverride(ctx, s.St, OvWake, occKey); err != nil {
		return err
	}
	s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.wake_reset", Actor: actor, Target: sc.ID, Message: "wake-up " + occKey + " back to its planned time"})
	return nil
}

// WakeNow immediately starts the paired startup job for an asleep rack,
// honouring UPS outage suppression and arming rules.
func (s *Scheduler) WakeNow(ctx context.Context, occKey, actor string) (*Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	scID, date, ok := parseStartupKey(occKey)
	if !ok {
		return nil, ErrStepState
	}
	sc, err := store.Get[model.Schedule](ctx, s.St, store.KindSchedule, scID)
	if err != nil {
		return nil, err
	}
	if !sc.Enabled {
		return nil, fmt.Errorf("%w: schedule is disabled", ErrStepState)
	}
	if j, err := JobByOccurrence(ctx, s.St, occKey); err != nil {
		return nil, err
	} else if j != nil {
		return nil, fmt.Errorf("%w: wake-up already started or finished", ErrStepState)
	}
	if _, skip := GetOverride(ctx, s.St, OvSkip, occKey); skip {
		return nil, fmt.Errorf("%w: this wake-up is skipped", ErrStepState)
	}
	down, err := JobByOccurrence(ctx, s.St, OccKey(sc.ID, date, "shutdown"))
	if err != nil {
		return nil, err
	}
	if down == nil || down.State == JobCancelled || down.State == JobPending || down.State == JobRunning {
		return nil, fmt.Errorf("%w: the rack is not asleep", ErrStepState)
	}
	full, err := LoadJob(ctx, s.St, down.ID)
	if err != nil {
		return nil, err
	}
	for _, step := range full.Steps {
		if !step.Terminal() {
			return nil, fmt.Errorf("%w: shutdown is still finishing", ErrStepState)
		}
	}
	if !full.DryRun && (!sc.Armed || !s.Ex.Armed()) {
		return nil, fmt.Errorf("%w: automation is not armed", ErrStepState)
	}
	inv, err := LoadInventory(ctx, s.St)
	if err != nil {
		return nil, err
	}
	wake := pairedStartup(inv, full, s.Ex.Cfg())
	if s.Suppressed != nil && s.Suppressed(wake.Targets) {
		return nil, fmt.Errorf("%w: outage handling is active; cannot wake now", ErrStepState)
	}
	if len(wake.Targets) == 0 && len(wake.Outlets) == 0 {
		return nil, fmt.Errorf("%w: nothing to start", ErrStepState)
	}
	wake.Reason = "schedule " + sc.Name + " early wake"
	wake.RequestedBy = actor
	wake.OccurrenceKey = occKey
	wake.DryRun = full.DryRun || !sc.Armed
	wake.Meta.ScheduleHash = scheduleHash(sc)
	j, err := s.Ex.Create(ctx, wake)
	if err != nil {
		return nil, err
	}
	_ = SetOverride(ctx, s.St, OvWake, occKey, s.Now().Truncate(time.Second).Format(time.RFC3339), actor)
	s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.wake_changed", Actor: actor, Target: sc.ID, JobID: j.ID, Message: "early wake-up started by " + actor})
	return j, nil
}

// occurrence resolves a shutdown occurrence key to its schedule's occurrence.
func (s *Scheduler) occurrence(ctx context.Context, occKey string) (Occurrence, error) {
	rest := strings.TrimSuffix(strings.TrimPrefix(occKey, "sched:"), ":shutdown")
	i := strings.LastIndex(rest, ":")
	if i <= 0 {
		return Occurrence{}, ErrStepState
	}
	sc, err := store.Get[model.Schedule](ctx, s.St, store.KindSchedule, rest[:i])
	if err != nil {
		return Occurrence{}, err
	}
	day, err := time.Parse("2006-01-02", rest[i+1:])
	if err != nil || !sc.Enabled {
		return Occurrence{}, ErrStepState
	}
	loc := s.Loc()
	for _, o := range Occurrences(sc, loc, day.Add(-36*time.Hour), day.Add(36*time.Hour)) {
		if o.Key == occKey {
			if o.Skipped != "" {
				return Occurrence{}, fmt.Errorf("%w: %s", ErrStepState, o.Skipped)
			}
			return o, nil
		}
	}
	return Occurrence{}, ErrStepState
}

// NextShutdown returns the next non-skipped shutdown occurrence across schedules.
func NextShutdown(ctx context.Context, st *store.Store, loc *time.Location, now time.Time) (*Occurrence, *model.Schedule) {
	scheds, err := store.List[model.Schedule](ctx, st, store.KindSchedule)
	if err != nil {
		return nil, nil
	}
	return NextForSchedules(ctx, st, loc, now, scheds)
}

// NextForSchedules limits the search to the routines shown on the device.
func NextForSchedules(ctx context.Context, st *store.Store, loc *time.Location, now time.Time, scheds []model.Schedule) (*Occurrence, *model.Schedule) {
	var best *Occurrence
	var bs *model.Schedule
	for i := range scheds {
		sc := scheds[i]
		if !sc.Enabled || sc.Validate() != nil {
			continue
		}
		for _, o := range Occurrences(sc, loc, now.Add(-24*time.Hour), now.Add(8*24*time.Hour)) {
			if o.Kind != "shutdown" || o.Skipped != "" {
				continue
			}
			if _, sk := GetOverride(ctx, st, OvSkip, o.Key); sk {
				continue
			}
			if _, missed := GetOverride(ctx, st, OvMissed, o.Key); missed {
				continue
			}
			planned := o.At
			o.Planned = &planned
			_, o.Early = GetOverride(ctx, st, OvEarly, o.Key)
			if j, _ := JobByOccurrence(ctx, st, o.Key); j != nil {
				if j.State != JobPending {
					continue
				}
				o.At = j.NotBefore
				o.Early = j.Meta.EarlyFrom != nil
			} else {
				if v, ok := GetOverride(ctx, st, OvDelay, o.Key); ok {
					n, _ := strconv.Atoi(v)
					o.At = o.At.Add(time.Duration(n) * time.Minute)
				}
				if t, ok := earlyOverride(ctx, st, o.Key); ok && t.Before(o.At) {
					o.At = t
				}
			}
			if o.Early {
				if warning := o.At.Add(-time.Duration(sc.WarningMin) * time.Minute); warning.Before(o.WarnAt) {
					o.WarnAt = warning
				}
			}
			effectiveWake := o.wakeAt
			if o.wakeAt != nil {
				if ov, ok := WakeOverride(ctx, st, OccKey(o.ScheduleID, o.Date, "startup")); ok {
					effectiveWake = &ov
				}
			}
			if o.At.Before(now) || sc.ActiveSince != nil && o.At.Before(*sc.ActiveSince) || effectiveWake != nil && !o.At.Before(*effectiveWake) {
				continue
			}
			if best == nil || o.At.Before(best.At) {
				oc := o
				best, bs = &oc, &sc
			}
		}
	}
	return best, bs
}

// A pending shutdown must still match the policy that produced its warning.
func scheduleHash(sc model.Schedule) string {
	b, _ := json.Marshal(sc)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (e *Executor) checkSchedule(ctx context.Context, j *Job, inv *Inventory) error {
	if j.Meta.ScheduleID == "" {
		return nil
	}
	sc, err := store.Get[model.Schedule](ctx, e.St, store.KindSchedule, j.Meta.ScheduleID)
	if err != nil {
		return err
	}
	if !sc.Enabled || !sc.Armed || (j.Meta.ScheduleHash != "" && scheduleHash(sc) != j.Meta.ScheduleHash) {
		return errors.New("schedule changed, disabled or disarmed since planning")
	}
	now := e.Now()
	if j.Kind == "shutdown" && j.Meta.WakeAt != nil {
		wakeAt := *j.Meta.WakeAt
		if strings.HasPrefix(j.OccurrenceKey, "sched:") && strings.HasSuffix(j.OccurrenceKey, ":shutdown") {
			if ov, ok := WakeOverride(ctx, e.St, strings.TrimSuffix(j.OccurrenceKey, ":shutdown")+":startup"); ok {
				wakeAt = ov
			}
		}
		if !now.Before(wakeAt) {
			return errors.New("paired startup time has arrived")
		}
	}
	if !ClockSane(now, j.CreatedAt) || (sc.PauseUntil != nil && now.Before(*sc.PauseUntil)) {
		return errors.New("schedule paused or clock invalid")
	}
	var pause string
	err = e.St.DB.QueryRowContext(ctx, "SELECT value FROM overrides WHERE key=?", OvPause+":all").Scan(&pause)
	if err == nil {
		until, err := time.Parse(time.RFC3339, pause)
		if err != nil || now.Before(until) {
			return errors.New("all schedules paused")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if j.Meta.TestRun && e.MainsOK != nil {
		for _, step := range j.Steps {
			sys, ok := inv.Systems[step.SystemID]
			if !ok || !e.MainsOK(inv.Domains[sys.DomainID]) {
				return errors.New("test requires fresh UPS readings on mains power")
			}
		}
	}
	if e.Suppressed != nil {
		var ids []string
		for _, step := range j.Steps {
			if step.Action == ActOutletOn || step.Action == ActOutletOff {
				ids = append(ids, inv.LoadsOn(step.SystemID)...)
			} else {
				ids = append(ids, step.SystemID)
			}
		}
		if e.Suppressed(ids) {
			return errors.New("outage handling active")
		}
	}
	if j.Kind == "shutdown" && sc.BlockIfWarningUndelivered && (e.WarningDelivered == nil || !e.WarningDelivered(ctx, j.ID)) {
		return errors.New("warning delivery has not been confirmed")
	}
	return nil
}
