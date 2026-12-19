// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/palermostest25/RackPilot/internal/model"
)

// Graph holds "must stop before" edges: Before[a] contains b when a must
// be stopped before b may stop (a runs on / depends on b). Startup uses the
// reverse order.
type Graph struct {
	Nodes  []string
	Before map[string][]string // a -> things that must stop after a
	After  map[string][]string // b -> things that must stop before b
}

// BuildGraph derives edges from parent relations and DependsOn.
func BuildGraph(inv *Inventory) *Graph {
	return buildGraph(inv, false)
}

func buildGraph(inv *Inventory, independentHosts bool) *Graph {
	g := &Graph{Before: map[string][]string{}, After: map[string][]string{}}
	g.Nodes = inv.SortedIDs()
	add := func(a, b string) { // a stops before b
		if _, ok := inv.Systems[a]; !ok {
			return
		}
		if _, ok := inv.Systems[b]; !ok {
			return
		}
		for _, x := range g.Before[a] {
			if x == b {
				return
			}
		}
		g.Before[a] = append(g.Before[a], b)
		g.After[b] = append(g.After[b], a)
	}
	for _, id := range g.Nodes {
		s := inv.Systems[id]
		if s.ParentID != "" {
			add(id, s.ParentID)
		}
		if independentHosts && s.Kind != model.KindGuest {
			continue
		}
		for _, d := range s.DependsOn {
			add(id, d)
		}
	}
	for k := range g.Before {
		sort.Strings(g.Before[k])
	}
	for k := range g.After {
		sort.Strings(g.After[k])
	}
	return g
}

// Cycles returns the systems that participate in dependency cycles.
func (g *Graph) Cycles() [][]string {
	// Tarjan's SCC.
	index := 0
	idx := map[string]int{}
	low := map[string]int{}
	on := map[string]bool{}
	var stack []string
	var out [][]string
	var strong func(v string)
	strong = func(v string) {
		idx[v], low[v] = index, index
		index++
		stack = append(stack, v)
		on[v] = true
		for _, w := range g.Before[v] {
			if _, seen := idx[w]; !seen {
				strong(w)
				if low[w] < low[v] {
					low[v] = low[w]
				}
			} else if on[w] && idx[w] < low[v] {
				low[v] = idx[w]
			}
		}
		if low[v] == idx[v] {
			var comp []string
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				on[w] = false
				comp = append(comp, w)
				if w == v {
					break
				}
			}
			if len(comp) > 1 || slices.Contains(g.Before[v], v) {
				sort.Strings(comp)
				out = append(out, comp)
			}
		}
	}
	for _, n := range g.Nodes {
		if _, seen := idx[n]; !seen {
			strong(n)
		}
	}
	return out
}

// ShutdownStages groups ids into stages: every system appears after all
// systems that must stop before it. Returns an error on cycles.
func (g *Graph) ShutdownStages(ids []string) ([][]string, error) {
	ids = slices.Clone(ids)
	sort.Strings(ids)
	ids = slices.Compact(ids)
	in := map[string]bool{}
	for _, id := range ids {
		in[id] = true
	}
	deg := map[string]int{}
	for _, id := range ids {
		for _, a := range g.After[id] {
			if in[a] {
				deg[id]++
			}
		}
	}
	var stages [][]string
	done := 0
	remaining := map[string]bool{}
	for _, id := range ids {
		remaining[id] = true
	}
	for done < len(ids) {
		var stage []string
		for _, id := range ids {
			if remaining[id] && deg[id] == 0 {
				stage = append(stage, id)
			}
		}
		if len(stage) == 0 {
			var left []string
			for id := range remaining {
				left = append(left, id)
			}
			sort.Strings(left)
			return nil, fmt.Errorf("dependency cycle among: %s", strings.Join(left, ", "))
		}
		sort.Strings(stage)
		for _, id := range stage {
			delete(remaining, id)
			done++
			for _, b := range g.Before[id] {
				if in[b] {
					deg[b]--
				}
			}
		}
		stages = append(stages, stage)
	}
	return stages, nil
}

// Warning is a validation finding.
type Warning struct {
	Severity string   `json:"severity"` // info | warning | error
	Code     string   `json:"code"`
	Message  string   `json:"message"`
	Systems  []string `json:"systems,omitempty"`
}

