// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// Override kinds used by the checks.
const (
	// ovAlert records that an alert was already sent for an occurrence.
	ovAlert = "alert"
	// ovError holds the last reason a shutdown could not be planned.
	ovError = "plan_error"
)

// Check is a read-only look at the next shutdown: what it would turn off and
// what would stop it. Nothing is powered off and no job is created.
type Check struct {
	ScheduleID string      `json:"schedule_id"`
	Name       string      `json:"name"`
	Key        string      `json:"key"`
	CheckedAt  time.Time   `json:"checked_at"`
	At         time.Time   `json:"at"`
	Systems    []string    `json:"systems"`
	Excluded   []Exclusion `json:"excluded"`
	Changes    []string    `json:"changes"`
	Blockers   []Blocker   `json:"blockers"`
}

type checkState struct {
	mu    sync.Mutex // one check at a time
	view  sync.Mutex // guards last
	last  map[string]Check
	noted map[string]string
	final map[string]bool
}

// LastCheck returns the newest check of a schedule.
func (s *Scheduler) LastCheck(scheduleID string) (Check, bool) {
	s.checks.view.Lock()
	defer s.checks.view.Unlock()
	c, ok := s.checks.last[scheduleID]
	return c, ok
}

func (s *Scheduler) runChecks(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		s.CheckTick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

const (
	checkEvery  = 10 * time.Minute // while a shutdown is near
	checkIdle   = time.Hour        // otherwise, to keep the guest list current
	checkFinal  = 2 * time.Minute  // last look, and escalation
	checkSettle = 30 * time.Minute // transient problems alert only this close
)

// syncRetry is the pause before a failed read of the guest list is repeated.
var syncRetry = 10 * time.Second

// CheckTick runs the checks that are due and finishes late shutdowns.
func (s *Scheduler) CheckTick(ctx context.Context) {
	s.checks.mu.Lock()
	defer s.checks.mu.Unlock()
	s.Ex.followUp(ctx)
	scheds, err := store.List[model.Schedule](ctx, s.St, store.KindSchedule)
	if err != nil || !s.Ex.Armed() {
		return
	}
	now := s.Now()
	if v, ok := GetOverride(ctx, s.St, OvPause, "all"); ok {
		if until, err := time.Parse(time.RFC3339, v); err != nil || now.Before(until) {
			return
		}
	}
	lead := 2 * time.Hour
	if s.CheckLead != nil {
		lead = s.CheckLead()
	}
	for _, sc := range scheds {
		if !sc.Enabled || !sc.Armed {
			continue
		}
		o, _ := NextForSchedules(ctx, s.St, s.Loc(), now, []model.Schedule{sc})
		if o == nil {
			continue
		}
		left := o.At.Sub(now)
		near, final := left <= lead, left <= checkFinal
		last, checked := s.LastCheck(sc.ID)
		age := now.Sub(last.CheckedAt)
		switch {
		case !checked || last.Key != o.Key:
		case final && !s.checks.final[o.Key]:
		case near && age >= checkEvery:
		case near && o.At.Add(-lead).After(last.CheckedAt): // first look inside the window
		case age >= checkIdle:
		default:
			continue
		}
		c, err := s.check(ctx, sc, *o)
		if err != nil {
			continue
		}
		if final {
			if s.checks.final == nil {
				s.checks.final = map[string]bool{}
			}
			s.checks.final[o.Key] = true
		}
		if near {
			s.report(ctx, sc, c, left, final)
		}
	}
}

// CheckNow checks the next shutdown of a schedule on request.
func (s *Scheduler) CheckNow(ctx context.Context, scheduleID string) (Check, error) {
	sc, err := store.Get[model.Schedule](ctx, s.St, store.KindSchedule, scheduleID)
	if err != nil {
		return Check{}, err
	}
	o, _ := NextForSchedules(ctx, s.St, s.Loc(), s.Now(), []model.Schedule{sc})
	if o == nil {
		return Check{}, errors.New("this schedule has no upcoming shutdown")
	}
	s.checks.mu.Lock()
	defer s.checks.mu.Unlock()
	return s.check(ctx, sc, *o)
}

func (s *Scheduler) check(ctx context.Context, sc model.Schedule, o Occurrence) (Check, error) {
	e := s.Ex
	c := Check{ScheduleID: sc.ID, Name: sc.Name, Key: o.Key, CheckedAt: s.Now(), At: o.At, Systems: []string{}, Excluded: []Exclusion{}, Changes: []string{}, Blockers: []Blocker{}}
	if err := e.CloseSettled(ctx); err != nil {
		return c, err
	}
	rep, syncErr := e.syncGuests(ctx)
	if syncErr != nil {
		// One dropped reply, or a guest being created, is not a problem yet.
		select {
		case <-ctx.Done():
		case <-time.After(syncRetry):
		}
		var again GuestReport
		again, syncErr = e.syncGuests(ctx)
		again.Changes = append(rep.Changes, again.Changes...)
		rep = again
	}
	if ctx.Err() != nil {
		return c, ctx.Err()
	}
	c.Changes = append(c.Changes, rep.Changes...)
	inv, err := LoadInventory(ctx, s.St)
	if err != nil {
		return c, err
	}
	targets := inv.Expand(sc.Targets)
	observed := e.Obs.States(inv.SortedIDs())
	// An excluded guest only holds its host while it runs: look, do not guess.
	first, err := BuildShutdownPlan(inv, targets, PlanOptions{Kind: "scheduled", Observed: observed})
	if err != nil {
		return c, err
	}
	for _, x := range first.Excluded {
		observed[x.SystemID] = e.Obs.Observe(ctx, inv, inv.Systems[x.SystemID]).State
	}
	plan, err := BuildShutdownPlan(inv, targets, PlanOptions{Kind: "scheduled", OutletCut: sc.OutletCut, Observed: observed})
	if err != nil {
		return c, err
	}
	c.Excluded = append(c.Excluded, plan.Excluded...)
	for _, st := range plan.Steps {
		c.Systems = append(c.Systems, st.Name)
	}
	add := func(b Blocker) {
		if b.Hosts == nil {
			b.Hosts = heldBy(inv, plan, b.SystemID)
		}
		c.Blockers = append(c.Blockers, b)
	}
	if syncErr != nil {
		c.Blockers = append(c.Blockers, Blocker{Name: "Proxmox", Reason: "cannot be checked, so new or deleted guests may be missed: " + syncErr.Error(), Action: "check that Proxmox is online and that its RackPilot token still works", Hosts: []string{}})
	}
	excluded := map[string]bool{}
	for _, x := range plan.Excluded {
		excluded[x.SystemID] = true
		held := heldBy(inv, plan, x.SystemID)
		if observed[x.SystemID] == model.StateOff || len(held) == 0 && !slices.Contains(targets, x.SystemID) {
			continue
		}
		sys := inv.Systems[x.SystemID]
		add(Blocker{SystemID: sys.ID, Name: sys.Name, VMID: sys.VMID, Reason: "is left out of the shutdown (" + x.Reason + ") and is not off", Action: "shut it down yourself, or turn off Exclude from schedules (or Always on) for it under Systems", Hosts: held})
	}
	for _, b := range rep.Blockers {
		if !excluded[b.SystemID] && plan.has(b.SystemID) {
			add(b)
		}
	}
	if j, err := JobByOccurrence(ctx, s.St, o.Key); err == nil && j == nil {
		if _, _, err := e.admit(ctx, inv, plan, JobSpec{Kind: "shutdown", Priority: PrioScheduled}); err != nil {
			c.Blockers = append(c.Blockers, Blocker{Name: "Another run", Reason: "is still open: " + err.Error(), Action: "open Activity and finish or abort it", Hosts: hostNames(inv, plan), Transient: true})
		}
	}
	for _, st := range plan.Steps {
		sys := inv.Systems[st.SystemID]
		if st.Action != ActShutdown || sys.Kind == model.KindGuest || e.Reg.Demo {
			continue
		}
		if obs := e.Obs.Observe(ctx, inv, sys); obs.State != model.StateOn && obs.State != model.StateReady {
			if obs.State != model.StateOff {
				add(Blocker{SystemID: sys.ID, Name: sys.Name, Reason: "is not answering", Action: "check its network and API connection", Transient: true, Hosts: []string{sys.Name}})
			}
			continue
		}
		if err := e.checkHostMethods(ctx, inv, sys); err != nil {
			add(Blocker{SystemID: sys.ID, Name: sys.Name, Reason: "failed its check: " + err.Error(), Action: "open Systems and test this host's connections", Hosts: []string{sys.Name}, Transient: strings.Contains(err.Error(), "currently running")})
		}
		if err := e.hostTasks(ctx, inv, sys); err != nil {
			add(Blocker{SystemID: sys.ID, Name: sys.Name, Reason: "is busy: " + err.Error(), Action: fmt.Sprintf("let it finish. RackPilot waits up to %d min for it", int(e.Cfg().HostTaskWait.Minutes())), Transient: true})
		}
	}
	s.checks.view.Lock()
	if s.checks.last == nil {
		s.checks.last = map[string]Check{}
	}
	s.checks.last[sc.ID] = c
	s.checks.view.Unlock()
	return c, nil
}

// report logs the check and sends each problem once per night, then once more
// as an escalation when it is still there at the last look.
func (s *Scheduler) report(ctx context.Context, sc model.Schedule, c Check, left time.Duration, final bool) {
	at := c.At.In(s.Loc()).Format("Mon 15:04")
	msg := fmt.Sprintf("Check for %s: %d steps planned, no problems", at, len(c.Systems))
	if n := len(c.Blockers); n > 0 {
		texts := make([]string, 0, n)
		for _, b := range c.Blockers {
			texts = append(texts, b.Text())
		}
		msg = fmt.Sprintf("Check for %s: %d steps planned, %d to fix. %s", at, len(c.Systems), n, strings.Join(texts, " "))
	}
	if s.checks.noted[sc.ID] != msg || final {
		if s.checks.noted == nil {
			s.checks.noted = map[string]string{}
		}
		s.checks.noted[sc.ID] = msg
		s.Bus.Emit(ctx, events.Event{Severity: model.SevInfo, Category: "schedule.checked", Target: sc.ID, Message: msg, Detail: map[string]any{"occurrence": c.Key, "excluded": len(c.Excluded), "minutes_left": int(left.Minutes())}})
	}
	var open []string
	for _, b := range c.Blockers {
		if b.Transient && left > checkSettle {
			continue
		}
		open = append(open, b.Name)
		if !final {
			// The reason may carry changing detail. The same system and the
			// same advice is the same problem.
			s.alert(ctx, c.Key, "blocker:"+b.SystemID+b.Name+b.Action, events.Event{Severity: model.SevWarning, Category: "schedule.blocker", Target: b.SystemID, Message: fmt.Sprintf("Shutdown at %s has a problem. %s", at, b.Text()), Detail: map[string]any{"occurrence": c.Key}})
		}
	}
	if final && len(open) > 0 {
		var hosts []string
		for _, b := range c.Blockers {
			for _, h := range b.Hosts {
				if !slices.Contains(hosts, h) {
					hosts = append(hosts, h)
				}
			}
		}
		text := fmt.Sprintf("Shutdown at %s starts now with an unsolved problem: %s.", at, nameList(open))
		if len(c.Blockers) == 1 {
			text = fmt.Sprintf("Shutdown at %s starts now with an unsolved problem. %s", at, c.Blockers[0].Text())
		} else if len(hosts) > 0 {
			text += " Expected to stay on: " + nameList(hosts) + "."
		}
		s.alert(ctx, c.Key, "escalated", events.Event{Severity: model.SevCritical, Category: "schedule.unresolved", Target: sc.ID, Message: text, Detail: map[string]any{"occurrence": c.Key}})
	}
}

// alert emits an event once per occurrence and problem, even after a restart.
func (s *Scheduler) alert(ctx context.Context, occKey, problem string, ev events.Event) {
	key := fmt.Sprintf("%s:%x", occKey, sha256.Sum256([]byte(ev.Category+problem)))[:len(occKey)+17]
	if _, sent := GetOverride(ctx, s.St, ovAlert, key); sent {
		return
	}
	if SetOverride(ctx, s.St, ovAlert, key, ev.Message, "scheduler") == nil {
		s.Bus.Emit(ctx, ev)
	}
}

// PruneNotes drops alert marks and planning errors of past occurrences.
func PruneNotes(ctx context.Context, st *store.Store, before time.Time) error {
	return st.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM overrides WHERE kind IN (?,?) AND created_at<?", ovAlert, ovError, before.UnixMilli())
		return err
	})
}

