// SPDX-License-Identifier: Apache-2.0
package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// Simple view edits one nightly rule and one physical strip. The request
// contains no device credentials, commands, protection flags or method edits.
type routineRequest struct {
	Schedule, Outlet, Down, Up string
	Hosts                      []string
	Grace                      int
	Outage, Restore            bool
	Mode, Revision, Confirm    string
	Wiring, Boot               bool
}

func (a *App) routine(r *http.Request) (any, error) {
	var q routineRequest
	if e := decode(r, &q); e != nil {
		return nil, e
	}
	if q.Mode != "preview" && q.Mode != "practice" && q.Mode != "enable" {
		return nil, errors.New("choose preview, practice or enable")
	}
	ctx := r.Context()
	inv, e := engine.LoadInventory(ctx, a.st)
	if e != nil {
		return nil, e
	}
	schedules, e := store.List[model.Schedule](ctx, a.st, store.KindSchedule)
	if e != nil {
		return nil, e
	}
	o, ok := inv.Outlets[q.Outlet]
	if !ok || !o.SmartPlug() || o.DeviceID == "" {
		return nil, errors.New("connect a smart plug first")
	}
	d, ok := inv.Domains[o.DomainID]
	if !ok || d.AlwaysOn {
		return nil, errors.New("choose a plug on a controllable UPS")
	}
	if q.Grace < 0 || q.Grace > 120 || len(q.Hosts) == 0 {
		return nil, errors.New("select the physical hosts and a wait of 0–120 minutes")
	}
	if a.cfg.Bool("automation.armed") {
		return nil, errors.New("automation is live. Disarm it in Settings before changing the whole routine")
	}
	// Bind the reviewed proposal to both the controls and the current inventory.
	snapshot, e := json.Marshal([]any{inv, schedules, q.Schedule, q.Outlet, q.Down, q.Up, q.Hosts, q.Grace, q.Outage, q.Restore, a.cfg.String("general.timezone")})
	if e != nil {
		return nil, e
	}
	revision := hash(string(snapshot))
	if q.Mode != "preview" && revision != q.Revision {
		return nil, errors.New("settings changed. Review the plan again")
	}
	sc := model.Schedule{Name: "Night", WarningMin: 5, Days: [7]bool{true, true, true, true, true, true, true}}
	var issues []string
	for _, x := range schedules {
		if x.ID == q.Schedule {
			sc = x
		} else if x.Armed && x.Enabled {
			issues = append(issues, "Another schedule is armed. Review "+x.Name+" in Expert view first.")
		}
	}
	if q.Schedule != "" && sc.ID == "" {
		return nil, errors.New("schedule no longer exists")
	}
	if len(sc.Targets.Groups)+len(sc.Targets.Sites)+len(sc.Targets.Domains) > 0 {
		return nil, errors.New("edit group or site schedules in Expert view")
	}
	for _, id := range sc.Targets.Systems {
		if !slices.Contains(q.Hosts, id) {
			return nil, errors.New("include every existing schedule target or edit this schedule in Expert view")
		}
		if s, ok := inv.Systems[id]; !ok || s.DomainID != d.ID || s.ParentID != "" {
			return nil, errors.New("this schedule includes guests or other UPS groups. Use Expert view")
		}
	}
	if sc.PauseUntil != nil && sc.PauseUntil.After(time.Now()) {
		issues = append(issues, "Resume this paused schedule in Expert view first.")
	}
	for _, other := range inv.Domains {
		if other.ID != d.ID && other.OutageArmed {
			issues = append(issues, "Another UPS is armed. Review "+other.Name+" in Expert view first.")
		}
	}
	if !q.Outage && d.OutageArmed {
		return nil, errors.New("this UPS already has an armed policy. Keep outage protection selected or edit it separately in Expert view")
	}
	sc.ShutdownAt, sc.StartAt, sc.Enabled, sc.StartEnabled, sc.OutletCut = q.Down, q.Up, true, true, true
	sc.Targets = model.Targets{Systems: q.Hosts}
	sc.Armed = q.Mode == "enable"
	if e = sc.Validate(); e != nil {
		return nil, e
	}
	changed := map[string]model.System{}
	selected := map[string]bool{}
	for _, id := range q.Hosts {
		s, ok := inv.Systems[id]
		if !ok || selected[id] || s.ParentID != "" || s.Kind == model.KindGuest || s.DomainID != d.ID || s.AlwaysOn || s.ControlPlane {
			return nil, errors.New("choose each physical host once, on the same UPS. Protected devices must stay powered")
		}
		selected[id] = true
		if len(s.OutletIDs) > 0 && !(len(s.OutletIDs) == 1 && s.OutletIDs[0] == o.ID) {
			return nil, fmt.Errorf("%s has another power feed. Check its wiring in Expert view", s.Name)
		}
		if q.Grace == 0 && !engine.HasTrustedObserver(s) {
			issues = append(issues, s.Name+" needs independent power status. Connect a BMC such as iLO, or review the risks of setting a wait after acknowledged shutdown.")
		}
		if s.ScheduleExcluded || s.Paused(time.Now()) || len(s.MethodsFor(model.RoleShutdown)) == 0 {
			issues = append(issues, s.Name+" needs a shutdown method and must be included in schedules.")
		}
		obs, ok := a.ex.Obs.Cached(id)
		if !ok || (obs.State != model.StateOn && obs.State != model.StateReady) || time.Since(obs.At) > max(2*a.cfg.Duration("telemetry.inventory_poll_sec", time.Second), time.Minute) {
			issues = append(issues, s.Name+" is not reporting online. Check its connection before enabling.")
		}
		if len(s.OutletIDs) == 0 {
			s.OutletIDs = []string{o.ID}
			changed[id] = s
			inv.Systems[id] = s
		}
	}
	for _, id := range inv.LoadsOn(o.ID) {
		if !selected[id] {
			return nil, fmt.Errorf("%s is already mapped to this plug. Include it or correct its wiring in Expert view", inv.Systems[id].Name)
		}
	}
	for _, other := range inv.Outlets {
		if other.ID != o.ID && (other.DeviceID == o.DeviceID || other.CutEnabled && other.DomainID == d.ID) {
			return nil, errors.New("multiple switched feeds need review in Expert view")
		}
	}
	o.UnverifiedGraceMin = q.Grace
	// Build the intended plan without committing or executing it.
	o.AlwaysOn = false
	o.CutEnabled = true
	o.Commissioned = true
	inv.Outlets[o.ID] = o
	for _, w := range engine.Validate(inv) {
		if w.Severity == "error" {
			issues = append(issues, w.Message)
		}
	}
	plan, e := engine.BuildShutdownPlan(inv, q.Hosts, engine.PlanOptions{Kind: "scheduled", OutletCut: true, Observed: a.ex.Obs.States(inv.SortedIDs())})
	if e != nil {
		return nil, e
	}
	var switches int
	for _, step := range plan.Steps {
		if step.Blocked != "" {
			issues = append(issues, step.Name+" · "+step.Blocked)
		}
		if step.Action == engine.ActOutletOff {
			switches++
			continue
		}
		s := inv.Systems[step.SystemID]
		if s.DomainID != d.ID || s.ParentID == "" && !selected[s.ID] {
			issues = append(issues, s.Name+" is also affected. Review dependencies in Expert view.")
		}
	}
	if switches != 1 {
		issues = append(issues, "The plan cannot switch this plug safely. Check all connected hosts.")
	}
	if q.Outage {
		if d.PolicyOwner != "rackpilot" && d.PolicyOwner != "coexist" || len(d.UPS) == 0 {
			return nil, errors.New("set up UPS monitoring and outage control in Expert view first")
		}
		if d.Policy.RecoveryMode == "list" {
			return nil, errors.New("custom recovery lists are managed in Expert view")
		}
		for _, s := range inv.Systems {
			if s.DomainID == d.ID && !s.ControlPlane && !s.AlwaysOn && s.ParentID == "" && !selected[s.ID] {
				issues = append(issues, "Outage protection would also affect "+s.Name+". Review this UPS in Expert view.")
			}
		}
		d.Policy.RecoveryMode = "remain_off"
		if q.Restore {
			d.Policy.RecoveryMode = "previous"
		}
		d.Policy.OutletCut = true
		if e = d.Policy.Validate(); e != nil {
			return nil, e
		}
		for _, ref := range d.UPS {
			src, err := store.Get[model.NUTSource](ctx, a.st, store.KindUPSSource, ref.SourceID)
			if err != nil || !src.AlwaysOn {
				issues = append(issues, "Confirm that the UPS monitor stays powered in UPS & outlets.")
			}
		}
	}
	if err := a.power.CheckRoutine(d, o); err != nil {
		issues = append(issues, err.Error())
	}
	if q.Mode == "preview" {
		return object{"revision": revision, "plan": plan, "issues": issues}, nil
	}
	if q.Mode == "enable" {
		if q.Confirm != "ARM" || !q.Wiring || !q.Boot {
			return nil, errors.New("verify the wiring and power return settings, then type ARM")
		}
		if len(issues) > 0 {
			return nil, errors.New(issues[0])
		}
	} else {
		if sc.ID != "" && slices.ContainsFunc(schedules, func(s model.Schedule) bool { return s.ID == sc.ID && s.Armed }) || d.OutageArmed {
			return nil, errors.New("use Expert view to change an already armed policy")
		}
		o.AlwaysOn = true
		o.CutEnabled = false
		o.Commissioned = false
	}
	now := time.Now().UTC()
	sc.ActiveSince = &now
	if sc.ID == "" {
		sc.ID = store.NewID("schedule")
	}
	d.OutageArmed = q.Outage && sc.Armed
	e = a.st.Tx(ctx, func(tx *sql.Tx) error {
		var active bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM jobs WHERE state IN ('pending','running','blocked','unknown'))").Scan(&active); err != nil {
			return err
		}
		if active {
			return errors.New("finish or cancel active jobs in Activity first")
		}
		for id, s := range changed {
			s.UpdatedAt = now
			if err := store.PutTx(ctx, tx, store.KindSystem, id, s); err != nil {
				return err
			}
		}
		if err := store.PutTx(ctx, tx, store.KindOutlet, o.ID, o); err != nil {
			return err
		}
		if err := store.PutTx(ctx, tx, store.KindSchedule, sc.ID, sc); err != nil {
			return err
		}
		if q.Outage {
			if err := store.PutTx(ctx, tx, store.KindDomain, d.ID, d); err != nil {
				return err
			}
		}
		if sc.Armed {
			_, err := tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES('automation.armed','true') ON CONFLICT(key) DO UPDATE SET value='true'")
			return err
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	if sc.Armed {
		if e = a.cfg.Reload(context.Background()); e != nil {
			return nil, e
		}
		a.stopped.Store(false)
	}
	return object{"id": sc.ID, "armed": sc.Armed}, nil
}
