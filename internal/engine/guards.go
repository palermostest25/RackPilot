// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// Evidence comes from the adapter clock, even if the scheduler's civil
// clock is simulated. Never refresh its age just by merging observations.
func freshOff(obs Observation, cfg Config) bool {
	age := cfg.EvidenceMaxAge
	if age <= 0 {
		age = time.Minute
	}
	return obs.State == model.StateOff && obs.Trusted && !obs.At.IsZero() && time.Since(obs.At) >= 0 && time.Since(obs.At) <= age
}

func (e *Executor) goalMet(ctx context.Context, sys model.System, o Observation, want model.PowerState, cfg Config) bool {
	if want == model.StateOff {
		return freshOff(o, cfg)
	}
	return (o.State == model.StateOn || o.State == model.StateReady) && e.ready(ctx, sys) == nil
}

func groupBusy(inv *Inventory, j *Job, s *Step) bool {
	for _, gid := range inv.Systems[s.SystemID].GroupIDs {
		limit := inv.Groups[gid].MaxParallel
		if limit <= 0 {
			continue
		}
		for _, other := range j.Steps {
			if (other.State == StepIssuing || other.State == StepIssued || other.State == StepManual) && slices.Contains(inv.Systems[other.SystemID].GroupIDs, gid) {
				limit--
				if limit == 0 {
					return true
				}
			}
		}
	}
	return false
}

func dependsOn(j *Job, s *Step, id string) bool {
	for _, idx := range s.Depends {
		if idx >= 0 && idx < len(j.Steps) && j.Steps[idx].SystemID == id {
			return true
		}
	}
	return false
}

// Recheck after the warning period, including dependencies excluded by
// the planner because they appeared off at the time.
func (e *Executor) preflight(ctx context.Context, j *Job, inv *Inventory, s *Step, cfg Config) error {
	if s.Action == ActOutletOff || s.Action == ActOutletOn {
		return nil
	}
	sys, ok := inv.Systems[s.SystemID]
	if !ok {
		return errors.New("system no longer exists")
	}
	if j.Meta.DomainID != "" && j.Meta.DomainID != sys.DomainID {
		return errors.New("outside the outage power domain")
	}
	if sys.Paused(e.Now()) && !j.Meta.IncludePaused || sys.ScheduleExcluded && j.Meta.ScheduleID != "" {
		return errors.New("system paused or excluded")
	}
	if s.Action == ActShutdown {
		if sys.AlwaysOn || sys.ControlPlane || inv.Domains[sys.DomainID].AlwaysOn {
			return errors.New("protected system or domain")
		}
		if s.Override {
			if err := e.nasIdle(ctx, inv, sys, cfg); err != nil {
				return fmt.Errorf(keptOn+"%w", err)
			}
		} else if !j.DryRun {
			for _, id := range BuildGraph(inv).After[sys.ID] {
				dep := inv.Systems[id]
				obs := e.Obs.Observe(ctx, inv, dep)
				if !freshOff(obs, cfg) {
					until := graceUntil(inv, j, s, loadStep(j, s, id))
					if !until.IsZero() && !e.Now().Before(until) && obs.State == model.StateUnreachable {
						continue
					}
					return fmt.Errorf("%s is not independently confirmed off", dep.Name)
				}
			}
		}
	} else if s.Action == ActStart {
		if j.Priority != PrioManual && sys.RestorePolicy == "never" {
			return errors.New("automatic restore disabled")
		}
		// Startup never requires another system to be ready: ordering is
		// handled by the plan, and every system is started on its own merit.
	} else {
		return errors.New("unknown action")
	}
	return nil
}

