// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

func TestOvernightOverrideBoundaries(t *testing.T) {
	ctx := t.Context()
	loc, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 20, 0, 0, 0, loc)
	r, s, setNow := schedRig(t, now)
	down := OccKey("s1", "2026-12-17", "shutdown")
	up := OccKey("s1", "2026-12-17", "startup")
	if err := s.Skip(ctx, up, "phone"); err == nil {
		t.Fatal("shutdown override consumed the wake")
	}
	if _, err := s.Delay(ctx, down, 8*time.Hour, 24*time.Hour, "phone"); err == nil {
		t.Fatal("accepted a shutdown at the wake time")
	}
	if _, err := s.Early(ctx, down, now.Add(time.Hour), "phone"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TestRun(ctx, "s1", "owner", false); err == nil || err.Error() != "too close to the scheduled shutdown" {
		t.Fatal("trial ignored early warning", err)
	}
	setNow(now.Add(31 * time.Minute))
	s.Tick(ctx)
	if _, err := s.Delay(ctx, down, 10*time.Hour, 24*time.Hour, "phone"); err == nil {
		t.Fatal("pending shutdown crossed its wake time")
	}
	j, err := JobByOccurrence(ctx, r.st, down)
	if err != nil || j == nil || !j.NotBefore.Equal(now.Add(time.Hour)) {
		t.Fatal(j, err)
	}
	setNow(now.Add(2 * time.Hour))
	r.ex.Poke(j.ID)
	r.waitJob(j.ID, JobCancelled)
	if len(r.world.CallLog()) != 0 {
		t.Fatal("suspended controller ran a late shutdown")
	}
}

func TestOvernightReturnAfterRestart(t *testing.T) {
	for _, mode := range []string{"cold cache", "off at warning", "off at dispatch"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			loc, _ := time.LoadLocation("Australia/Perth")
			now := time.Date(2026, 12, 17, 22, 55, 0, 0, loc)
			r, s, setNow := schedRig(t, now)
			r.add(model.System{ID: "host", Kind: model.KindServer, Methods: []model.Method{m(model.MIPMI, "observe", "shutdown", "start")}}, &sim.Device{})
			sc := nightly()
			sc.Armed = true
			sc.Targets.Systems = []string{"host"}
			if err := r.st.Put(ctx, store.KindSchedule, sc.ID, sc); err != nil {
				t.Fatal(err)
			}
			if mode == "off at warning" {
				r.world.Mutate("host", func(d *sim.Device) { d.State = model.StateOff })
				inv, _ := LoadInventory(ctx, r.st)
				r.ex.Obs.Observe(ctx, inv, inv.Systems["host"])
			}
			s.Tick(ctx)
			j, err := JobByOccurrence(ctx, r.st, OccKey(sc.ID, "2026-12-17", "shutdown"))
			if err != nil || j == nil {
				t.Fatal(j, err)
			}
			r.world.Mutate("host", func(d *sim.Device) {
				d.State = model.StateOn
				if mode == "off at dispatch" {
					d.State = model.StateOff
				}
			})
			setNow(now.Add(5 * time.Minute))
			r.ex.Poke(j.ID)
			r.waitJob(j.ID, JobCompleted)
			r.ex.Stop()
			// A change for future nights must not erase last night's return.
			sc.Exceptions = []string{"2026-12-17"}
			sc.StartAt = "09:00"
			if err := r.st.Put(ctx, store.KindSchedule, sc.ID, sc); err != nil {
				t.Fatal(err)
			}
			ex := NewExecutor(r.st, s.Bus, r.ex.Reg, &Observer{Reg: r.ex.Reg})
			ex.Armed, ex.Cfg, ex.Now = r.ex.Armed, r.ex.Cfg, r.ex.Now
			t.Cleanup(ex.Stop)
			if err := ex.Start(ctx, time.Minute); err != nil {
				t.Fatal(err)
			}
			s = &Scheduler{St: r.st, Ex: ex, Bus: s.Bus, Loc: s.Loc, CatchUp: s.CatchUp, Now: s.Now}
			key := OccKey(sc.ID, "2026-12-17", "startup")
			setNow(now.Add(8*time.Hour + 5*time.Minute))
			r.armed = false
			s.Tick(ctx)
			if up, _ := JobByOccurrence(ctx, r.st, key); up != nil {
				t.Fatal("disarmed wake consumed", up)
			}
			r.armed = true
			s.Tick(ctx)
			s.Tick(ctx)
			up, err := JobByOccurrence(ctx, r.st, key)
			if mode == "off at dispatch" {
				if up != nil || len(r.world.CallLog()) != 0 {
					t.Fatal("woke an already-off host")
				}
				return
			}
			if err != nil || up == nil || up.Meta.ParentJobID != j.ID {
				t.Fatal("lost paired wake", err)
			}
			r.waitJob(up.ID, JobCompleted)
			if calls(r.world, "ipmi start") != 1 || calls(r.world, "ipmi shutdown") != 1 {
				t.Fatal(r.world.CallLog())
			}
		})
	}
}

