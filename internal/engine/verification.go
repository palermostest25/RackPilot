// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/adapters/probe"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
)

// HasTrustedObserver reports whether any observe method can give trusted
// evidence (hypervisor, BMC). Agent/probe-only systems cannot.
func HasTrustedObserver(s model.System) bool {
	for _, m := range s.Methods {
		if !m.HasRole(model.RoleObserve) {
			continue
		}
		switch m.Type {
		case model.MProxmoxGuest, model.MRedfish, model.MIPMI, model.MDemo:
			return true
		case model.MPiKVM:
			if m.Commissioned {
				return true
			}
		}
	}
	return false
}

func (e *Executor) verify(ctx context.Context, j *Job, inv *Inventory, s *Step, cfg Config) {
	if s.Action == ActOutletOff || s.Action == ActOutletOn {
		return
	}
	sys, ok := inv.Systems[s.SystemID]
	if !ok {
		s.State, s.LastError = StepBlocked, "system removed while verifying"
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	now := e.Now()
	obs := e.Obs.Observe(ctx, inv, sys)
	want := e.wantState(s.Action)
	s.Evidence = bestEvidence(obs)
	if s.Action == ActShutdown {
		if freshOff(obs, cfg) {
			s.State, s.LastError = StepDone, ""
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevInfo, "step.done", fmt.Sprintf("%s confirmed off (%s)", sys.Name, obs.Summary))
			return
		}
		// Systems without any trusted observer: the OS acknowledged and went
		// silent. This alone never authorises a power cut.
		if sys.Kind != model.KindGuest && s.State == StepIssued && !HasTrustedObserver(sys) && obs.State == model.StateUnreachable && now.Sub(s.IssuedAt) >= cfg.SilentAfterAck {
			s.State, s.UpdatedAt = StepDoneUnverified, time.Now().UTC()
			s.LastError = "shutdown acknowledged and system went silent; no independent evidence of power-off. Only an explicit outlet grace rule permits switching"
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevNotice, "step.done", sys.Name+": "+s.LastError)
			return
		}
		if s.Op.Ref != "" && s.State == StepIssued {
			if a, err := e.Reg.Get(model.MethodType(s.Method)); err == nil {
				if m := findMethod(sys, s.Method); m != nil {
					if st, err := a.Poll(ctx, TargetFor(inv, sys, *m, e.Obs.Secret), s.Op); err == nil && st.Done && st.Failed {
						s.LastError = st.Detail
						e.handleShutdownTimeout(ctx, j, sys, s, obs, "hypervisor task failed: "+st.Detail)
						return
					}
				}
			}
		}
	} else {
		if obs.State == model.StateOn || obs.State == model.StateReady {
			if err := e.ready(ctx, sys); err == nil {
				s.State, s.LastError = StepDone, ""
				_ = SaveStep(ctx, e.St, *s)
				e.emitStep(ctx, j, s, model.SevInfo, "step.done", fmt.Sprintf("%s is up and ready", sys.Name))
				return
			} else {
				s.LastError = "powered on, waiting for readiness: " + err.Error()
			}
		}
	}
	if s.State == StepManual {
		if now.After(s.Deadline) {
			s.State = StepBlocked
			s.LastError = "manual step not confirmed in time: " + s.LastError
			_ = SaveStep(ctx, e.St, *s)
			e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", sys.Name+": "+s.LastError)
		}
		return
	}
	// A fallback becomes eligible early only with positive off evidence.
	// Booting, unreachable or powered-on hosts get the entire readiness window.
	methods := e.methods(sys, ActStart)
	canFallback := s.Action == ActStart && freshOff(obs, cfg) && !s.Op.NoRetry && s.MethodIdx+1 < len(methods)
	earlyFallback := canFallback && cfg.StartFallbackAfter > 0 && now.Sub(s.IssuedAt) >= cfg.StartFallbackAfter
	if now.Before(s.Deadline) && !earlyFallback {
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	if s.Action == ActShutdown {
		e.handleShutdownTimeout(ctx, j, sys, s, obs, fmt.Sprintf("still %s after %ds", obs.State, s.TimeoutSec))
		return
	}
	if s.Op.Noop && s.Op.Detail == guestWaitDetail && !s.Waited {
		s.Waited, s.State, s.Op, s.Deadline = true, StepPending, adapters.OpRef{}, time.Time{}
		s.LastError = "Proxmox did not start it by itself in time; sending a start request"
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevNotice, "step.start_guest", sys.Name+": "+s.LastError)
		return
	}
	// Startup deadline: fall back to the next start method only when the
	// system is confirmed still off (never power-cycle).
	if canFallback {
		s.MethodIdx++
		s.State, s.LastError = StepPending, fmt.Sprintf("%s did not power it on; falling back to %s", s.Method, methods[s.MethodIdx].Type)
		s.Deadline = time.Time{}
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevWarning, "step.fallback", sys.Name+": "+s.LastError)
		return
	}
	s.State = StepFailed
	if s.LastError == "" || !strings.HasPrefix(s.LastError, "powered on") {
		s.LastError = fmt.Sprintf("did not reach %s within %ds (observed %s). No power cycling is attempted.", want, s.TimeoutSec, obs.State)
	}
	_ = SaveStep(ctx, e.St, *s)
	e.emitStep(ctx, j, s, model.SevWarning, "step.failed", sys.Name+": "+s.LastError)
}

