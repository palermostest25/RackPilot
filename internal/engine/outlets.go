// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
)

func (e *Executor) issueOutlet(ctx context.Context, j *Job, inv *Inventory, s *Step, cfg Config) {
	o, ok := inv.Outlets[s.SystemID]
	if !ok {
		s.State, s.LastError = StepFailed, "outlet no longer exists"
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	block := func(msg string) {
		s.State, s.LastError = StepBlocked, msg
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", "outlet "+o.Name+": "+msg)
	}
	if !o.Commissioned {
		block("outlet is not commissioned")
		return
	}
	if s.Action == ActOutletOff {
		switch {
		case !o.CutEnabled || !o.Commissioned:
			block("outlet cut is not enabled and commissioned")
			return
		case o.AlwaysOn || inv.Domains[o.DomainID].AlwaysOn:
			block("outlet is always-on")
			return
		}
		// Every load needs fresh, trusted off evidence now.
		loads := inv.LoadsOn(o.ID)
		if len(loads) == 0 || len(loads) != len(s.Depends) {
			block("outlet load mapping changed")
			return
		}
		var evidence []Observation
		var silent []string
		var waiting bool
		for _, l := range loads {
			ls := inv.Systems[l]
			if ls.ControlPlane || ls.AlwaysOn || inv.Domains[ls.DomainID].AlwaysOn || ls.Paused(e.Now()) || !dependsOn(j, s, l) {
				block("feeds control-plane/always-on system " + ls.Name)
				return
			}
			if j.DryRun {
				continue // the simulation shows the cut; evidence is checked in a live run
			}
			obs := e.Obs.Observe(ctx, inv, ls)
			if freshOff(obs, cfg) {
				evidence = append(evidence, obs)
				continue
			}
			// Owner-set grace: a load that acknowledged its shutdown and then
			// stopped answering counts as off once the grace period passes.
			dep := loadStep(j, s, l)
			until := graceUntil(inv, j, s, dep)
			if until.IsZero() {
				block(fmt.Sprintf("load %s is not confirmed off by independent evidence (observed %s, trusted=%v); not cutting", ls.Name, obs.State, obs.Trusted))
				return
			}
			if obs.State != model.StateUnreachable {
				block(fmt.Sprintf("load %s is no longer silent (observed %s); not cutting", ls.Name, obs.State))
				return
			}
			now := e.Now()
			if wait := until.Sub(now); wait > 0 {
				if s.LastError == "" {
					e.emitStep(ctx, j, s, model.SevInfo, "step.waiting", fmt.Sprintf("outlet %s: %s stopped answering after shutdown, recheck in %s", o.Name, ls.Name, wait.Round(time.Second)))
				}
				s.Deadline = now.Add(min(wait, 15*time.Second)).UTC()
				s.LastError = fmt.Sprintf("waiting %d min after %s stopped answering", o.UnverifiedGraceMin, ls.Name)
				waiting = true
				continue
			}
			silent = append(silent, ls.Name)
		}
		if waiting {
			_ = SaveStep(ctx, e.St, *s)
			return
		}
		for _, obs := range evidence {
			if !freshOff(obs, cfg) {
				block("off evidence expired while checking shared loads")
				return
			}
		}
		if o.StandbyMaxW > 0 && !j.DryRun {
			m, ok := e.Outlets.(OutletMeter)
			if !ok {
				block("standby power limit set but the outlet cannot be metered")
				return
			}
			w, err := m.PowerW(ctx, o)
			if err != nil {
				block("could not read the outlet's power draw: " + err.Error())
				return
			}
			if w > o.StandbyMaxW {
				block(fmt.Sprintf("outlet still draws %.1f W (limit %.1f W): a load is still running; not cutting", w, o.StandbyMaxW))
				return
			}
		}
		if len(silent) > 0 {
			e.emitStep(ctx, j, s, model.SevNotice, "step.grace", fmt.Sprintf("outlet %s: %s silent for %d min after acknowledged shutdown (owner grace rule)", o.Name, strings.Join(silent, ", "), o.UnverifiedGraceMin))
		}
	}
	if j.DryRun {
		s.State, s.LastError = StepSimulated, fmt.Sprintf("dry run: would switch outlet %s %s", o.Name, map[Action]string{ActOutletOff: "OFF", ActOutletOn: "ON"}[s.Action])
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevInfo, "step.simulated", s.LastError)
		return
	}
	if e.Outlets == nil {
		block("no outlet controller available")
		return
	}
	s.State, s.Method = StepIssuing, "outlet:"+o.Source
	s.Attempts++
	if !e.claim(ctx, j, s) {
		return
	}
	s.IssuedAt = e.Now().UTC()
	var err error
	if s.Action == ActOutletOff {
		err = e.Outlets.Off(ctx, o)
	} else {
		err = e.Outlets.On(ctx, o)
	}
	if err != nil {
		// Never retry an outlet toggle blindly.
		block("outlet command failed: " + err.Error())
		return
	}
	want := "off"
	if s.Action == ActOutletOn {
		want = "on"
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(500 * time.Millisecond):
	}
	st, serr := e.Outlets.State(ctx, o)
	if serr != nil || st != want {
		s.State, s.LastError = StepUnknown, fmt.Sprintf("outlet command acknowledged but state reads %q: verify physically", st)
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevWarning, "step.unknown", "outlet "+o.Name+": "+s.LastError)
		return
	}
	s.State, s.LastError = StepDone, ""
	_ = SaveStep(ctx, e.St, *s)
	e.emitStep(ctx, j, s, model.SevNotice, "step.done", fmt.Sprintf("outlet %s switched %s", o.Name, want))
}

