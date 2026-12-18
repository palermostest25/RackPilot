// SPDX-License-Identifier: Apache-2.0
package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

const TestPause = 10 * time.Minute

// TestRun tests the same armed schedule without changing its occurrences.
// The shutdown row is the durable request for a single paired restore.
func (s *Scheduler) TestRun(ctx context.Context, id, actor string, start bool) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc, err := store.Get[model.Schedule](ctx, s.St, store.KindSchedule, id)
	if err != nil || sc.Validate() != nil || !sc.Enabled || !sc.Armed || !sc.StartEnabled || sc.OutletCut || !s.Ex.Armed() {
		return nil, errors.New("choose an enabled and armed shutdown and startup schedule without outlet switching")
	}
	now := s.Now()
	if sc.BlockIfWarningUndelivered {
		return nil, errors.New("this schedule requires advance delivery of its scheduled warning")
	}
	for _, o := range Occurrences(sc, s.Loc(), now.Add(-24*time.Hour), now.Add(2*time.Hour)) {
		if o.Skipped == "" && o.Kind == "shutdown" && !o.At.Before(now) && o.WarnAt.Before(now.Add(90*time.Minute)) {
			return nil, errors.New("too close to the scheduled shutdown")
		}
	}
	var busy bool
	if err := s.St.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE dry_run=0 AND
 (state IN ('pending','running','blocked') OR (occurrence_key LIKE 'test-down:%' AND state IN ('completed','failed') AND finished_at>? AND NOT EXISTS (SELECT 1 FROM jobs AS u WHERE u.occurrence_key='test-up:'||jobs.id))))`, ms(now.Add(-12*time.Hour))).Scan(&busy); err != nil || busy {
		return nil, errors.New("finish the current run first")
	}
	inv, err := LoadInventory(ctx, s.St)
	if err != nil {
		return nil, err
	}
	targets := inv.Expand(sc.Targets)
	plan, err := BuildShutdownPlan(inv, targets, PlanOptions{Kind: "scheduled"})
	if err != nil {
		return nil, err
	}
	if len(plan.Steps) == 0 || len(plan.Excluded) > 0 {
		return nil, errors.New("check excluded, paused or protected systems before testing")
	}
	meta := JobMeta{ScheduleID: id, ScheduleHash: scheduleHash(sc), TestRun: true}
	j := &Job{Kind: "shutdown", CreatedAt: now, Meta: meta}
	var running []string
	for _, step := range plan.Steps {
		sys := inv.Systems[step.SystemID]
		if step.Blocked != "" || sys.RestorePolicy == "never" || len(sys.MethodsFor(model.RoleStart)) == 0 {
			return nil, fmt.Errorf("%s needs an automatic startup method and an unblocked plan", sys.Name)
		}
		j.Steps = append(j.Steps, Step{SystemID: sys.ID, Action: ActShutdown})
		obs, ok := s.Ex.Obs.Cached(sys.ID)
		if sys.Kind != model.KindGuest || !ok || time.Since(obs.At) > time.Minute {
			obs = s.Ex.Obs.Observe(ctx, inv, sys)
		}
		if sys.Kind == model.KindGuest && freshOff(obs, s.Ex.Cfg()) {
			plan.Snapshot[sys.ID] = model.StateOff
			continue
		}
		if obs.State != model.StateOn && obs.State != model.StateReady {
			return nil, fmt.Errorf("check %s before testing (%s)", sys.Name, obs.State)
		}
		if sys.Kind != model.KindGuest {
			for _, role := range []string{model.RoleShutdown, model.RoleStart} {
				m := sys.MethodsFor(role)[0]
				if m.Type == model.MManual || m.Type == model.MRelay && !m.Commissioned {
					return nil, fmt.Errorf("check automatic %s permission for %s", role, sys.Name)
				}
				ad, err := s.Ex.Reg.Get(m.Type)
				if err != nil {
					return nil, err
				}
				test, err := ad.Test(ctx, TargetFor(inv, sys, m, s.Ex.Obs.Secret))
				if err != nil || !test.OK || len(test.Warnings) > 0 {
					return nil, fmt.Errorf("%s %s check failed: %s %s", sys.Name, role, test.Message, strings.Join(test.Warnings, ", "))
				}
				if m.Type == model.MTrueNAS && !s.Ex.Reg.Demo {
					supported := false
					for _, cap := range test.Capabilities {
						if cap.Name == "graceful_shutdown" && cap.Supported {
							supported = true
						}
					}
					if !supported {
						return nil, errors.New("TrueNAS did not report compatible shutdown support")
					}
				}
			}
		}
		running = append(running, sys.Name)
		plan.Snapshot[sys.ID] = obs.State
	}
	if len(running) == 0 {
		return nil, errors.New("no running systems to test")
	}
	if err := s.Ex.checkSchedule(ctx, j, inv); err != nil {
		return nil, err
	}
	if !start {
		return map[string]any{"plan": plan, "running": running, "minutes": 10}, nil
	}
	job, err := s.Ex.Create(ctx, JobSpec{Kind: "shutdown", Targets: targets, RequestedBy: actor, Priority: PrioScheduled, Reason: "10-minute test · " + sc.Name, Meta: meta, OccurrenceKey: store.NewID("test-down:"), NotBefore: now.Add(time.Minute), PlanOpts: PlanOptions{Kind: "scheduled", Observed: plan.Snapshot}})
	if err != nil {
		return nil, err
	}
	s.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "schedule.warning", JobID: job.ID, Target: sc.ID, Message: "Live shutdown test in one minute. Automatic startup ten minutes after shutdown."})
	return job, nil
}

// A unique occurrence prevents replay after restart. A failed test restores
// just the successfully stopped loads, with no extra ten-minute delay.
func (s *Scheduler) restoreTests(ctx context.Context, now time.Time) {
	if !s.Ex.Armed() {
		return
	}
	rows, err := queryJobs(ctx, s.St, `WHERE occurrence_key LIKE 'test-down:%' AND dry_run=0 AND state IN ('completed','failed') AND finished_at>? AND NOT EXISTS (SELECT 1 FROM jobs AS u WHERE u.occurrence_key='test-up:'||jobs.id)`, ms(now.Add(-12*time.Hour)))
	if err != nil {
		return
	}
	for _, row := range rows {
		j, err := LoadJob(ctx, s.St, row.ID)
		if err != nil || !j.Meta.TestRun || j.Meta.Stopping || j.FinishedAt.IsZero() {
			continue
		}
		inv, err := LoadInventory(ctx, s.St)
		if err != nil || inventoryHash(inv, j) != j.Meta.InventoryHash || s.Ex.checkSchedule(ctx, j, inv) != nil {
			continue
		}
		var ids []string
		for _, st := range j.Steps {
			if st.Action == ActShutdown && (st.State == StepDone || st.State == StepDoneUnverified) && st.Attempts > 0 && !st.Op.Noop {
				ids = append(ids, st.SystemID)
			}
		}
		when := j.FinishedAt.Add(TestPause)
		if j.State == JobFailed {
			when = j.FinishedAt
		}
		meta := JobMeta{ParentJobID: j.ID, TestRun: true, ScheduleID: j.Meta.ScheduleID, ScheduleHash: j.Meta.ScheduleHash, Snapshot: j.Meta.Snapshot, MaxParallel: 3, StaggerSec: 3}
		_, err = s.Ex.Create(ctx, JobSpec{Kind: "startup", Targets: ids, RequestedBy: "scheduler", Priority: PrioScheduled, Reason: "Automatic return from 10-minute test", OccurrenceKey: "test-up:" + j.ID, NotBefore: when, Meta: meta, PlanOpts: PlanOptions{Kind: "scheduled"}})
		if err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrDuplicateOccurrence) {
			return
		}
	}
}

// A momentary power button can also shut down a running machine. Only
// dispatch it once, for this same system following our own shutdown.
// Silence is never turned into trusted off evidence.
func (e *Executor) authorizeRelay(ctx context.Context, inv *Inventory, j *Job, st *Step, obs Observation) error {
	denied := errors.New("relay needs a paired acknowledged shutdown and a silent host or verified off state")
	if st.Action != ActStart || st.Attempts != 0 || j.Meta.ParentJobID == "" || j.DryRun {
		return denied
	}
	down, err := LoadJob(ctx, e.St, j.Meta.ParentJobID)
	if err != nil || down.DryRun || down.Kind != "shutdown" || down.Meta.Stopping || down.Meta.InventoryHash != inventoryHash(inv, down) || down.Meta.ScheduleID != j.Meta.ScheduleID || down.Meta.DomainID != j.Meta.DomainID {
		return denied
	}
	for _, d := range down.Steps {
		if d.SystemID != st.SystemID || d.Action != ActShutdown || d.Attempts < 1 || d.IssuedAt.IsZero() || d.Op.Noop || d.Method == string(model.MManual) || d.Evidence.Source == "operator" {
			continue
		}
		if d.State == StepDone && freshOff(obs, e.Cfg()) {
			return nil
		}
		if d.State != StepDoneUnverified || d.Method != string(model.MTrueNAS) || d.Op.Ref == "" || d.Evidence.State != model.StateUnreachable || obs.State != model.StateUnreachable {
			return denied
		}
		if d.UpdatedAt.IsZero() || e.Now().Before(d.UpdatedAt.Add(2*time.Minute)) {
			return errors.New("waiting for the NAS to finish shutdown")
		}
		if len(obs.Evidence) == 0 {
			return denied
		}
		for _, ev := range obs.Evidence {
			if ev.State != model.StateUnreachable {
				return denied
			}
		}
		return nil
	}
	return denied
}