// Commit intent under the same lock as cancel, abort and admission. A
// worker may have spent seconds observing devices since its last DB read.
func (e *Executor) claim(ctx context.Context, j *Job, s *Step) bool {
	inv, policyErr := LoadInventory(ctx, e.St)
	if policyErr == nil && j.Meta.InventoryHash != "" && inventoryHash(inv, j) != j.Meta.InventoryHash {
		policyErr = errors.New("target, dependency or outlet configuration changed, replan required")
	}
	if policyErr == nil {
		policyErr = e.checkSchedule(ctx, j, inv)
	}
	e.control.Lock()
	defer e.control.Unlock()
	current, err := LoadJob(ctx, e.St, j.ID)
	if err != nil || current.DryRun || current.Meta.Hold || current.Meta.Stopping || (current.State != JobRunning && current.State != JobBlocked) || s.Idx < 0 || s.Idx >= len(current.Steps) {
		return false
	}
	saved := current.Steps[s.Idx]
	if saved.State != StepPending || saved.SystemID != s.SystemID || saved.Action != s.Action || saved.Attempts != s.Attempts-1 {
		return false
	}
	for _, idx := range saved.Depends {
		if current.Kind == "startup" {
			break // ordering only, enforced by the executor loop
		}
		if saved.Override {
			break // an idle NAS, see preflight
		}
		if inv != nil && idx >= 0 && idx < len(current.Steps) {
			until := graceUntil(inv, current, &saved, &current.Steps[idx])
			if !until.IsZero() && !e.Now().Before(until) {
				continue
			}
		}
		if idx < 0 || idx >= len(current.Steps) || !current.Steps[idx].Succeeded() || current.Steps[idx].State == StepSimulated {
			return false
		}
	}
	if inv != nil && s.Action == ActStart && inv.Systems[s.SystemID].Kind == model.KindGuest && e.Cfg().GuestBootGrace <= 0 && !e.blockedGuestRecovery(ctx, inv, current.Meta)[s.SystemID] {
		policyErr = errors.New("Proxmox manages guest startup")
	}
	if !e.Armed() {
		policyErr = errors.New("controller disarmed")
	}
	if j.Meta.DomainID != "" {
		d, err := store.Get[model.Domain](ctx, e.St, store.KindDomain, j.Meta.DomainID)
		if err != nil || !d.OutageArmed || (d.PolicyOwner != "coexist" && d.PolicyOwner != "rackpilot") || d.AlwaysOn || d.Policy.Validate() != nil {
			policyErr = errors.New("domain is no longer armed for orchestration")
		}
	}
	if policyErr == nil {
		if err := SaveStep(ctx, e.St, *s); err == nil {
			return true
		}
		policyErr = errors.New("unable to persist command intent")
	}
	*s = saved
	s.State, s.LastError = StepBlocked, policyErr.Error()
	_ = SaveStep(ctx, e.St, *s)
	e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", s.Name+": "+s.LastError)
	return false
}

// Bind a delayed job to the devices and mappings that the operator
// reviewed. Edits at unrelated sites must not interrupt this job.
func inventoryHash(inv *Inventory, j *Job) string {
	graph := BuildGraph(inv)
	selected := map[string]bool{}
	outlets := map[string]model.Outlet{}
	for _, step := range j.Steps {
		id := step.SystemID
		if step.Action == ActOutletOff || step.Action == ActOutletOn {
			outlets[id] = inv.Outlets[id]
			for _, load := range inv.LoadsOn(id) {
				selected[load] = true
			}
			continue
		}
		selected[id] = true
		for _, dep := range graph.After[id] {
			selected[dep] = true
		}
		for _, dep := range graph.Before[id] {
			selected[dep] = true
		}
	}
	view := Inventory{Systems: map[string]model.System{}, Outlets: outlets, Domains: map[string]model.Domain{}, Sites: map[string]model.Site{}, Integrations: map[string]model.Integration{}}
	for id := range selected {
		sys := inv.Systems[id]
		view.Systems[id] = sys
		view.Domains[sys.DomainID] = inv.Domains[sys.DomainID]
		view.Sites[sys.SiteID] = inv.Sites[sys.SiteID]
		for _, m := range sys.Methods {
			view.Integrations[m.IntegrationID] = inv.Integrations[m.IntegrationID]
		}
	}
	b, _ := json.Marshal(view)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
