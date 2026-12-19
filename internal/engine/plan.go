// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"fmt"
	"sort"
	"strings"

	"github.com/palermostest25/RackPilot/internal/model"
)

// Action of a plan step.
type Action string

const (
	ActShutdown  Action = "shutdown"
	ActStart     Action = "start"
	ActOutletOff Action = "outlet_off"
	ActOutletOn  Action = "outlet_on"
)

// PlanStep is one ordered action.
type PlanStep struct {
	Idx         int    `json:"idx"`
	Stage       int    `json:"stage"`
	SystemID    string `json:"system_id"` // or outlet id for outlet steps
	Name        string `json:"name"`
	Action      Action `json:"action"`
	Depends     []int  `json:"depends"`
	TimeoutSec  int    `json:"timeout_sec"`
	MaxAttempts int    `json:"max_attempts"`
	Blocked     string `json:"blocked,omitempty"` // pre-blocked reason
	Note        string `json:"note,omitempty"`
}

// Exclusion records a selected system left out, with the reason.
type Exclusion struct {
	SystemID string `json:"system_id"`
	Name     string `json:"name"`
	Reason   string `json:"reason"`
}

// Plan is an ordered set of steps.
type Plan struct {
	Kind         string                      `json:"kind"`
	Steps        []PlanStep                  `json:"steps"`
	Excluded     []Exclusion                 `json:"excluded"`
	Warnings     []string                    `json:"warnings"`
	EstimatedSec int                         `json:"estimated_sec"`
	Snapshot     map[string]model.PowerState `json:"snapshot"` // state at plan time
}

// PlanOptions tunes planning.
type PlanOptions struct {
	Kind          string // scheduled | manual | outage
	OutletCut     bool
	IncludePaused bool
	// Observed states at plan time (unknown when absent).
	Observed map[string]model.PowerState
	// ShedBelowPriority, when >0, limits the plan to systems with priority
	// below this value (outage load shedding).
	ShedBelowPriority int
	// FullCluster marks proxmox nodes as part of a planned full-cluster shutdown.
	FullCluster       bool
	IndependentHosts  bool
	ProxmoxOwnsGuests bool
	recoverGuests     map[string]bool
}

func observedOff(o map[string]model.PowerState, id string) bool {
	return o != nil && o[id] == model.StateOff
}

