// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"maps"

	"github.com/palermostest25/RackPilot/internal/model"
)

// pairedStartup is the common return path for a test and a nightly routine.
// The clock decides when to run. Only the recorded shutdown decides what to start.
func pairedStartup(inv *Inventory, down *Job, cfg Config) JobSpec {
	m := down.Meta
	m.Snapshot = maps.Clone(m.Snapshot)
	if m.Snapshot == nil {
		m.Snapshot = make(map[string]model.PowerState)
	}
	for _, st := range down.Steps {
		if st.Action == ActShutdown {
			m.Snapshot[st.SystemID] = beforeShutdown(st, down.Meta)
		}
	}
	wake := JobSpec{Kind: "startup", Priority: PrioScheduled, PlanOpts: PlanOptions{Kind: "scheduled"},
		Meta: JobMeta{ParentJobID: down.ID, ScheduleID: m.ScheduleID, ScheduleHash: m.ScheduleHash, TestRun: m.TestRun, Snapshot: m.Snapshot, MaxParallel: 2, StaggerSec: 20}}
	if m.TestRun {
		wake.Meta.MaxParallel = 3
		wake.Meta.StaggerSec = 3
	}
	for _, step := range down.Steps {
		simulated := down.DryRun && step.State == StepSimulated
		switch step.Action {
		case ActShutdown:
			if !simulated && !stoppedByController(step) {
				continue
			}
			sys, ok := inv.Systems[step.SystemID]
			if !ok || sys.RestorePolicy == "never" || sys.ControlPlane {
				continue
			}
			if !m.TestRun && sys.RestorePolicy != "always" && m.Snapshot[sys.ID] == model.StateOff {
				continue
			}
			wake.Targets = append(wake.Targets, step.SystemID)
		case ActOutletOff:
			if simulated || step.State == StepDone {
				wake.Outlets = append(wake.Outlets, step.SystemID)
			}
		}
	}
	// Ordered installations may require prerequisites. Independent hosts
	// must never synthesize a start for a machine the run did not stop.
	if !cfg.IndependentHosts && !m.TestRun {
		wake.Targets = RestoreSet(inv, wake.Targets, m.Snapshot, "previous", nil)
	}
	return wake
}

// Prefer positive observations made at dispatch over the warning-time cache.
func beforeShutdown(st Step, m JobMeta) model.PowerState {
	switch st.Before {
	case model.StateReady, model.StateOn, model.StateBooting, model.StateOff:
		return st.Before
	}
	return m.Snapshot[st.SystemID]
}

func stoppedByController(st Step) bool {
	return st.Action == ActShutdown && (st.State == StepDone || st.State == StepDoneUnverified) && st.Attempts > 0 && !st.Op.Noop && st.Evidence.Source != "operator"
}

// blockedGuestRecovery is evaluated at planning and again before dispatch.
// Never infer a failed node shutdown from network reachability or a timeout.
func (e *Executor) blockedGuestRecovery(ctx context.Context, inv *Inventory, meta JobMeta) map[string]bool {
	if !e.Cfg().RecoverBlockedGuests || meta.ParentJobID == "" || meta.ScheduleID == "" || meta.DomainID != "" || meta.OutletCut {
		return nil
	}
	down, err := LoadJob(ctx, e.St, meta.ParentJobID)
	if err != nil || down.Kind != "shutdown" || down.DryRun || down.Meta.Stopping || down.Meta.OutletCut || down.Meta.DomainID != "" || down.Meta.ScheduleID != meta.ScheduleID || down.Meta.ScheduleHash != meta.ScheduleHash || down.Meta.TestRun != meta.TestRun || (down.State != JobFailed && down.State != JobBlocked) || inventoryHash(inv, down) != down.Meta.InventoryHash {
		return nil
	}
	blocked := map[string]bool{}
	for _, st := range down.Steps {
		if !st.Terminal() {
			return nil
		}
		if inv.Systems[st.SystemID].Kind == model.KindProxmoxNode && st.Action == ActShutdown && st.State == StepBlocked && st.IssuedAt.IsZero() && (st.Attempts == 0 || (st.Attempts == 1 && st.Op.Noop && st.Method == string(model.MProxmoxNode))) {
			blocked[st.SystemID] = true
		}
	}
	recoverable := map[string]bool{}
	for _, st := range down.Steps {
		sys := inv.Systems[st.SystemID]
		before := beforeShutdown(st, down.Meta)
		if sys.Kind == model.KindGuest && blocked[sys.ParentID] && sys.RestorePolicy != "never" && (before == model.StateOn || before == model.StateReady) && stoppedByController(st) && st.State == StepDone && st.Method == string(model.MProxmoxGuest) && !st.IssuedAt.IsZero() {
			recoverable[st.SystemID] = true
		}
	}
	return recoverable
}