// graceUntil is scoped to one acknowledged shutdown and one planned cut.
// A storage server may be asked to shut down after a physical client on
// the very same strip has remained silent for the full owner-set delay.
// This never satisfies guest, unrelated dependency or startup checks.
func graceUntil(inv *Inventory, j *Job, s, dep *Step) time.Time {
	var none time.Time
	if dep == nil || dep.Action != ActShutdown || dep.State != StepDoneUnverified ||
		dep.Attempts == 0 || dep.IssuedAt.IsZero() || dep.UpdatedAt.IsZero() ||
		dep.Evidence.State != model.StateUnreachable || dep.Evidence.Source == "operator" ||
		dep.Method == string(model.MManual) || dep.Method == "" || j.DryRun {
		return none
	}
	client, ok := inv.Systems[dep.SystemID]
	if !ok || client.ParentID != "" || client.Kind == model.KindGuest || client.AlwaysOn || client.ControlPlane || HasTrustedObserver(client) || len(client.OutletIDs) != 1 {
		return none
	}
	o, ok := inv.Outlets[client.OutletIDs[0]]
	if !ok || o.DomainID != client.DomainID || inv.Domains[o.DomainID].AlwaysOn || o.AlwaysOn || !o.CutEnabled || !o.Commissioned || o.UnverifiedGraceMin <= 0 {
		return none
	}
	since := dep.UpdatedAt
	if dep.IssuedAt.After(since) {
		since = dep.IssuedAt
	}
	until := since.Add(time.Duration(o.UnverifiedGraceMin) * time.Minute)
	if s.Action == ActOutletOff && s.SystemID == o.ID {
		return until
	}
	switch client.Kind {
	case model.KindProxmoxNode, model.KindServer, model.KindLinux, model.KindWindows, model.KindMacOS:
	default:
		return none
	}
	storage := inv.Systems[s.SystemID]
	if s.Action != ActShutdown || !j.Meta.OutletCut || !o.SmartPlug() ||
		(storage.Kind != model.KindNAS && storage.Kind != model.KindTrueNAS) ||
		storage.ParentID != "" || storage.DomainID != o.DomainID ||
		len(storage.OutletIDs) != 1 || storage.OutletIDs[0] != o.ID || !dependsOn(j, s, client.ID) {
		return none
	}
	for i := range j.Steps {
		cut := &j.Steps[i]
		if cut.Action == ActOutletOff && cut.SystemID == o.ID && cut.State == StepPending &&
			dependsOn(j, cut, storage.ID) && dependsOn(j, cut, client.ID) {
			return until
		}
	}
	return none
}

// loadStep returns the shutdown step for a load that s depends on.
func loadStep(j *Job, s *Step, systemID string) *Step {
	for _, d := range s.Depends {
		for i := range j.Steps {
			if j.Steps[i].Idx == d && j.Steps[i].SystemID == systemID && j.Steps[i].Action == ActShutdown {
				return &j.Steps[i]
			}
		}
	}
	return nil
}