func TestUnknownObserverDoesNotProveSilence(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	for _, state := range []model.PowerState{model.StateUnreachable, model.StateOff} {
		o := Combine("host", []model.Evidence{{State: state, Trusted: state == model.StateOff, At: now}, {State: model.StateUnknown, Detail: "observer error"}}, now)
		if o.State != model.StateUnknown || freshOff(o, r.ex.Cfg()) {
			t.Fatal(o)
		}
		if err := r.ex.authorizeRelay(t.Context(), nil, &Job{}, &Step{Action: ActStart, Override: true}, o); err == nil {
			t.Fatal("allowed press on uncertain state")
		}
	}
	o := Combine("host", []model.Evidence{{State: model.StateUnreachable, Source: "truenas"}, {State: model.StateUnreachable, Source: "ssh"}}, now)
	if o.State != model.StateUnreachable {
		t.Fatal(o)
	}
}

func TestBlockedShutdownWaitsForOutstandingSteps(t *testing.T) {
	ctx := t.Context()
	loc, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 18, 7, 0, 0, 0, loc)
	r, s, _ := schedRig(t, now)
	j := &Job{ID: "down", Kind: "shutdown", State: JobBlocked, OccurrenceKey: OccKey("s1", "2026-12-17", "shutdown"), Meta: JobMeta{ScheduleID: "s1"}, Steps: []Step{
		{JobID: "down", Idx: 0, SystemID: "vm1", Action: ActShutdown, State: StepBlocked},
		{JobID: "down", Idx: 1, SystemID: "vm2", Action: ActShutdown, State: StepIssued, Attempts: 1, Before: model.StateOn},
	}}
	if err := InsertJob(ctx, r.st, j); err != nil {
		t.Fatal(err)
	}
	s.Tick(ctx)
	key := OccKey("s1", "2026-12-17", "startup")
	if _, skip := GetOverride(ctx, r.st, OvSkip, key); skip {
		t.Fatal("wake discarded during verification")
	}
	j.Steps[1].State = StepDone
	if err := SaveStep(ctx, r.st, j.Steps[1]); err != nil {
		t.Fatal(err)
	}
	s.Tick(ctx)
	if up, err := JobByOccurrence(ctx, r.st, key); err != nil || up == nil {
		t.Fatal("settled job lost its wake", err)
	}
}

func TestDelayPendingEarlyUsesOriginalPlan(t *testing.T) {
	ctx := t.Context()
	loc, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 20, 45, 0, 0, loc)
	r, s, _ := schedRig(t, now)
	key := OccKey("s1", "2026-12-17", "shutdown")
	if _, err := s.Early(ctx, key, now.Add(15*time.Minute), "phone"); err != nil {
		t.Fatal(err)
	}
	s.Tick(ctx)
	at, err := s.Delay(ctx, key, 3*time.Hour, time.Hour, "phone")
	if err != nil || !at.Equal(now.Add(3*time.Hour+15*time.Minute)) {
		t.Fatal(at, err)
	}
	if _, err := s.Delay(ctx, key, time.Minute, time.Hour, "phone"); err == nil {
		t.Fatal("delay limit bypassed")
	}
	o, _ := NextShutdown(ctx, r.st, loc, now)
	if o == nil || o.Early || !o.At.Equal(at) {
		t.Fatal(o)
	}
	if err := s.ResetEarly(ctx, key, "phone"); err != nil {
		t.Fatal(err)
	}
	j, err := JobByOccurrence(ctx, r.st, key)
	if err != nil || j == nil || !j.NotBefore.Equal(at) {
		t.Fatal("reset resurrected earlier time", j, err)
	}
}

func TestClockRollbackSuspendsScheduler(t *testing.T) {
	ctx := t.Context()
	loc, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, loc)
	r, s, setNow := schedRig(t, now)
	if err := SetOverride(ctx, r.st, OvPause, "all", now.Add(time.Hour).Format(time.RFC3339), "owner"); err != nil {
		t.Fatal(err)
	}
	s.Tick(ctx)
	if err := ClearOverride(ctx, r.st, OvPause, "all"); err != nil {
		t.Fatal(err)
	}
	setNow(now.Add(-10 * time.Hour))
	s.Tick(ctx)
	if j, err := JobByOccurrence(ctx, r.st, OccKey("s1", "2026-12-17", "shutdown")); err != nil || j != nil {
		t.Fatal(j, err)
	}
}
