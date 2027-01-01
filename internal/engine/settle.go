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
)

// staleAfter is how long an unfinished job without a paired start stays open
// for an operator before it is closed.
const staleAfter = 12 * time.Hour

// settled reports that a blocked job has nothing left to do by itself: every
// command it sent has an outcome and no step is waiting to run.
func (j *Job) settled() bool {
	if j.State != JobBlocked {
		return false
	}
	for _, s := range j.Steps {
		if !s.Terminal() {
			return false
		}
	}
	return true
}

// Returned reports whether the start paired with a shutdown is over, so
// nothing needs the shutdown's record to stay open any more.
func (e *Executor) Returned(ctx context.Context, j *Job) (bool, error) {
	if j.Kind != "shutdown" {
		return true, nil
	}
	upKey := ""
	if date, ok := strings.CutSuffix(j.OccurrenceKey, ":shutdown"); ok && strings.HasPrefix(date, "sched:") {
		upKey = date + ":startup"
	} else if strings.HasPrefix(j.OccurrenceKey, "test-down:") {
		upKey = "test-up:" + j.ID
	} else {
		return true, nil
	}
	up, err := JobByOccurrence(ctx, e.St, upKey)
	if err != nil {
		return false, err
	}
	if up != nil {
		if up, err = LoadJob(ctx, e.St, up.ID); err != nil {
			return false, err
		}
		return up.settled() || up.State != JobPending && up.State != JobRunning && up.State != JobBlocked, nil
	}
	if _, skipped := GetOverride(ctx, e.St, OvSkip, upKey); skipped {
		return true, nil
	}
	due := j.NotBefore
	if j.Meta.WakeAt != nil {
		due = *j.Meta.WakeAt
		if ov, ok := WakeOverride(ctx, e.St, upKey); ok {
			due = ov
		}
	}
	return e.Now().Sub(due) > staleAfter, nil // no start comes this late
}

// CloseSettled ends blocked jobs that are over. A job that could not finish
// must not stay "active" for ever: it would refuse every later night. The
// steps, their reasons and the summary stay on record as a failed job. Jobs
// with a command in flight, and outage jobs, are never touched.
func (e *Executor) CloseSettled(ctx context.Context) error {
	e.control.Lock()
	defer e.control.Unlock()
	jobs, err := queryJobs(ctx, e.St, "WHERE state='blocked'")
	if err != nil {
		return err
	}
	for _, row := range jobs {
		j, err := LoadJob(ctx, e.St, row.ID)
		if err != nil {
			return err
		}
		if !j.settled() || j.Priority >= PrioOutage {
			continue
		}
		done, err := e.Returned(ctx, j)
		if err != nil {
			return err
		}
		paired := j.Kind == "shutdown" && j.Meta.ScheduleID != ""
		if !done || !paired && e.Now().Sub(j.UpdatedAt) < staleAfter {
			continue
		}
		if err := e.closeSettled(ctx, j, "its start is over"); err != nil {
			return err
		}
	}
	return nil
}

// closeSettled needs the control lock.
func (e *Executor) closeSettled(ctx context.Context, j *Job, why string) error {
	if err := SetJobState(ctx, e.St, j.ID, JobFailed, "", nil, nil); err != nil {
		return err
	}
	at := j.NotBefore
	if at.IsZero() {
		at = j.CreatedAt
	}
	e.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "job.closed", JobID: j.ID,
		Message: fmt.Sprintf("Closed the unfinished %s of %s because %s. No command was sent. Its steps stay in Activity.", j.Kind, at.Format("2006-01-02"), why),
		Detail:  map[string]any{"summary": j.Summary}})
	return nil
}

// admit checks a new plan against every open job. It returns jobs to replace
// and settled jobs to close, or ErrConflict.
func (e *Executor) admit(ctx context.Context, inv *Inventory, plan *Plan, spec JobSpec) (supersede []string, settled []*Job, err error) {
	active, err := queryJobs(ctx, e.St, "WHERE state IN ('pending','running','blocked') AND dry_run=0")
	if err != nil {
		return nil, nil, err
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
			return nil, nil, err
		}
		over := spec.Priority == PrioScheduled && !spec.Meta.TestRun && a.ID != spec.Meta.ParentJobID && a.Priority < PrioOutage && full.settled()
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
			if !over && (a.Priority >= spec.Priority || (a.Kind != spec.Kind && spec.Priority < PrioOutage) || (!st.Terminal() && st.State != StepPending)) {
				return nil, nil, fmt.Errorf("%w: %s job %s for %s", ErrConflict, a.Kind, a.ID, st.Name)
			}
			conflict = true
		}
		if conflict && over {
			settled = append(settled, full)
		} else if conflict {
			supersede = append(supersede, a.ID)
		}
	}
	return supersede, settled, nil
}

// errBusy means the inventory must not change now: a job depends on it.
var errBusy = errors.New("a shutdown or startup is in progress")

// whenIdle returns a guard that runs fn only while no live job depends on the
// inventory it started with. Pending scheduled shutdowns are planned again
// when they start, so they do not count.
func (e *Executor) whenIdle(ctx context.Context) func(func() error) error {
	return func(fn func() error) error {
		e.control.Lock()
		defer e.control.Unlock()
		jobs, err := queryJobs(ctx, e.St, `WHERE dry_run=0 AND (state IN ('pending','running','blocked')
			OR kind='shutdown' AND state IN ('completed','failed') AND finished_at>?)`, ms(e.Now().Add(-36*time.Hour)))
		if err != nil {
			return err
		}
		for _, row := range jobs {
			scheduled := row.Kind == "shutdown" && row.Meta.ScheduleID != "" && !row.Meta.TestRun
			switch row.State {
			case JobPending:
				if scheduled {
					continue
				}
				return errBusy
			case JobCompleted:
				if scheduled || !row.Meta.TestRun {
					continue
				}
			}
			j, err := LoadJob(ctx, e.St, row.ID)
			if err != nil {
				return err
			}
			if row.State == JobRunning || row.State == JobBlocked && !j.settled() {
				return errBusy
			}
			// The morning recovery only trusts the inventory it stopped.
			if done, err := e.Returned(ctx, j); err != nil || !done {
				return errors.Join(errBusy, err)
			}
		}
		return fn()
	}
}
