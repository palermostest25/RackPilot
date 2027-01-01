// SPDX-License-Identifier: Apache-2.0
package server

import (
	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
	"testing"
	"time"
)

func TestSimpleRoutine(t *testing.T) {
	b := rig(t, true)
	b.call(t, "session", nil, 200)
	o := model.Outlet{ID: "strip", Name: "Strip", DomainID: "rack", Source: "tapo", Host: "192.0.2.18", AlwaysOn: true}
	if err := b.a.st.Put(t.Context(), "outlet", o.ID, o); err != nil {
		t.Fatal(err)
	}
	b.call(t, "power/plug", object{"plug": object{"id": o.ID, "source": "tapo", "host": o.Host, "password": token(), "username": "demo@example.invalid"}}, 200)
	q := routineRequest{Schedule: "night", Outlet: o.ID, Down: "23:00", Up: "06:00", Hosts: []string{"node", "archive"}, Grace: 10, Outage: true, Restore: true, Mode: "preview"}
	invalid := q
	invalid.Hosts = []string{"control"}
	b.call(t, "routine", invalid, 400)
	invalid.Hosts = []string{"worker"}
	b.call(t, "routine", invalid, 400)
	var review object
	for i := 0; i < 40; i++ {
		review = b.call(t, "routine", q, 200)
		if review["issues"] == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if review["issues"] != nil {
		t.Fatal(review["issues"])
	}
	q.Mode = "enable"
	q.Revision = review["revision"].(string)
	b.call(t, "routine", q, 400)
	q.Confirm = "ARM"
	b.call(t, "routine", q, 400)
	q.Wiring = true
	q.Boot = true
	invalid = q
	invalid.Up = "06:03"
	b.call(t, "routine", invalid, 400)
	inv, _ := engine.LoadInventory(t.Context(), b.a.st)
	if b.a.ex.Armed() || len(inv.LoadsOn(o.ID)) != 0 {
		t.Fatal("preview or invalid request changed configuration")
	}
	if _, e := b.a.st.DB.Exec("CREATE TRIGGER simulate_failure BEFORE UPDATE ON docs WHEN OLD.kind='domain' BEGIN SELECT RAISE(ABORT,'test'); END"); e != nil {
		t.Fatal(e)
	}
	b.call(t, "routine", q, 400)
	inv, _ = engine.LoadInventory(t.Context(), b.a.st)
	if b.a.ex.Armed() || len(inv.LoadsOn(o.ID)) != 0 || inv.Outlets[o.ID].CutEnabled {
		t.Fatal("partial activation")
	}
	b.a.st.DB.Exec("DROP TRIGGER simulate_failure")
	b.call(t, "routine", q, 200)
	inv, _ = engine.LoadInventory(t.Context(), b.a.st)
	sc, _ := store.Get[model.Schedule](t.Context(), b.a.st, "schedule", "night")
	if !b.a.ex.Armed() || !inv.Domains["rack"].OutageArmed || !sc.Armed || sc.StartAt != "06:00" || !inv.Outlets[o.ID].CutEnabled || inv.Outlets[o.ID].AlwaysOn || len(inv.LoadsOn(o.ID)) != 2 {
		t.Fatal("missing activation")
	}
	if len(b.a.world.CallLog()) != 0 {
		t.Fatal("unexpected command")
	}
}

func TestTestRunRequiresExplicitConfirmation(t *testing.T) {
	b := rig(t, true)
	b.call(t, "session", nil, 200)
	q := object{"mode": "start", "schedule": "night"}
	b.call(t, "test-run", q, 400)
	q["confirm"] = "TEST"
	b.call(t, "test-run", q, 400)
	sc, _ := store.Get[model.Schedule](t.Context(), b.a.st, "schedule", "night")
	sc.Armed = true
	sc.Timezone = "UTC"
	sc.ShutdownAt = time.Now().UTC().Add(5 * time.Hour).Format("15:04")
	sc.StartAt = time.Now().UTC().Add(8 * time.Hour).Format("15:04")
	b.call(t, "save", object{"kind": "schedule", "value": sc, "confirm": "ARM"}, 200)
	b.call(t, "settings", object{"values": object{"automation.armed": true}, "confirm": "ARM"}, 200)
	for i := 0; i < 40; i++ {
		inv, _ := engine.LoadInventory(t.Context(), b.a.st)
		if b.a.power.MainsOK(inv.Domains["rack"]) && !b.a.power.Suppressed("rack") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	check := b.call(t, "check", object{"schedule": "night"}, 200)
	if len(check["systems"].([]any)) == 0 || check["key"] == "" || len(b.a.world.CallLog()) != 0 {
		t.Fatal("check", check)
	}
	if jobs, _ := engine.ListJobs(t.Context(), b.a.st, true, 10); len(jobs) != 0 {
		t.Fatal("a check created a job")
	}
	b.call(t, "check", object{"schedule": "missing"}, 400)
	b.call(t, "test-run", object{"mode": "preview", "schedule": "night"}, 200)
	b.call(t, "test-run", object{"mode": "start", "schedule": "night"}, 400)
	job := b.call(t, "test-run", q, 200)
	if job["state"] != "pending" || job["dry_run"] != false || len(b.a.world.CallLog()) != 0 {
		t.Fatal(job["state"])
	}
	b.call(t, "job", object{"id": job["id"], "action": "cancel"}, 200)
}

func TestScheduleActivationBoundary(t *testing.T) {
	b := rig(t, true)
	b.call(t, "session", nil, 200)
	read := func() model.Schedule {
		s, err := store.Get[model.Schedule](t.Context(), b.a.st, store.KindSchedule, "night")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := read()
	for _, change := range []string{"arm", "targets", "rename"} {
		prev := *s.ActiveSince
		switch change {
		case "arm":
			s.Armed = true
			b.call(t, "save", object{"kind": "schedule", "value": s}, 400)
			if read().Armed {
				t.Fatal("armed without confirmation")
			}
		case "targets":
			s.Targets.Systems = []string{"archive"}
		case "rename":
			s.Name = "Renamed"
		}
		before := time.Now()
		b.call(t, "save", object{"kind": "schedule", "value": s, "confirm": "ARM"}, 200)
		s = read()
		if change == "rename" {
			if !s.ActiveSince.Equal(prev) {
				t.Fatal("rename reset activation")
			}
		} else if s.ActiveSince.Before(before) {
			t.Fatalf("%s retained historical activation", change)
		}
	}
}