// BuildShutdownPlan creates a graceful shutdown plan for targets.
func BuildShutdownPlan(inv *Inventory, targets []string, opt PlanOptions) (*Plan, error) {
	p := &Plan{Kind: "shutdown", Excluded: []Exclusion{}, Warnings: []string{}, Snapshot: map[string]model.PowerState{}}
	g := BuildGraph(inv)
	if c := g.Cycles(); len(c) > 0 {
		return nil, fmt.Errorf("dependency cycle among %s: fix dependencies before planning", names(inv, c[0]))
	}
	sel := map[string]bool{}
	var queue []string
	for _, id := range targets {
		if _, ok := inv.Systems[id]; ok && !sel[id] {
			sel[id] = true
			queue = append(queue, id)
		}
	}
	// Anything that must stop before a selected system is pulled in (guests
	// of a node, workloads depending on a NAS) so the order is complete.
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, a := range g.After[id] {
			if !sel[a] {
				sel[a] = true
				queue = append(queue, a)
			}
		}
	}
	excluded := map[string]string{}
	ids := make([]string, 0, len(sel))
	for id := range sel {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		s := inv.Systems[id]
		if st, ok := opt.Observed[id]; ok {
			p.Snapshot[id] = st
		} else {
			p.Snapshot[id] = model.StateUnknown
		}
		reason := ""
		switch {
		case s.ControlPlane:
			reason = "control plane (controller, network path or NUT source): never shut down by RackPilot"
		case s.AlwaysOn || inv.Domains[s.DomainID].AlwaysOn:
			reason = "marked always-on"
		case s.Maintenance && !opt.IncludePaused:
			reason = "in maintenance"
		case s.PausedUntil != nil && !opt.IncludePaused && s.Paused(nowOrZero()):
			reason = "paused until " + s.PausedUntil.Format("2006-01-02 15:04")
		case s.ScheduleExcluded && opt.Kind == "scheduled":
			reason = "excluded from schedules"
		case len(s.MethodsFor(model.RoleShutdown)) == 0:
			reason = "no shutdown method configured"
		case opt.ShedBelowPriority > 0 && s.Priority >= opt.ShedBelowPriority:
			reason = "priority above load-shedding threshold"
		}
		if reason != "" {
			excluded[id] = reason
			p.Excluded = append(p.Excluded, Exclusion{SystemID: id, Name: s.Name, Reason: reason})
		}
	}
	var stepIDs []string
	for _, id := range ids {
		if _, ex := excluded[id]; !ex {
			stepIDs = append(stepIDs, id)
		}
	}
	stages, err := g.ShutdownStages(stepIDs)
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	for si, stage := range stages {
		for _, id := range stage {
			s := inv.Systems[id]
			step := PlanStep{Idx: len(p.Steps), Stage: si, SystemID: id, Name: s.Name, Action: ActShutdown, TimeoutSec: s.ShutdownTimeoutSec, MaxAttempts: s.MaxAttempts, Depends: []int{}}
			for _, a := range g.After[id] {
				if j, ok := index[a]; ok {
					step.Depends = append(step.Depends, j)
				}
				if reason, ex := excluded[a]; ex && !observedOff(opt.Observed, a) {
					step.Blocked = fmt.Sprintf("%s must stop first but is excluded (%s) and not confirmed off", inv.Systems[a].Name, reason)
				}
			}
			sort.Ints(step.Depends)
			if s.Kind == model.KindProxmoxNode && opt.FullCluster {
				step.Note = "planned full-cluster shutdown"
			}
			index[id] = step.Idx
			p.Steps = append(p.Steps, step)
		}
	}
	// Propagate pre-blocks to everything ordered after a blocked step.
	changed := true
	for changed {
		changed = false
		for i := range p.Steps {
			if p.Steps[i].Blocked != "" {
				continue
			}
			for _, d := range p.Steps[i].Depends {
				if p.Steps[d].Blocked != "" {
					p.Steps[i].Blocked = "waiting on blocked step: " + p.Steps[d].Name
					changed = true
					break
				}
			}
		}
	}
	// Outlet cut steps.
	if opt.OutletCut {
		oids := make([]string, 0, len(inv.Outlets))
		for id := range inv.Outlets {
			oids = append(oids, id)
		}
		sort.Strings(oids)
		for _, oid := range oids {
			o := inv.Outlets[oid]
			loads := inv.LoadsOn(oid)
			if !o.CutEnabled || len(loads) == 0 {
				continue
			}
			why := ""
			switch {
			case !o.Commissioned:
				why = "not commissioned"
			case o.AlwaysOn || inv.Domains[o.DomainID].AlwaysOn:
				why = "outlet is always-on"
			}
			var deps []int
			for _, l := range loads {
				ls := inv.Systems[l]
				if ls.ControlPlane || ls.AlwaysOn {
					why = "feeds " + ls.Name + " (control plane / always-on)"
					break
				}
				j, ok := index[l]
				if !ok {
					why = "load " + ls.Name + " is not part of this plan"
					break
				}
				deps = append(deps, j)
			}
			if why != "" {
				p.Warnings = append(p.Warnings, fmt.Sprintf("outlet %s will not be cut: %s", o.Name, why))
				continue
			}
			sort.Ints(deps)
			step := PlanStep{Idx: len(p.Steps), Stage: len(stages), SystemID: oid, Name: "Outlet " + o.Name, Action: ActOutletOff, Depends: deps, TimeoutSec: 60, MaxAttempts: 1, Note: "requires fresh trusted off evidence for every load"}
			if o.UnverifiedGraceMin > 0 {
				step.Note = fmt.Sprintf("cuts when every load is confirmed off, or %d min after a load without independent evidence stops answering", o.UnverifiedGraceMin)
				step.TimeoutSec = 60 + 60*o.UnverifiedGraceMin
			}
			for _, d := range deps {
				if p.Steps[d].Blocked != "" {
					step.Blocked = "load step blocked: " + p.Steps[d].Name
				}
			}
			p.Steps = append(p.Steps, step)
		}
	}
	for _, stage := range stages {
		max := 0
		for _, id := range stage {
			if t := inv.Systems[id].ShutdownTimeoutSec; t > max {
				max = t
			}
		}
		p.EstimatedSec += max
	}
	return p, nil
}