// Validate inspects the topology for dangerous or inconsistent designs.
func Validate(inv *Inventory) []Warning {
	var w []Warning
	g := BuildGraph(inv)
	for _, c := range g.Cycles() {
		w = append(w, Warning{Severity: "error", Code: "cycle", Message: "dependency cycle: " + names(inv, c), Systems: c})
	}
	for _, id := range g.Nodes {
		s := inv.Systems[id]
		for _, d := range s.DependsOn {
			if _, ok := inv.Systems[d]; !ok {
				w = append(w, Warning{Severity: "warning", Code: "missing_dependency", Message: fmt.Sprintf("%s depends on a system that no longer exists", s.Name), Systems: []string{id}})
				continue
			}
			if o := inv.Systems[d]; o.SiteID != s.SiteID && o.SiteID != "" && s.SiteID != "" {
				w = append(w, Warning{Severity: "warning", Code: "cross_site", Message: fmt.Sprintf("%s depends on %s at another site: a site outage can block it", s.Name, o.Name), Systems: []string{id, d}})
			}
		}
		if s.ParentID != "" {
			if _, ok := inv.Systems[s.ParentID]; !ok {
				w = append(w, Warning{Severity: "error", Code: "missing_parent", Message: s.Name + " refers to a missing Proxmox node", Systems: []string{id}})
			}
		}
		if len(s.OutletIDs) > 1 {
			w = append(w, Warning{Severity: "info", Code: "multi_feed", Message: fmt.Sprintf("%s is fed by %d outlets (dual PSU?): cutting one feed may not turn it off; all feeds must be cut and verified", s.Name, len(s.OutletIDs)), Systems: []string{id}})
		}
		if len(s.MethodsFor("shutdown")) == 0 && !s.AlwaysOn && !s.ControlPlane && s.Kind != "network" {
			w = append(w, Warning{Severity: "info", Code: "no_shutdown_method", Message: s.Name + " has no shutdown method: it will be skipped by plans", Systems: []string{id}})
		}
	}
	// Control plane / self-cut checks.
	hasController := false
	for _, s := range inv.Systems {
		if s.ControlPlane {
			hasController = true
		}
	}
	if !hasController && len(inv.Systems) > 0 {
		w = append(w, Warning{Severity: "warning", Code: "no_control_plane", Message: "no system is marked as control plane (controller, its switch/router, NUT source): RackPilot cannot warn you if a schedule would cut its own power or network"})
	}
	for oid, o := range inv.Outlets {
		loads := inv.LoadsOn(oid)
		if len(loads) == 0 {
			w = append(w, Warning{Severity: "info", Code: "outlet_unassigned", Message: "outlet " + o.Name + " has no loads mapped"})
		}
		var cp []string
		for _, l := range loads {
			if s := inv.Systems[l]; s.ControlPlane || s.AlwaysOn {
				cp = append(cp, l)
			}
		}
		if len(cp) > 0 && o.CutEnabled {
			w = append(w, Warning{Severity: "error", Code: "self_cut", Message: fmt.Sprintf("outlet %s can be cut but feeds always-on/control-plane systems (%s): cutting it would disconnect RackPilot's own control path. Outlet cut will be refused.", o.Name, names(inv, cp)), Systems: cp})
		}
		if len(loads) > 1 && o.CutEnabled {
			w = append(w, Warning{Severity: "info", Code: "shared_outlet", Message: fmt.Sprintf("outlet %s feeds %s: every load needs trusted off evidence before it is cut", o.Name, names(inv, loads)), Systems: loads})
		}
		if o.CutEnabled && !o.Commissioned {
			w = append(w, Warning{Severity: "warning", Code: "outlet_uncommissioned", Message: "outlet " + o.Name + " has cut enabled but is not commissioned: it will not be switched"})
		}
	}
	w = append(w, nutSourceWarnings(inv)...)
	for _, d := range inv.Domains {
		if len(d.UPS) == 0 && d.OutageArmed {
			w = append(w, Warning{Severity: "warning", Code: "domain_no_ups", Message: "power domain " + d.Name + " is armed but has no UPS telemetry"})
		}
	}
	sort.SliceStable(w, func(i, j int) bool { return rank(w[i].Severity) > rank(w[j].Severity) })
	return w
}

// nutSourceWarnings flags telemetry sources that a plan could switch off. A
// NUT server on a host that RackPilot shuts down loses UPS telemetry and the
// last-line NUT shutdown for every other host the moment it goes down.
func nutSourceWarnings(inv *Inventory) []Warning {
	var w []Warning
	used := map[string]bool{}
	for _, d := range inv.Domains {
		for _, u := range d.UPS {
			used[u.SourceID] = true
		}
	}
	for _, sid := range sortedKeys(inv.NUTSources) {
		n := inv.NUTSources[sid]
		host := strings.ToLower(strings.TrimSuffix(n.Host, "."))
		if host == "" || n.Managed {
			continue
		}
		for _, id := range inv.SortedIDs() {
			s := inv.Systems[id]
			if s.AlwaysOn || s.ControlPlane || !strings.EqualFold(strings.TrimSuffix(s.Host, "."), host) {
				continue
			}
			if len(s.MethodsFor("shutdown")) == 0 {
				continue
			}
			w = append(w, Warning{Severity: "warning", Code: "nut_source_on_shutdown_host", Message: fmt.Sprintf("UPS telemetry source %s runs on %s, which plans can shut down: mark it always-on or control plane, or move the NUT server to an always-on host", n.Name, s.Name), Systems: []string{id}})
		}
		if used[sid] && !n.AlwaysOn {
			w = append(w, Warning{Severity: "info", Code: "nut_source_not_always_on", Message: "UPS telemetry source " + n.Name + " is not confirmed as being on an always-on supply"})
		}
	}
	return w
}

func sortedKeys[V any](m map[string]V) []string {
	k := make([]string, 0, len(m))
	for id := range m {
		k = append(k, id)
	}
	sort.Strings(k)
	return k
}

func rank(s string) int {
	switch s {
	case "error":
		return 2
	case "warning":
		return 1
	}
	return 0
}

func names(inv *Inventory, ids []string) string {
	var n []string
	for _, id := range ids {
		if s, ok := inv.Systems[id]; ok {
			n = append(n, s.Name)
		} else {
			n = append(n, id)
		}
	}
	return strings.Join(n, ", ")
}
