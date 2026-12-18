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
)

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
	mu         sync.Mutex
}

// Run ticks until ctx is done.
func (s *Scheduler) Run(ctx context.Context) {
	iv := s.Interval
	if iv <= 0 {
		iv = 15 * time.Second
	}
	t := time.NewTicker(iv)
	defer t.Stop()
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
	now := s.Now()
	if !ClockSane(now, time.Time{}) {
		s.Bus.Emit(ctx, events.Event{Severity: model.SevCritical, Category: "scheduler.clock", Message: "system clock looks invalid (" + now.Format(time.RFC3339) + "); schedules are suspended until time is synchronised"})
		return
	}
	if v, ok := GetOverride(ctx, s.St, OvPause, "all"); ok {
		if until, err := time.Parse(time.RFC3339, v); err == nil && now.Before(until) {
			return
		}
	}
	s.restoreTests(ctx, now)
	scheds, err := store.List[model.Schedule](ctx, s.St, store.KindSchedule)
	if err != nil {
		return
	}
	loc := s.Loc()
	catch := s.CatchUp()
	for _, sc := range scheds {
		if !sc.Enabled || sc.Validate() != nil {
			continue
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
			} else {
				s.handleStartup(ctx, sc, o, now)
			}
		}
	}
}

func (s *Scheduler) handleShutdown(ctx context.Context, sc model.Schedule, o Occurrence, now time.Time, catch time.Duration) {
	if now.Before(o.WarnAt) {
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
	if sc.ActiveSince != nil && at.Before(*sc.ActiveSince) {
		return // Never catch up a shutdown that predates activation.
	}
	if now.Sub(at) > catch {
		_ = SetOverride(ctx, s.St, OvMissed, o.Key, now.Format(time.RFC3339), "scheduler")
		s.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "schedule.missed", Target: sc.ID, Message: fmt.Sprintf("%s: shutdown due %s was missed (controller not running); skipped instead of running late", sc.Name, at.In(s.Loc()).Format("Mon 15:04"))})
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
	j, err := s.Ex.Create(ctx, JobSpec{Kind: "shutdown", Targets: targets, Reason: "schedule " + sc.Name, RequestedBy: "schedule:" + sc.ID, Priority: PrioScheduled,
		DryRun: !sc.Armed, OccurrenceKey: o.Key, NotBefore: at, Meta: JobMeta{ScheduleID: sc.ID, ScheduleHash: scheduleHash(sc), OutletCut: sc.OutletCut, DelayedMin: delay}, PlanOpts: PlanOptions{Kind: "scheduled"}})
	if err != nil {
		if !errors.Is(err, ErrDuplicateOccurrence) {
			s.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "schedule.error", Target: sc.ID, Message: sc.Name + ": could not create job: " + err.Error()})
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
	if now.Before(o.At) || now.Sub(o.At) > 12*time.Hour {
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
	if down.State == JobRunning {
		return // finish/reconcile shutdown before restarting
	}
	full, err := LoadJob(ctx, s.St, down.ID)
	if err != nil {
		return
	}
	var targets, outlets []string
	for _, st := range full.Steps {
		switch {
		case st.Action == ActShutdown && (st.State == StepDone || st.State == StepDoneUnverified || st.State == StepSimulated):
			targets = append(targets, st.SystemID)
		case st.Action == ActOutletOff && (st.State == StepDone || st.State == StepSimulated):
			outlets = append(outlets, st.SystemID)
		}
	}
	inv, err := LoadInventory(ctx, s.St)
	if err != nil {
		return
	}
	restore := RestoreSet(inv, targets, full.Meta.Snapshot, "previous", nil)
	if s.Suppressed != nil && s.Suppressed(restore) {
		_ = SetOverride(ctx, s.St, OvSkip, o.Key, "startup suppressed by outage handling", "scheduler")
		return
	}
	if len(restore) == 0 && len(outlets) == 0 {
		_ = SetOverride(ctx, s.St, OvSkip, o.Key, "nothing to restore", "scheduler")
		return
	}
	_, err = s.Ex.Create(ctx, JobSpec{Kind: "startup", Targets: restore, Outlets: outlets, Reason: "schedule " + sc.Name + " wake", RequestedBy: "schedule:" + sc.ID,
		Priority: PrioScheduled, DryRun: full.DryRun || !sc.Armed, OccurrenceKey: o.Key, Meta: JobMeta{ScheduleID: sc.ID, ScheduleHash: scheduleHash(sc), ParentJobID: down.ID, StaggerSec: 20, MaxParallel: 2, Snapshot: full.Meta.Snapshot},
		PlanOpts: PlanOptions{Kind: "scheduled"}})
	if err != nil && !errors.Is(err, ErrDuplicateOccurrence) {
		s.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "schedule.error", Target: sc.ID, Message: sc.Name + ": could not create startup job: " + err.Error()})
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
	if !strings.HasPrefix(occKey, "sched:") || (j != nil && j.Priority >= PrioOutage) {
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

// Delay postpones an occurrence by d (pending job or future occurrence).
func (s *Scheduler) Delay(ctx context.Context, occKey string, d, max time.Duration, actor string) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d <= 0 || d%time.Minute != 0 || !strings.HasPrefix(occKey, "sched:") {
		return time.Time{}, ErrStepState
	}
	if j, err := JobByOccurrence(ctx, s.St, occKey); err != nil {
		return time.Time{}, err
	} else if j != nil {
		return s.Ex.Delay(ctx, j.ID, d, max, actor)
	}
	cur := 0
	if v, ok := GetOverride(ctx, s.St, OvDelay, occKey); ok {
		cur, _ = strconv.Atoi(v)
	}
	total := time.Duration(cur)*time.Minute + d
	if max > 0 && total > max {
		return time.Time{}, fmt.Errorf("total delay would exceed %s", max)
	}
	if err := SetOverride(ctx, s.St, OvDelay, occKey, strconv.Itoa(int(total/time.Minute)), actor); err != nil {
		return time.Time{}, err
	}
	s.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.delayed", Actor: actor, Message: fmt.Sprintf("occurrence %s delayed by %s", occKey, d)})
	return time.Time{}, nil
}

// NextShutdown returns the next non-skipped shutdown occurrence across schedules.
func NextShutdown(ctx context.Context, st *store.Store, loc *time.Location, now time.Time) (*Occurrence, *model.Schedule) {
	scheds, err := store.List[model.Schedule](ctx, st, store.KindSchedule)
	if err != nil {
		return nil, nil
	}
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
			if j, _ := JobByOccurrence(ctx, st, o.Key); j != nil {
				if j.State != JobPending {
					continue
				}
				o.At = j.NotBefore
			} else if v, ok := GetOverride(ctx, st, OvDelay, o.Key); ok {
				n, _ := strconv.Atoi(v)
				o.At = o.At.Add(time.Duration(n) * time.Minute)
			}
			if o.At.Before(now) {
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
