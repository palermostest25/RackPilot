// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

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
	nb := j.NotBefore.Add(d)
	total := time.Duration(j.Meta.DelayedMin) * time.Minute
	if j.Meta.EarlyFrom == nil {
		total += d
	} else if !nb.Before(*j.Meta.EarlyFrom) {
		// Time spent returning to the original plan is not a further delay.
		total += nb.Sub(*j.Meta.EarlyFrom)
		j.Meta.EarlyFrom = nil
	}
	if maxTotal > 0 && total > maxTotal {
		return time.Time{}, fmt.Errorf("total delay would exceed the configured maximum of %s", maxTotal)
	}
	if j.Meta.WakeAt != nil && !nb.Before(*j.Meta.WakeAt) {
		return time.Time{}, fmt.Errorf("%w: shutdown must be before the paired startup", ErrStepState)
	}
	j.Meta.DelayedMin = int(total / time.Minute)
	if err := SetJobState(ctx, e.St, jobID, JobPending, "", &j.Meta, &nb); err != nil {
		return time.Time{}, err
	}
	e.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "job.delayed", Actor: actor, JobID: jobID, Message: fmt.Sprintf("job delayed by %s to %s", d, nb.Format(time.RFC3339))})
	e.Poke(jobID)
	return nb, nil
}

// Advance moves a pending job's start earlier ("shut down early"). A time in
// the past means now. The original start is kept so Restore can undo it.
func (e *Executor) Advance(ctx context.Context, jobID string, at time.Time, actor string) (time.Time, error) {
	e.control.Lock()
	defer e.control.Unlock()
	j, err := LoadJob(ctx, e.St, jobID)
	if err != nil {
		return time.Time{}, err
	}
	if j.State != JobPending {
		return time.Time{}, fmt.Errorf("%w: only jobs in their warning period can be moved", ErrStepState)
	}
	if j.Priority >= PrioOutage {
		return time.Time{}, errors.New("outage protection owns this job")
	}
	if now := e.Now(); at.Before(now) {
		at = now
	}
	at = at.Truncate(time.Second)
	if !at.Before(j.NotBefore) {
		return time.Time{}, fmt.Errorf("%w: choose a time before the planned %s", ErrStepState, j.NotBefore.Format("15:04"))
	}
	if j.Meta.EarlyFrom == nil {
		was := j.NotBefore
		j.Meta.EarlyFrom = &was
	}
	if err := SetJobState(ctx, e.St, jobID, JobPending, "", &j.Meta, &at); err != nil {
		return time.Time{}, err
	}
	e.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "job.advanced", Actor: actor, JobID: jobID, Message: "job moved earlier to " + at.Format(time.RFC3339)})
	e.Poke(jobID)
	return at, nil
}

// Restore undoes Advance on a job that is still waiting.
func (e *Executor) Restore(ctx context.Context, jobID, actor string) (time.Time, error) {
	e.control.Lock()
	defer e.control.Unlock()
	j, err := LoadJob(ctx, e.St, jobID)
	if err != nil {
		return time.Time{}, err
	}
	if j.State != JobPending || j.Meta.EarlyFrom == nil {
		return time.Time{}, fmt.Errorf("%w: nothing to restore", ErrStepState)
	}
	nb := *j.Meta.EarlyFrom
	j.Meta.EarlyFrom = nil
	if err := SetJobState(ctx, e.St, jobID, JobPending, "", &j.Meta, &nb); err != nil {
		return time.Time{}, err
	}
	e.Bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "job.restored", Actor: actor, JobID: jobID, Message: "job back to its planned time " + nb.Format(time.RFC3339)})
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