func (p *Plan) has(id string) bool {
	return slices.ContainsFunc(p.Steps, func(s PlanStep) bool { return s.SystemID == id })
}

// heldBy names the planned systems that cannot turn off while id is on.
func heldBy(inv *Inventory, plan *Plan, id string) []string {
	g := BuildGraph(inv)
	held := []string{}
	seen := map[string]bool{id: true}
	for changed := true; changed; {
		changed = false
		for _, st := range plan.Steps {
			if seen[st.SystemID] || !slices.ContainsFunc(g.After[st.SystemID], func(a string) bool { return seen[a] }) {
				continue
			}
			seen[st.SystemID], changed = true, true
			held = append(held, st.Name)
		}
	}
	return held
}

func hostNames(inv *Inventory, plan *Plan) []string {
	out := []string{}
	for _, st := range plan.Steps {
		if s, ok := inv.Systems[st.SystemID]; ok && s.Kind != model.KindGuest {
			out = append(out, st.Name)
		}
	}
	sort.Strings(out)
	return out
}

// hostTasks asks a host for running tasks that would hold its shutdown.
func (e *Executor) hostTasks(ctx context.Context, inv *Inventory, sys model.System) error {
	methods := sys.MethodsFor(model.RoleShutdown)
	if sys.Kind != model.KindProxmoxNode || len(methods) == 0 {
		return nil
	}
	ad, err := e.Reg.Get(methods[0].Type)
	if err != nil {
		return err
	}
	checker, ok := ad.(interface {
		CheckNodeTasks(context.Context, adapters.Target) error
	})
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return checker.CheckNodeTasks(ctx, TargetFor(inv, sys, methods[0], e.Obs.Secret))
}