// RestoreSet decides which systems a startup should bring back.
func RestoreSet(inv *Inventory, candidates []string, snapshot map[string]model.PowerState, mode string, list []string) []string {
	set := map[string]bool{}
	switch mode {
	case "remain_off":
		return nil
	case "list":
		for _, id := range list {
			set[id] = true
		}
	default:
		for _, id := range candidates {
			s, ok := inv.Systems[id]
			if !ok {
				continue
			}
			switch s.RestorePolicy {
			case "never":
			case "always":
				set[id] = true
			default:
				if st := snapshot[id]; st == model.StateOn || st == model.StateReady || st == model.StateBooting {
					set[id] = true
				}
			}
		}
	}
	// Bring parents/dependencies along so the order is complete.
	g := BuildGraph(inv)
	queue := make([]string, 0, len(set))
	for id := range set {
		queue = append(queue, id)
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, b := range g.Before[id] {
			if !set[b] && inv.Systems[b].RestorePolicy != "never" && snapshot[b] != model.StateOff {
				set[b] = true
				queue = append(queue, b)
			}
		}
	}
	out := make([]string, 0, len(set))
	for id := range set {
		if s, ok := inv.Systems[id]; ok && !s.ControlPlane && s.RestorePolicy != "never" {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// BuildStartupPlan orders starts so that dependencies come first, then
// owner-defined start stages.
func BuildStartupPlan(inv *Inventory, ids []string, outletsToRestore []string, opt PlanOptions) (*Plan, error) {
	p := &Plan{Kind: "startup", Excluded: []Exclusion{}, Warnings: []string{}, Snapshot: map[string]model.PowerState{}}
	g := buildGraph(inv, opt.IndependentHosts)
	var keep []string
	for _, id := range ids {
		s, ok := inv.Systems[id]
		if !ok {
			continue
		}
		if opt.ProxmoxOwnsGuests && s.Kind == model.KindGuest && !opt.recoverGuests[id] {
			if opt.Kind == "manual" {
				p.Excluded = append(p.Excluded, Exclusion{SystemID: id, Name: s.Name, Reason: "Proxmox manages guest startup"})
			}
			continue
		}
		if st, ok := opt.Observed[id]; ok {
			p.Snapshot[id] = st
		}
		switch {
		case s.ScheduleExcluded && opt.Kind == "scheduled":
			p.Excluded = append(p.Excluded, Exclusion{SystemID: id, Name: s.Name, Reason: "excluded from schedules"})
			continue
		case s.Paused(nowOrZero()) && !opt.IncludePaused:
			p.Excluded = append(p.Excluded, Exclusion{SystemID: id, Name: s.Name, Reason: "in maintenance"})
			continue
		case len(s.MethodsFor(model.RoleStart)) == 0 && s.Kind != model.KindGuest:
			p.Excluded = append(p.Excluded, Exclusion{SystemID: id, Name: s.Name, Reason: "no start method (needs BMC, PiKVM ATX, WoL or BIOS AC-restore)"})
			continue
		}
		keep = append(keep, id)
	}
	// Startup order is the reverse of shutdown stages.
	stages, err := g.ShutdownStages(keep)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(stages)-1; i < j; i, j = i+1, j-1 {
		stages[i], stages[j] = stages[j], stages[i]
	}
	var outletIdx []int
	seenOutlets := map[string]bool{}
	for _, oid := range outletsToRestore {
		o, ok := inv.Outlets[oid]
		if !ok || !o.Commissioned {
			return nil, fmt.Errorf("outlet %s missing or not commissioned", oid)
		}
		if seenOutlets[oid] {
			continue
		}
		seenOutlets[oid] = true
		outletIdx = append(outletIdx, len(p.Steps))
		p.Steps = append(p.Steps, PlanStep{Idx: len(p.Steps), Stage: 0, SystemID: oid, Name: "Outlet " + o.Name, Action: ActOutletOn, TimeoutSec: 60, MaxAttempts: 1, Depends: []int{}})
	}
	base := 0
	if len(outletIdx) > 0 {
		base = 1
	}
	index := map[string]int{}
	for si, stage := range stages {
		// Within a topological stage honour owner start stages.
		sort.SliceStable(stage, func(a, b int) bool {
			sa, sb := inv.Systems[stage[a]], inv.Systems[stage[b]]
			if sa.StartStage != sb.StartStage {
				return sa.StartStage < sb.StartStage
			}
			return sa.Name < sb.Name
		})
		for _, id := range stage {
			s := inv.Systems[id]
			step := PlanStep{Idx: len(p.Steps), Stage: si + base, SystemID: id, Name: s.Name, Action: ActStart, TimeoutSec: s.StartTimeoutSec, MaxAttempts: 1, Depends: []int{}}
			for _, b := range g.Before[id] {
				if j, ok := index[b]; ok {
					step.Depends = append(step.Depends, j)
				}
			}
			for _, oi := range outletIdx {
				for _, l := range inv.LoadsOn(p.Steps[oi].SystemID) {
					if l == id {
						step.Depends = append(step.Depends, oi)
					}
				}
			}
			sort.Ints(step.Depends)
			if s.Kind == model.KindGuest {
				step.Note = "reconciled with Proxmox onboot/HA: started only if still stopped"
			}
			index[id] = step.Idx
			p.Steps = append(p.Steps, step)
		}
		max := 0
		for _, id := range stage {
			if t := inv.Systems[id].StartTimeoutSec; t > max {
				max = t
			}
		}
		p.EstimatedSec += max
	}
	return p, nil
}

// Describe renders a plan as text (used in notifications and audit).
func (p *Plan) Describe() string {
	var b strings.Builder
	cur := -1
	for _, s := range p.Steps {
		if s.Stage != cur {
			cur = s.Stage
			fmt.Fprintf(&b, "Stage %d:", cur+1)
		}
		fmt.Fprintf(&b, " %s %s;", s.Action, s.Name)
	}
	if len(p.Excluded) > 0 {
		fmt.Fprintf(&b, " Excluded: %d", len(p.Excluded))
	}
	return b.String()
}
