// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// Blocker is one reason a shutdown would leave something powered.
type Blocker struct {
	SystemID string   `json:"system_id,omitempty"`
	Name     string   `json:"name"`
	VMID     int      `json:"vmid,omitempty"`
	Reason   string   `json:"reason"`
	Action   string   `json:"action"`
	Hosts    []string `json:"hosts"` // what stays on because of it
	// Transient problems (a backup, a migration) usually clear by themselves.
	Transient bool `json:"transient"`
}

// Text is the alert for one blocker.
func (b Blocker) Text() string {
	who := b.Name
	if b.VMID > 0 {
		who = fmt.Sprintf("%s (ID %d)", b.Name, b.VMID)
	}
	t := who + " " + strings.TrimRight(b.Reason, ". ") + "."
	if len(b.Hosts) > 0 {
		t += " Would stay on: " + nameList(b.Hosts) + "."
	}
	if b.Action != "" {
		t += " To fix: " + strings.TrimRight(b.Action, ". ") + "."
	}
	return t
}

// GuestReport is what reading the hypervisor changed and found.
type GuestReport struct {
	Changes  []string  `json:"changes"`
	Blockers []Blocker `json:"blockers"`
}

// SyncGuests reconciles the registered guests with the hypervisor. The guard
// runs the write only while no live job depends on the inventory.
type SyncGuests func(ctx context.Context, guard func(func() error) error) (GuestReport, error)

const syncTimeout = 45 * time.Second

func (e *Executor) syncGuests(ctx context.Context) (GuestReport, error) {
	if e.Guests == nil {
		return GuestReport{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	rep, err := e.Guests(ctx, e.whenIdle(ctx))
	if len(rep.Changes) > 0 {
		e.Bus.Emit(ctx, events.Event{Severity: model.SevInfo, Category: "inventory.synced", Message: "Guest list updated from Proxmox: " + strings.Join(rep.Changes, "; ")})
	}
	if errors.Is(err, errBusy) {
		err = nil
	}
	return rep, err
}

// replan reads the hypervisor again when a scheduled shutdown is due and
// rebuilds its steps, so a guest created, deleted or excluded during the
// warning period is handled. Steps the operator skipped stay skipped.
func (e *Executor) replan(ctx context.Context, id string) {
	_, syncErr := e.syncGuests(ctx)
	if syncErr != nil {
		// The plan from the warning still applies, and the node check before
		// host shutdown still refuses while any guest is running.
		e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "step.inventory", JobID: id, Message: "Could not read the guest list before shutdown; using the plan from the warning. " + syncErr.Error()})
	}
	e.control.Lock()
	defer e.control.Unlock()
	j, err := LoadJob(ctx, e.St, id)
	if err != nil || j.State != JobPending {
		return
	}
	sc, err := store.Get[model.Schedule](ctx, e.St, store.KindSchedule, j.Meta.ScheduleID)
	if err != nil || scheduleHash(sc) != j.Meta.ScheduleHash {
		return // the schedule itself changed: the job blocks with that reason
	}
	inv, err := LoadInventory(ctx, e.St)
	if err != nil || inventoryHash(inv, j) == j.Meta.InventoryHash {
		return
	}
	plan, err := BuildShutdownPlan(inv, inv.Expand(sc.Targets), PlanOptions{Kind: "scheduled", OutletCut: j.Meta.OutletCut, IncludePaused: j.Meta.IncludePaused, Observed: e.Obs.States(inv.SortedIDs())})
	if err != nil {
		return
	}
	skipped := map[string]Step{}
	for _, s := range j.Steps {
		if s.State == StepSkipped {
			skipped[s.SystemID] = s
		}
	}
	was := len(j.Steps)
	j.Plan, j.Steps = *plan, plan.jobSteps(j.ID)
	for i := range j.Steps {
		if old, ok := skipped[j.Steps[i].SystemID]; ok {
			j.Steps[i].State, j.Steps[i].LastError = old.State, old.LastError
		}
	}
	if j.Meta.Snapshot == nil {
		j.Meta.Snapshot = map[string]model.PowerState{}
	}
	for id, st := range plan.Snapshot {
		if old, ok := j.Meta.Snapshot[id]; !ok || old == model.StateUnknown {
			j.Meta.Snapshot[id] = st
		}
	}
	j.Meta.InventoryHash = inventoryHash(inv, j)
	if err := replaceSteps(ctx, e.St, j); err != nil {
		return
	}
	e.Bus.Emit(ctx, events.Event{Severity: model.SevInfo, Category: "job.replanned", JobID: id, Message: fmt.Sprintf("Plan updated to the current inventory: %d steps (was %d)", len(j.Steps), was), Detail: map[string]any{"plan": plan.Describe()}})
}

