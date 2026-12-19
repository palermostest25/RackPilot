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
		if opts.ProxmoxOwnsGuests && !spec.DryRun {
			opts.recoverGuests = e.blockedGuestRecovery(ctx, inv, spec.Meta)
		}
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
	if dry && !spec.DryRun && spec.Kind == "startup" && spec.Meta.ScheduleID != "" && spec.Meta.ParentJobID != "" {
		return nil, errors.New("controller disarmed before paired startup")
	}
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
