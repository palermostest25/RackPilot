// SPDX-License-Identifier: Apache-2.0
package server

import (
	"context"
	"errors"
	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"net/http"
	"strings"
	"time"
)

func (a *App) test(r *http.Request) (any, error) {
	var x struct{ ID string }
	if e := decode(r, &x); e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	inv, e := engine.LoadInventory(ctx, a.st)
	if e != nil {
		return nil, e
	}
	s, ok := inv.Systems[x.ID]
	if !ok {
		return nil, errors.New("unknown system")
	}
	out := []adapters.TestResult{}
	for _, m := range s.Methods {
		ad, e := a.ex.Reg.Get(m.Type)
		var res adapters.TestResult
		if e == nil {
			res, e = ad.Test(ctx, engine.TargetFor(inv, s, m, a.vault.Get))
		}
		if e != nil {
			res.OK = false
			res.Message = secrets.RedactString(e.Error())
		}
		out = append(out, res)
	}
	a.ex.Obs.Observe(ctx, inv, s)
	return out, nil
}
func (a *App) action(r *http.Request, p string, u user) (any, error) {
	var x struct {
		ID, Action, Confirm string
		Idx, Minutes        int
		Systems             []string
		DryRun              bool `json:"dry_run"`
	}
	if e := decode(r, &x); e != nil {
		return nil, e
	}
	ctx := r.Context()
	if p == "job" {
		j, e := engine.LoadJob(ctx, a.st, x.ID)
		if e != nil {
			return nil, e
		}
		if j.Priority >= engine.PrioOutage && x.Action != "recheck" {
			return nil, errors.New("outage protection owns this job")
		}
		switch x.Action {
		case "abort":
			return nil, a.ex.Abort(ctx, x.ID, u.Username)
		case "cancel":
			return nil, a.ex.Cancel(ctx, x.ID, u.Username, "operator cancellation")
		case "retry":
			return nil, a.ex.Retry(ctx, x.ID, x.Idx, u.Username)
		case "recheck":
			return nil, a.ex.Recheck(ctx, x.ID, x.Idx, u.Username)
		case "start_now":
			return nil, a.ex.StartNow(ctx, x.ID, x.Idx, u.Username)
		case "skip":
			return nil, a.sc.Skip(ctx, j.OccurrenceKey, u.Username)
		case "delay":
			if x.Minutes > 0 && x.Minutes <= 1440 {
				return a.sc.Delay(ctx, j.OccurrenceKey, time.Duration(x.Minutes)*time.Minute, a.cfg.Duration("scheduler.max_delay_min", time.Minute), u.Username)
			}
		}
		return nil, errors.New("invalid job action")
	}
	if x.Action != "shutdown" && x.Action != "startup" || len(x.Systems) == 0 {
		return nil, errors.New("choose an action and at least one system")
	}
	inv, e := engine.LoadInventory(ctx, a.st)
	if e != nil {
		return nil, e
	}
	seen := map[string]bool{}
	for _, id := range x.Systems {
		if _, ok := inv.Systems[id]; !ok || seen[id] {
			return nil, errors.New("unknown or duplicate system")
		}
		seen[id] = true
	}
	opts := engine.PlanOptions{Kind: "manual", Observed: a.ex.Obs.States(inv.SortedIDs())}
	if p == "plan" {
		if x.Action == "shutdown" {
			return engine.BuildShutdownPlan(inv, x.Systems, opts)
		}
		return engine.BuildStartupPlan(inv, x.Systems, nil, a.ex.Cfg().StartupOptions(opts))
	}
	if !x.DryRun {
		if x.Confirm != strings.ToUpper(x.Action) || !a.ex.Armed() {
			return nil, errors.New("arm automation and confirm the action first")
		}
		if a.sc.Suppressed(x.Systems) {
			return nil, errors.New("outage protection active or mains status unavailable")
		}
	}
	return a.ex.Create(ctx, engine.JobSpec{Kind: x.Action, Targets: x.Systems, Reason: "Manual " + x.Action, Priority: engine.PrioManual, RequestedBy: u.Username, DryRun: x.DryRun, PlanOpts: opts})
}
