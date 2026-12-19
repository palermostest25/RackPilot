// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
)

// SecretFunc resolves an integration secret.
type SecretFunc func(ctx context.Context, id string) (string, error)

// TargetFor builds an adapter target for a system method.
func TargetFor(inv *Inventory, s model.System, m model.Method, secret SecretFunc) adapters.Target {
	t := adapters.Target{System: s, Method: m}
	params := map[string]string{}
	for k, v := range m.Params {
		params[k] = v
	}
	if m.Type == model.MWoL {
		if site, ok := inv.Sites[s.SiteID]; ok {
			if params["broadcast"] == "" {
				params["broadcast"] = site.WoLBroadcast
			}
			if params["relay_agent"] == "" && site.WoLRelay != "" {
				params["relay_agent"] = site.WoLRelay
			}
		}
	}
	if m.Type == model.MAgent && params["agent_id"] == "" {
		params["agent_id"] = m.IntegrationID
	}
	t.Method.Params = params
	if in, ok := inv.Integrations[m.IntegrationID]; ok {
		inCopy := in
		t.Integration = &inCopy
		if secret != nil {
			sid := in.SecretID()
			t.Secret = func(ctx context.Context) (string, error) { return secret(ctx, sid) }
		}
	}
	if s.ParentID != "" {
		if p, ok := inv.Systems[s.ParentID]; ok {
			pc := p
			t.Parent = &pc
			// Guests inherit the node's Proxmox integration when not set.
			if t.Integration == nil && m.Type == model.MProxmoxGuest {
				for _, pm := range p.Methods {
					if pm.Type == model.MProxmoxNode {
						if in, ok := inv.Integrations[pm.IntegrationID]; ok {
							inCopy := in
							t.Integration = &inCopy
							if secret != nil {
								sid := in.SecretID()
								t.Secret = func(ctx context.Context) (string, error) { return secret(ctx, sid) }
							}
						}
					}
				}
			}
		}
	}
	return t
}

// Observation is the combined view of a system.
type Observation struct {
	SystemID string           `json:"system_id"`
	State    model.PowerState `json:"state"`
	Trusted  bool             `json:"trusted"`
	At       time.Time        `json:"at"`
	Summary  string           `json:"summary"`
	Evidence []model.Evidence `json:"evidence"`
}

// Combine merges evidence. Trusted evidence wins; conflicting trusted
// evidence yields unknown. Without trusted evidence, any "on" means on,
// all-unreachable means unreachable, never off.
func Combine(id string, ev []model.Evidence, now time.Time) Observation {
	o := Observation{SystemID: id, State: model.StateUnknown, At: now, Evidence: ev}
	var trusted []model.Evidence
	anyOn, uncertain, allUnreach, n := false, false, true, 0
	for _, e := range ev {
		if e.SystemID != "" && e.SystemID != id {
			continue
		}
		// Unsupported methods are filtered by Observe. A real observer error
		// (including an authentication failure) is never proof of silence.
		if e.State == model.StateUnknown || e.State == "" {
			uncertain = true
		}
		n++
		if e.Trusted && e.State != model.StateUnknown && e.State != model.StateUnreachable {
			trusted = append(trusted, e)
		}
		if e.State == model.StateOn || e.State == model.StateReady || e.State == model.StateBooting || e.State == model.StateStopping {
			anyOn = true
		}
		if e.State != model.StateUnreachable {
			allUnreach = false
		}
	}
	if len(trusted) > 0 {
		sort.SliceStable(trusted, func(i, j int) bool { return trusted[i].At.After(trusted[j].At) })
		st := trusted[0].State
		for _, t := range trusted[1:] {
			if (t.State == model.StateOff) != (st == model.StateOff) {
				o.State, o.Summary = model.StateUnknown, "conflicting trusted evidence: "+trusted[0].Source+" says "+string(st)+", "+t.Source+" says "+string(t.State)
				return o
			}
		}
		if st == model.StateOff && anyOn {
			o.Summary = "off indication conflicts with a live system response"
			return o
		}
		if st == model.StateOff && uncertain {
			o.Summary = "off indication could not be reconciled with an observer error"
			return o
		}
		o.At = trusted[0].At
		o.State, o.Trusted, o.Summary = st, true, trusted[0].Source+": "+trusted[0].Detail
		return o
	}
	switch {
	case anyOn:
		o.State, o.Summary = model.StateOn, "reachable (untrusted for power-off decisions)"
	case n > 0 && allUnreach:
		o.State, o.Summary = model.StateUnreachable, "no method answered: unreachable is not proof of off"
	}
	return o
}

// Observer queries all observe-capable methods of a system.
type Observer struct {
	Reg    *adapters.Registry
	Secret SecretFunc
	// Timeout per method.
	Timeout time.Duration
	cache   sync.Map // systemID -> Observation
}

// Observe returns a combined observation and caches it.
func (ob *Observer) Observe(ctx context.Context, inv *Inventory, s model.System) Observation {
	var ev []model.Evidence
	to := ob.Timeout
	if to <= 0 {
		to = 15 * time.Second
	}
	for _, m := range s.Methods {
		if !m.HasRole(model.RoleObserve) {
			continue
		}
		a, err := ob.Reg.Get(m.Type)
		if err != nil {
			ev = append(ev, model.Evidence{SystemID: s.ID, State: model.StateUnknown, Detail: "observer unavailable"})
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, to)
		e, err := a.Observe(cctx, TargetFor(inv, s, m, ob.Secret))
		cancel()
		if errors.Is(err, adapters.ErrUnsupported) {
			continue
		}
		if err != nil || (e.SystemID != "" && e.SystemID != s.ID) {
			e.Trusted = false
			if e.State != model.StateUnreachable || (e.SystemID != "" && e.SystemID != s.ID) {
				e.State = model.StateUnknown
			}
		}
		e.SystemID = s.ID
		if e.At.IsZero() {
			e.Trusted = false
			e.At = time.Now().UTC()
		}
		ev = append(ev, e)
	}
	o := Combine(s.ID, ev, time.Now().UTC())
	if len(ev) == 0 {
		o.Summary = "no observe method configured"
	}
	cached := o
	cached.Evidence = append([]model.Evidence(nil), ev...)
	ob.cache.Store(s.ID, cached)
	return o
}

// Cached returns the last observation.
func (ob *Observer) Cached(id string) (Observation, bool) {
	v, ok := ob.cache.Load(id)
	if !ok {
		return Observation{}, false
	}
	o := v.(Observation)
	o.Evidence = append([]model.Evidence(nil), o.Evidence...)
	return o, true
}

// Forget drops a cached observation.
func (ob *Observer) Forget(id string) { ob.cache.Delete(id) }

// States returns cached states for planning.
func (ob *Observer) States(ids []string) map[string]model.PowerState {
	out := map[string]model.PowerState{}
	for _, id := range ids {
		if o, ok := ob.Cached(id); ok && time.Since(o.At) <= time.Minute && !o.At.After(time.Now()) {
			out[id] = o.State
		}
	}
	return out
}
