// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/adapters/proxmox"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
)

const guestWaitDetail = "waiting for Proxmox to start it on boot"

// startInProgress reports whether an earlier startup step may still change
// by itself (pending, sent, or being sent).
func startInProgress(s *Step) bool {
	switch s.State {
	case StepPending, StepIssuing, StepIssued:
		return true
	}
	return false
}

func (e *Executor) methods(s model.System, action Action) []model.Method {
	if action == ActStart {
		return s.MethodsFor(model.RoleStart)
	}
	return s.MethodsFor(model.RoleShutdown)
}

func (e *Executor) wantState(a Action) model.PowerState {
	if a == ActStart || a == ActOutletOn {
		return model.StateOn
	}
	return model.StateOff
}

func (e *Executor) emitStep(ctx context.Context, j *Job, s *Step, sev model.Severity, cat, msg string) {
	e.Bus.Emit(ctx, events.Event{Severity: sev, Category: cat, JobID: j.ID, Target: s.SystemID, Message: msg,
		Detail: map[string]any{"step": s.Idx, "action": string(s.Action), "method": s.Method, "state": s.State, "attempts": s.Attempts, "dry_run": j.DryRun}})
}

func (e *Executor) issue(ctx context.Context, j *Job, inv *Inventory, s *Step, cfg Config) {
	if err := e.preflight(ctx, j, inv, s, cfg); err != nil {
		s.State, s.LastError = StepBlocked, err.Error()
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", s.Name+": "+s.LastError)
		return
	}
	if s.Action == ActOutletOff || s.Action == ActOutletOn {
		e.issueOutlet(ctx, j, inv, s, cfg)
		return
	}
	sys, ok := inv.Systems[s.SystemID]
	if !ok {
		s.State, s.LastError = StepFailed, "system no longer exists"
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	// Fresh observation first: already in the wanted state means no command.
	obs := e.Obs.Observe(ctx, inv, sys)
	want := e.wantState(s.Action)
	if s.Action == ActStart && !j.DryRun && (obs.State == model.StateBooting || obs.State == model.StateOn || obs.State == model.StateReady) && !e.goalMet(ctx, sys, obs, want, cfg) {
		// BIOS auto-start and hypervisor onboot may already be in progress.
		s.State, s.Op.Noop, s.Op.NoRetry = StepIssued, true, true
		s.IssuedAt = e.Now().UTC()
		s.Deadline = s.IssuedAt.Add(time.Duration(s.TimeoutSec) * time.Second)
		s.LastError = "already powering on, waiting for readiness"
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	if e.goalMet(ctx, sys, obs, want, cfg) {
		s.State, s.Evidence = StepNoop, bestEvidence(obs)
		s.LastError = ""
		if j.DryRun {
			s.State = StepSimulated
			s.LastError = "dry run: already " + string(want)
		}
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevInfo, "step.noop", fmt.Sprintf("%s already %s: no action sent", sys.Name, want))
		return
	}
	// Proxmox starts its own "start at boot" guests, in its own order and with
	// its own delays. Give it time before sending anything for a guest.
	if s.Action == ActStart && sys.Kind == model.KindGuest && !j.DryRun && !s.Override && !s.Waited && cfg.GuestBootGrace > 0 {
		now := e.Now().UTC()
		wait := cfg.GuestBootGrace
		s.State, s.Op = StepIssued, adapters.OpRef{Noop: true, NoRetry: true, Detail: guestWaitDetail}
		s.IssuedAt, s.Deadline = now, now.Add(wait)
		s.LastError = guestWaitDetail
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	methods := e.methods(sys, s.Action)
	if s.MethodIdx < 0 {
		s.State = StepBlocked
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	if s.MethodIdx >= len(methods) {
		if s.Action == ActStart && len(methods) == 0 && s.MethodIdx == 0 && sys.Kind == model.KindGuest {
			// Guests without explicit start method use the hypervisor.
			methods = []model.Method{{Type: model.MProxmoxGuest, Roles: []string{model.RoleStart}}}
		} else {
			s.State = StepBlocked
			s.LastError = fmt.Sprintf("no usable %s method left (state %s)", s.Action, obs.State)
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", fmt.Sprintf("%s: %s", sys.Name, s.LastError))
			return
		}
	}
	if j.DryRun {
		m := methods[s.MethodIdx]
		s.State, s.Method, s.Evidence = StepSimulated, string(m.Type), bestEvidence(obs)
		s.LastError = fmt.Sprintf("dry run: would %s via %s (currently %s)", s.Action, m.Type, obs.State)
		if s.Action == ActShutdown && sys.Kind == model.KindProxmoxNode {
			s.LastError += "; host shutdown only after every guest is verified stopped"
		}
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevInfo, "step.simulated", sys.Name+": "+s.LastError)
		return
	}
	for s.MethodIdx < len(methods) {
		m := methods[s.MethodIdx]
		a, err := e.Reg.Get(m.Type)
		if err != nil {
			s.MethodIdx++
			continue
		}
		t := TargetFor(inv, sys, m, e.Obs.Secret)
		if m.Type == model.MRelay {
			if err := e.authorizeRelay(ctx, inv, j, s, obs); errors.Is(err, errRelayWait) {
				s.State, s.LastError, s.Deadline = StepPending, err.Error(), e.Now().Add(15*time.Second).UTC()
				_ = SaveStep(ctx, e.St, *s)
				return
			} else if err != nil {
				s.State, s.LastError = StepBlocked, err.Error()
				_ = SaveStep(ctx, e.St, *s)
				e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", sys.Name+": "+s.LastError)
				return
			}
			t.RelayStartAuthorized = true
		}
		delete(t.Method.Params, "planned_full_cluster")
		delete(t.Method.Params, "ignore_vmids")
		if s.Action == ActShutdown && sys.Kind == model.KindProxmoxNode && strings.Contains(j.Plan.stepNote(s.Idx), "full-cluster") {
			t.Method.Params["planned_full_cluster"] = "true"
		}
		// A warning can precede dispatch by hours, or be planned with a cold cache.
		if s.Action == ActShutdown && s.Attempts == 0 {
			s.Before = obs.State
		}
		// Durable intent before the side effect.
		s.State, s.Method = StepIssuing, string(m.Type)
		s.Attempts++
		if !e.claim(ctx, j, s) {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		var op adapters.OpRef
		if s.Action == ActStart {
			op, err = a.Start(cctx, t)
		} else {
			op, err = a.Shutdown(cctx, t)
		}
		cancel()
		var manual *adapters.ManualError
		switch {
		case err == nil:
			s.State, s.Op, s.IssuedAt, s.LastError = StepIssued, op, e.Now().UTC(), ""
			timeout := time.Duration(s.TimeoutSec) * time.Second
			if s.Action == ActShutdown {
				timeout += 30 * time.Second
			}
			s.Deadline = s.IssuedAt.Add(timeout)
			_ = SaveStep(ctx, e.St, *s)
			msg := fmt.Sprintf("%s requested for %s via %s: %s", s.Action, sys.Name, m.Type, op.Detail)
			e.emitStep(ctx, j, s, model.SevInfo, "step.issued", msg)
			return
		case errors.As(err, &manual):
			s.State, s.LastError, s.IssuedAt = StepManual, manual.Instructions, e.Now().UTC()
			s.Deadline = e.Now().Add(time.Duration(s.TimeoutSec)*time.Second + 30*time.Minute).UTC()
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevWarning, "step.manual", fmt.Sprintf("%s needs a manual %s: %s", sys.Name, s.Action, manual.Instructions))
			return
		case errors.Is(err, adapters.ErrUnsupported) || errors.Is(err, adapters.ErrNotConfigured):
			s.Attempts--
			s.LastError = string(m.Type) + ": " + err.Error()
			s.MethodIdx++
			s.State = StepPending
			_ = SaveStep(ctx, e.St, *s)
			continue
		case proxmox.IsBlocked(err):
			// Only the first, definitively refused preflight proves no node request was sent.
			if m.Type == model.MProxmoxNode && s.Action == ActShutdown && s.Attempts == 1 {
				s.Op = adapters.OpRef{Noop: true, Detail: "node preflight refused shutdown"}
			}
			s.State, s.LastError = StepBlocked, err.Error()
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", fmt.Sprintf("%s: %s", sys.Name, err.Error()))
			return
		default:
			s.LastError = err.Error()
			if !op.NoRetry && s.Attempts < s.MaxAttempts && !errors.Is(err, adapters.ErrAmbiguous) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
				s.State = StepPending
				s.Deadline = e.Now().Add(backoff(s.Attempts)).UTC()
				_ = SaveStep(ctx, e.St, *s)
				e.emitStep(ctx, j, s, model.SevWarning, "step.retry", fmt.Sprintf("%s %s failed (attempt %d/%d), retrying: %s", s.Action, sys.Name, s.Attempts, s.MaxAttempts, err))
				return
			}
			s.State = StepBlocked
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", fmt.Sprintf("%s %s failed: %s", s.Action, sys.Name, err))
			return
		}
	}
	s.State = StepBlocked
	if s.LastError == "" {
		s.LastError = "no usable method"
	}
	_ = SaveStep(ctx, e.St, *s)
	e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", fmt.Sprintf("%s: no usable %s method (%s)", sys.Name, s.Action, s.LastError))
}

func backoff(attempt int) time.Duration {
	d := time.Duration(attempt*attempt) * 10 * time.Second
	if d > 2*time.Minute {
		d = 2 * time.Minute
	}
	return d
}

func bestEvidence(o Observation) model.Evidence {
	for _, e := range o.Evidence {
		if e.Trusted && e.State == o.State {
			return e
		}
	}
	if len(o.Evidence) > 0 {
		return o.Evidence[0]
	}
	return model.Evidence{SystemID: o.SystemID, State: o.State, At: o.At, Detail: o.Summary}
}

func (p Plan) stepNote(idx int) string {
	for _, s := range p.Steps {
		if s.Idx == idx {
			return s.Note
		}
	}
	return ""
}