// planCurrent needs the control lock: no sync can change the inventory until
// the job has started.
func (e *Executor) planCurrent(ctx context.Context, j *Job) bool {
	inv, err := LoadInventory(ctx, e.St)
	return err != nil || inventoryHash(inv, j) == j.Meta.InventoryHash
}

func replaceSteps(ctx context.Context, st *store.Store, j *Job) error {
	meta, err := json.Marshal(j.Meta)
	if err != nil {
		return err
	}
	plan, err := json.Marshal(j.Plan)
	if err != nil {
		return err
	}
	return st.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM job_steps WHERE job_id=?", j.ID); err != nil {
			return err
		}
		for _, s := range j.Steps {
			if err := upsertStep(ctx, tx, s); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, "UPDATE jobs SET plan=?,snapshot=?,updated_at=? WHERE id=? AND state=?", string(plan), string(meta), time.Now().UnixMilli(), j.ID, JobPending)
		return err
	})
}

// ---- a host that stays on ----------------------------------------------------

// StorageUser is implemented by hosts that can list the network storage they
// use, and NASUser by NAS systems that can list what is using them. Both must
// report an error when they cannot tell.
type StorageUser interface {
	StorageUse(ctx context.Context, t adapters.Target, nas []string) ([]string, error)
}
type NASUser interface {
	InUse(ctx context.Context, t adapters.Target) ([]string, error)
}

// nasIdle returns nil only when every dependent is off or provably does not
// use the NAS, and the NAS itself reports no clients and no work.
func (e *Executor) nasIdle(ctx context.Context, inv *Inventory, sys model.System, cfg Config) error {
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	methods := sys.MethodsFor(model.RoleShutdown)
	if len(methods) == 0 {
		return errors.New("it has no shutdown method")
	}
	t := TargetFor(inv, sys, methods[0], e.Obs.Secret)
	addrs := []string{sys.Name, sys.Host}
	if t.Integration != nil {
		addrs = append(addrs, t.Integration.Endpoint)
	}
	for _, id := range BuildGraph(inv).After[sys.ID] {
		dep := inv.Systems[id]
		if freshOff(e.Obs.Observe(ctx, inv, dep), cfg) {
			continue
		}
		dm := dep.MethodsFor(model.RoleShutdown)
		if dep.Kind != model.KindProxmoxNode || len(dm) == 0 {
			return fmt.Errorf("%s depends on it and is still on", dep.Name)
		}
		ad, err := e.Reg.Get(dm[0].Type)
		if err != nil {
			return err
		}
		user, ok := ad.(StorageUser)
		if !ok {
			return fmt.Errorf("%s is still on and its storage cannot be checked", dep.Name)
		}
		uses, err := user.StorageUse(ctx, TargetFor(inv, dep, dm[0], e.Obs.Secret), addrs)
		if err != nil {
			return fmt.Errorf("the storage used by %s could not be checked: %w", dep.Name, err)
		}
		if len(uses) > 0 {
			return fmt.Errorf("%s is still on and uses network storage %s", dep.Name, nameList(uses))
		}
	}
	ad, err := e.Reg.Get(methods[0].Type)
	if err != nil {
		return err
	}
	nas, ok := ad.(NASUser)
	if !ok {
		return errors.New("its clients cannot be checked")
	}
	uses, err := nas.InUse(ctx, t)
	if err != nil {
		return fmt.Errorf("its clients could not be checked: %w", err)
	}
	if len(uses) > 0 {
		return fmt.Errorf("it is in use: %s", nameList(uses))
	}
	return nil
}

