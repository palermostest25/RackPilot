// SPDX-License-Identifier: Apache-2.0

// Package engine holds pure policy (DAG, plans, outage state machine,
// schedule occurrences) and the durable executor that applies them through
// adapters. Pure functions take an Inventory snapshot and never perform I/O.
package engine

import (
	"context"
	"sort"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// Inventory is an immutable snapshot of configuration.
type Inventory struct {
	Systems      map[string]model.System
	Domains      map[string]model.Domain
	Outlets      map[string]model.Outlet
	Groups       map[string]model.Group
	Sites        map[string]model.Site
	Integrations map[string]model.Integration
	NUTSources   map[string]model.NUTSource
}

// LoadInventory reads configuration from the store.
func LoadInventory(ctx context.Context, st *store.Store) (*Inventory, error) {
	inv := &Inventory{Systems: map[string]model.System{}, Domains: map[string]model.Domain{}, Outlets: map[string]model.Outlet{}, Groups: map[string]model.Group{}, Sites: map[string]model.Site{}, Integrations: map[string]model.Integration{}, NUTSources: map[string]model.NUTSource{}}
	ss, err := store.List[model.System](ctx, st, store.KindSystem)
	if err != nil {
		return nil, err
	}
	for _, s := range ss {
		s.Defaults()
		inv.Systems[s.ID] = s
	}
	ds, err := store.List[model.Domain](ctx, st, store.KindDomain)
	if err != nil {
		return nil, err
	}
	for _, d := range ds {
		inv.Domains[d.ID] = d
	}
	os, err := store.List[model.Outlet](ctx, st, store.KindOutlet)
	if err != nil {
		return nil, err
	}
	for _, o := range os {
		inv.Outlets[o.ID] = o
	}
	gs, err := store.List[model.Group](ctx, st, store.KindGroup)
	if err != nil {
		return nil, err
	}
	for _, g := range gs {
		inv.Groups[g.ID] = g
	}
	sites, err := store.List[model.Site](ctx, st, store.KindSite)
	if err != nil {
		return nil, err
	}
	for _, s := range sites {
		inv.Sites[s.ID] = s
	}
	ins, err := store.List[model.Integration](ctx, st, store.KindIntegration)
	if err != nil {
		return nil, err
	}
	for _, i := range ins {
		inv.Integrations[i.ID] = i
	}
	srcs, err := store.List[model.NUTSource](ctx, st, store.KindUPSSource)
	if err != nil {
		return nil, err
	}
	for _, n := range srcs {
		inv.NUTSources[n.ID] = n
	}
	return inv, nil
}

// SortedIDs returns system IDs sorted by name then id.
func (inv *Inventory) SortedIDs() []string {
	ids := make([]string, 0, len(inv.Systems))
	for id := range inv.Systems {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := inv.Systems[ids[i]], inv.Systems[ids[j]]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ID < b.ID
	})
	return ids
}

// Expand resolves targets to system IDs (sorted, unique).
func (inv *Inventory) Expand(t model.Targets) []string {
	set := map[string]bool{}
	for _, id := range t.Systems {
		if _, ok := inv.Systems[id]; ok {
			set[id] = true
		}
	}
	in := func(l []string, s string) bool {
		for _, x := range l {
			if x == s {
				return true
			}
		}
		return false
	}
	for id, s := range inv.Systems {
		for _, g := range s.GroupIDs {
			if in(t.Groups, g) {
				set[id] = true
			}
		}
		if s.DomainID != "" && in(t.Domains, s.DomainID) {
			set[id] = true
		}
		if s.SiteID != "" && in(t.Sites, s.SiteID) {
			set[id] = true
		}
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Children returns guests whose parent is id.
func (inv *Inventory) Children(id string) []string {
	var out []string
	for cid, s := range inv.Systems {
		if s.ParentID == id {
			out = append(out, cid)
		}
	}
	sort.Strings(out)
	return out
}

// LoadsOn returns systems fed by an outlet.
func (inv *Inventory) LoadsOn(outletID string) []string {
	var out []string
	for id, s := range inv.Systems {
		for _, o := range s.OutletIDs {
			if o == outletID {
				out = append(out, id)
			}
		}
	}
	sort.Strings(out)
	return out
}

// nowFn is overridable in tests.
var nowFn = func() time.Time { return time.Now() }

func nowOrZero() time.Time { return nowFn() }