func (e *Executor) handleShutdownTimeout(ctx context.Context, j *Job, sys model.System, s *Step, obs Observation, why string) {
	if !j.Meta.Stopping && s.Attempts < s.MaxAttempts && !s.Op.NoRetry {
		s.State = StepPending
		s.LastError = why + "; retrying graceful request"
		s.Deadline = e.Now().Add(backoff(s.Attempts)).UTC()
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevWarning, "step.retry", sys.Name+": "+s.LastError)
		return
	}
	s.State = StepBlocked
	s.LastError = why + ". RackPilot does not force-stop. Dependent hosts and outlets stay powered."
	_ = SaveStep(ctx, e.St, *s)
	msg := fmt.Sprintf("%s cannot shut down gracefully: %s", sys.Name, why)
	if sys.Kind == model.KindGuest && sys.ParentID != "" {
		if p, ok := loadInvOrEmpty(ctx, e).Systems[sys.ParentID]; ok {
			msg = fmt.Sprintf("Node %s cannot shut down: %s (VMID %d) %s. Host and outlet remain powered. Open diagnostics / retry graceful / skip.", p.Name, sys.Name, sys.VMID, why)
		}
	}
	e.Bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "step.blocked", JobID: j.ID, Target: s.SystemID, Message: msg,
		Detail: map[string]any{"step": s.Idx, "evidence": obs.Summary, "remediation": "/proxmox/diagnostics/" + s.SystemID}})
}

func loadInvOrEmpty(ctx context.Context, e *Executor) *Inventory {
	i, err := LoadInventory(ctx, e.St)
	if err != nil {
		return &Inventory{Systems: map[string]model.System{}}
	}
	return i
}

func findMethod(s model.System, typ string) *model.Method {
	for i := range s.Methods {
		if string(s.Methods[i].Type) == typ {
			return &s.Methods[i]
		}
	}
	return nil
}

func (e *Executor) ready(ctx context.Context, s model.System) error {
	for _, p := range s.Readiness {
		if e.Reg.Demo {
			return errors.New("network readiness checks disabled in demo")
		}
		if err := probe.Check(ctx, p); err != nil {
			return fmt.Errorf("%s %s: %v", p.Type, p.Target, err)
		}
	}
	return nil
}

func (e *Executor) reconcileUnknown(ctx context.Context, j *Job, inv *Inventory, s *Step, cfg Config) {
	if s.Action == ActOutletOff || s.Action == ActOutletOn {
		if o, ok := inv.Outlets[s.SystemID]; ok && e.Outlets != nil {
			st, err := e.Outlets.State(ctx, o)
			want := "off"
			if s.Action == ActOutletOn {
				want = "on"
			}
			if err == nil && st == want {
				s.State, s.LastError = StepDone, "reconciled after restart: outlet is "+st
				_ = SaveStep(ctx, e.St, *s)
				return
			}
		}
		s.State = StepBlocked
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	sys, ok := inv.Systems[s.SystemID]
	if !ok {
		s.State, s.LastError = StepBlocked, "system removed while reconciling"
		_ = SaveStep(ctx, e.St, *s)
		return
	}
	obs := e.Obs.Observe(ctx, inv, sys)
	want := e.wantState(s.Action)
	if e.goalMet(ctx, sys, obs, want, cfg) {
		s.State, s.Evidence, s.LastError = StepDone, bestEvidence(obs), "reconciled after restart: observed "+string(obs.State)
		_ = SaveStep(ctx, e.St, *s)
		e.emitStep(ctx, j, s, model.SevInfo, "step.done", sys.Name+": "+s.LastError)
		return
	}
	s.State = StepBlocked
	s.LastError = fmt.Sprintf("outcome unknown after controller restart (observed %s). Use Retry to send the graceful request again, or Recheck.", obs.State)
	_ = SaveStep(ctx, e.St, *s)
	e.emitStep(ctx, j, s, model.SevWarning, "step.blocked", sys.Name+": "+s.LastError)
}
