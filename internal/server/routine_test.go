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
