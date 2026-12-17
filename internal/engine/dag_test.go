// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"strings"
	"testing"
	"testing/quick"

	"github.com/palermostest25/RackPilot/internal/model"
)

func invOf(systems ...model.System) *Inventory {
	inv := &Inventory{Systems: map[string]model.System{}, Outlets: map[string]model.Outlet{}, Domains: map[string]model.Domain{}, Groups: map[string]model.Group{}, Sites: map[string]model.Site{}, Integrations: map[string]model.Integration{}}
	for _, s := range systems {
		s.Defaults()
		inv.Systems[s.ID] = s
	}
	return inv
}

func TestCycleDetection(t *testing.T) {
	inv := invOf(model.System{ID: "a", Name: "a", DependsOn: []string{"b"}}, model.System{ID: "b", Name: "b", DependsOn: []string{"c"}}, model.System{ID: "c", Name: "c", DependsOn: []string{"a"}}, model.System{ID: "d", Name: "d"})
	if c := BuildGraph(inv).Cycles(); len(c) != 1 || len(c[0]) != 3 {
		t.Fatalf("%v", c)
	}
	if _, err := BuildShutdownPlan(inv, []string{"a"}, PlanOptions{}); err == nil {
		t.Fatal("plan with cycle accepted")
	}
	w := Validate(inv)
	if w[0].Code != "cycle" {
		t.Fatal(w)
	}
}

func TestExcludedGuestBlocksHost(t *testing.T) {
	sd := []model.Method{{Type: model.MProxmoxGuest, Roles: []string{"shutdown"}}}
	inv := invOf(
		model.System{ID: "n", Name: "node", Kind: model.KindProxmoxNode, Methods: []model.Method{{Type: model.MProxmoxNode, Roles: []string{"shutdown"}}}},
		model.System{ID: "g1", Name: "keep", Kind: model.KindGuest, ParentID: "n", AlwaysOn: true, Methods: sd},
		model.System{ID: "g2", Name: "stop", Kind: model.KindGuest, ParentID: "n", Methods: sd},
	)
	p, err := BuildShutdownPlan(inv, []string{"n"}, PlanOptions{Kind: "scheduled"})
	if err != nil {
		t.Fatal(err)
	}
	var node PlanStep
	for _, s := range p.Steps {
		if s.SystemID == "n" {
			node = s
		}
	}
	if !strings.Contains(node.Blocked, "keep") {
		t.Fatalf("host not pre-blocked: %+v", node)
	}
	// If the excluded guest is observed off, the host may proceed.
	p, _ = BuildShutdownPlan(inv, []string{"n"}, PlanOptions{Kind: "scheduled", Observed: map[string]model.PowerState{"g1": model.StateOff}})
	for _, s := range p.Steps {
		if s.SystemID == "n" && s.Blocked != "" {
			t.Fatal(s.Blocked)
		}
	}
}

func TestControlPlaneNeverPlanned(t *testing.T) {
	inv := invOf(model.System{ID: "ctl", Name: "pikvm", ControlPlane: true, Methods: []model.Method{{Type: model.MAgent, Roles: []string{"shutdown"}}}})
	p, _ := BuildShutdownPlan(inv, []string{"ctl"}, PlanOptions{})
	if len(p.Steps) != 0 || len(p.Excluded) != 1 {
		t.Fatal(p)
	}
}

// Property: every plan step appears after all steps it depends on, for
// random acyclic dependency graphs.
func TestPlanOrderProperty(t *testing.T) {
	f := func(edges []uint8) bool {
		const n = 8
		var systems []model.System
		for i := 0; i < n; i++ {
			s := model.System{ID: string(rune('a' + i)), Name: string(rune('a' + i)), Methods: []model.Method{{Type: model.MAgent, Roles: []string{"shutdown", "start"}}}}
			systems = append(systems, s)
		}
		for _, e := range edges {
			a, b := int(e%n), int((e/n)%n)
			if a < b { // only forward edges: acyclic
				systems[a].DependsOn = append(systems[a].DependsOn, systems[b].ID)
			}
		}
		inv := invOf(systems...)
		var all []string
		for _, s := range systems {
			all = append(all, s.ID)
		}
		p, err := BuildShutdownPlan(inv, all, PlanOptions{})
		if err != nil {
			return false
		}
		pos := map[string]int{}
		for _, s := range p.Steps {
			pos[s.SystemID] = s.Stage
		}
		for _, s := range systems {
			for _, d := range s.DependsOn {
				if pos[s.ID] >= pos[d] { // dependent must stop strictly earlier
					return false
				}
			}
		}
		up, err := BuildStartupPlan(inv, all, nil, PlanOptions{})
		if err != nil {
			return false
		}
		upos := map[string]int{}
		for _, s := range up.Steps {
			upos[s.SystemID] = s.Stage
		}
		for _, s := range systems {
			for _, d := range s.DependsOn {
				if upos[s.ID] <= upos[d] { // dependency must start strictly earlier
					return false
				}
			}
		}
		return true
	}
	if err := quick.Check(f, &quick.Config{MaxCount: 300}); err != nil {
		t.Fatal(err)
	}
}

func TestValidateWarnsSelfCutAndDualFeed(t *testing.T) {
	inv := invOf(
		model.System{ID: "ctl", Name: "pikvm", ControlPlane: true, OutletIDs: []string{"o1"}},
		model.System{ID: "srv", Name: "srv", OutletIDs: []string{"o1", "o2"}},
	)
	inv.Outlets["o1"] = model.Outlet{ID: "o1", Name: "bank1", CutEnabled: true}
	inv.Outlets["o2"] = model.Outlet{ID: "o2", Name: "bank2"}
	codes := map[string]bool{}
	for _, w := range Validate(inv) {
		codes[w.Code] = true
	}
	for _, c := range []string{"self_cut", "multi_feed", "outlet_uncommissioned"} {
		if !codes[c] {
			t.Fatalf("missing %s: %v", c, codes)
		}
	}
}

func TestValidateWarnsNUTSourceOnShutdownHost(t *testing.T) {
	sd := []model.Method{{Type: model.MProxmoxNode, Roles: []string{"shutdown"}}}
	inv := invOf(model.System{ID: "n", Name: "node", Kind: model.KindProxmoxNode, Host: "pve.example.invalid", Methods: sd})
	inv.NUTSources = map[string]model.NUTSource{"s": {ID: "s", Name: "rack", Host: "PVE.example.invalid."}}
	inv.Domains["d"] = model.Domain{ID: "d", Name: "rack", UPS: []model.UPSRef{{SourceID: "s", UPS: "ups"}}}
	codes := func() map[string]bool {
		c := map[string]bool{}
		for _, w := range Validate(inv) {
			c[w.Code] = true
		}
		return c
	}
	if c := codes(); !c["nut_source_on_shutdown_host"] || !c["nut_source_not_always_on"] {
		t.Fatalf("missing NUT source warnings: %v", c)
	}
	// Marking the host always-on and confirming the supply clears both.
	s := inv.Systems["n"]
	s.AlwaysOn = true
	inv.Systems["n"] = s
	inv.NUTSources["s"] = model.NUTSource{ID: "s", Name: "rack", Host: "pve.example.invalid", AlwaysOn: true}
	if c := codes(); c["nut_source_on_shutdown_host"] || c["nut_source_not_always_on"] {
		t.Fatalf("warnings not cleared: %v", c)
	}
}