// releaseNAS looks once at a NAS that only waits for a host that stays on. It
// may shut down by itself when that is proven safe. Otherwise it stays on and
// the step says why.
func (e *Executor) releaseNAS(ctx context.Context, id string, cfg Config) {
	if !cfg.IdleNAS {
		return
	}
	j, err := LoadJob(ctx, e.St, id)
	if err != nil || j.DryRun || j.Kind != "shutdown" || j.Meta.ScheduleID == "" || j.Meta.TestRun || j.Meta.Stopping {
		return
	}
	inv, err := LoadInventory(ctx, e.St)
	if err != nil {
		return
	}
	var wait []Step
	for _, s := range j.Steps {
		sys := inv.Systems[s.SystemID]
		if sys.Kind == model.KindTrueNAS && s.Action == ActShutdown && s.State == StepBlocked && s.Attempts == 0 && s.LastError == "" && strings.HasPrefix(s.BlockedBy, "waiting on ") {
			wait = append(wait, s)
		} else if !s.Terminal() && s.Action == ActShutdown {
			return // something may still turn off
		}
	}
	for _, s := range wait {
		why := e.nasIdle(ctx, inv, inv.Systems[s.SystemID], cfg)
		e.control.Lock()
		cur, err := LoadJob(ctx, e.St, id)
		if err == nil && !cur.Meta.Stopping && cur.Steps[s.Idx].State == StepBlocked {
			if why == nil {
				s.State, s.BlockedBy, s.Override = StepPending, "", true
				s.LastError = "nothing uses it: shutting it down although another host stays on"
			} else {
				s.LastError = keptOn + why.Error()
			}
			if SaveStep(ctx, e.St, s) == nil {
				e.emitStep(ctx, j, &s, model.SevWarning, "step.nas", s.Name+": "+s.LastError)
			}
		}
		e.control.Unlock()
	}
}

// followUp finishes a shutdown that stopped on something which has cleared
// since: a guest that took longer than its timeout, or a backup that held the
// host. It only looks, and retries the host request that was refused before
// anything was sent once the same check passes.
func (e *Executor) followUp(ctx context.Context) {
	rows, err := queryJobs(ctx, e.St, `WHERE state='blocked' AND kind='shutdown' AND dry_run=0 AND priority=?`, PrioScheduled)
	if err != nil || !e.Armed() {
		return
	}
	now := e.Now()
	for _, row := range rows {
		if row.Meta.ScheduleID == "" || row.Meta.TestRun || now.Sub(row.NotBefore) > followUpFor || row.Meta.WakeAt != nil && row.Meta.WakeAt.Sub(now) < time.Hour {
			continue
		}
		j, err := LoadJob(ctx, e.St, row.ID)
		if err != nil || !j.settled() {
			continue
		}
		inv, err := LoadInventory(ctx, e.St)
		if err != nil || e.checkSchedule(ctx, j, inv) != nil {
			continue
		}
		for _, s := range j.Steps {
			sys := inv.Systems[s.SystemID]
			if s.Action != ActShutdown || s.State != StepBlocked || s.BlockedBy != "" {
				continue
			}
			if sys.Kind == model.KindGuest && freshOff(e.Obs.Observe(ctx, inv, sys), e.Cfg()) {
				_ = e.Recheck(ctx, j.ID, s.Idx, "scheduler")
				continue
			}
			if sys.Kind == model.KindProxmoxNode && s.refused() && e.nodeReady(ctx, inv, sys) == nil {
				_ = e.mutateStep(ctx, j.ID, s.Idx, "scheduler", func(_ *Job, s *Step) (string, error) {
					if s.State != StepBlocked || !s.refused() {
						return "", ErrStepState
					}
					s.State, s.Attempts, s.Op, s.LastError, s.Deadline = StepPending, 0, adapters.OpRef{}, "", time.Time{}
					return s.Name + " is ready to shut down now", nil
				})
			}
		}
	}
}

// followUpFor is how long after the planned time a shutdown may still finish.
const followUpFor = 3 * time.Hour

// keptOn starts the reason of a NAS that stays on with its host.
const keptOn = "kept on because "

const refusedDetail = "node preflight refused shutdown"

// refused reports that the host's own check said no before anything was sent.
func (s *Step) refused() bool {
	return s.Method == string(model.MProxmoxNode) && s.IssuedAt.IsZero() && s.Attempts == 1 && s.Op.Noop && s.Op.Detail == refusedDetail
}

func (e *Executor) nodeReady(ctx context.Context, inv *Inventory, sys model.System) error {
	methods := sys.MethodsFor(model.RoleShutdown)
	if len(methods) == 0 {
		return adapters.ErrNotConfigured
	}
	ad, err := e.Reg.Get(methods[0].Type)
	if err != nil {
		return err
	}
	check, ok := ad.(interface {
		CheckShutdown(context.Context, adapters.Target) error
	})
	if !ok {
		return adapters.ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	return check.CheckShutdown(ctx, TargetFor(inv, sys, methods[0], e.Obs.Secret))
}
