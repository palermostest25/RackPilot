// SPDX-License-Identifier: Apache-2.0
package engine

import (
	"context"
	"errors"
	"fmt"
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
	// Check the effective time, including an early shutdown moved into the
	// test window and warnings that start hours before their shutdown.
	if o, _ := NextShutdown(ctx, s.St, s.Loc(), now); o != nil && o.WarnAt.Before(now.Add(90*time.Minute)) {
		return nil, errors.New("too close to the scheduled shutdown")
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
		delegated := sys.Kind == model.KindGuest && s.Ex.Cfg().GuestBootGrace <= 0
		if step.Blocked != "" || !delegated && (sys.RestorePolicy == "never" || len(sys.MethodsFor(model.RoleStart)) == 0) {
			return nil, fmt.Errorf("%s needs an automatic startup method and an unblocked plan", sys.Name)
		}
		j.Steps = append(j.Steps, Step{SystemID: sys.ID, Action: ActShutdown, State: StepPending})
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
			if err := s.Ex.checkHostMethods(ctx, inv, sys); err != nil {
				return nil, err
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
	if err := s.Ex.checkNodeTasks(ctx, inv, j); err != nil {
		return nil, err
	}
	var restore []string
	for _, step := range plan.Steps {
		if plan.Snapshot[step.SystemID] != model.StateOff {
			restore = append(restore, step.SystemID)
		}
	}
	up, err := BuildStartupPlan(inv, restore, nil, s.Ex.Cfg().StartupOptions(PlanOptions{Kind: "scheduled"}))
	if err != nil {
		return nil, err
	}
	if len(up.Steps) == 0 {
		return nil, errors.New("no automatic host startup in this plan")
	}
	if !start {
		return map[string]any{"plan": plan, "startup": up, "running": running, "minutes": 10}, nil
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
		wake := pairedStartup(inv, j, s.Ex.Cfg())
		when := j.FinishedAt.Add(TestPause)
		if j.State == JobFailed {
			when = j.FinishedAt
		}
		wake.NotBefore = when
		wake.OccurrenceKey = "test-up:" + j.ID
		wake.RequestedBy = "scheduler"
		wake.Reason = "Automatic return from 10-minute test"
		_, err = s.Ex.Create(ctx, wake)
		if err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrDuplicateOccurrence) {
			return
		}
	}
}
