// SPDX-License-Identifier: Apache-2.0
package engine

import (
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/proxmox"
	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// Exercise the actual overnight scheduler and durable jobs, including a task
// which arrives after the first check but before the node request.
func TestHostRoutineOvernight(t *testing.T) {
	for _, mode := range []string{"normal", "busy before shutdown", "blocked after guests"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			loc, _ := time.LoadLocation("Australia/Perth")
			day := time.Now().In(loc).AddDate(0, 0, 1)
			warning := time.Date(day.Year(), day.Month(), day.Day(), 22, 55, 0, 0, loc)
			r, s, setNow := schedRig(t, warning)
			cfg := r.ex.Cfg()
			cfg.GuestBootGrace = 0
			cfg.SilentAfterAck = 0 // fixed clock within each scheduler tick
			cfg.IndependentHosts = true
			cfg.RecoverBlockedGuests = true
			r.ex.Cfg = func() Config { return cfg }
			sc := nightly()
			sc.Armed = true
			sc.StartAt = "06:00"
			sc.WarningMin = 5
			sc.Targets.Systems = []string{"pve1", "storage"}
			if err := r.st.Put(ctx, store.KindSchedule, sc.ID, sc); err != nil {
				t.Fatal(err)
			}
			relay := m(model.MRelay, "start")
			relay.Commissioned = true
			r.add(model.System{ID: "storage", Kind: model.KindTrueNAS, Name: "Storage", Methods: []model.Method{m(model.MTrueNAS, "observe", "shutdown"), relay}}, &sim.Device{})
			inv, _ := LoadInventory(ctx, r.st)
			node := inv.Systems["pve1"]
			node.DependsOn = []string{"storage"}
			r.add(node, nil)
			r.world.Mutate("vm2", func(d *sim.Device) { d.State = model.StateOff })
			inv, _ = LoadInventory(ctx, r.st)
			for _, sys := range inv.Systems {
				r.ex.Obs.Observe(ctx, inv, sys)
			}
			a, _ := r.ex.Reg.Get(model.MProxmoxNode)
			switch mode {
			case "busy before shutdown":
				r.ex.Reg.Register(busyNode{a})
			case "blocked after guests":
				r.ex.Reg.Register(refuseNode{a, &proxmox.BlockedError{Reason: "backup"}})
			}
			s.Tick(ctx)
			down, _ := JobByOccurrence(ctx, r.st, OccKey(sc.ID, warning.Format(time.DateOnly), "shutdown"))
			if down == nil || down.State != JobPending || !down.NotBefore.Equal(warning.Add(5*time.Minute)) {
				t.Fatal("missing warning window")
			}
			setNow(warning.Add(5 * time.Minute))
			r.ex.Poke(down.ID)
			down = r.waitJob(down.ID, JobCompleted, JobBlocked, JobAborted)
			r.ex.Wait()
			wake := warning.Add(7*time.Hour + 5*time.Minute)
			setNow(wake.Add(-time.Second))
			s.Tick(ctx)
			key := OccKey(sc.ID, warning.Format(time.DateOnly), "startup")
			if early, _ := JobByOccurrence(ctx, r.st, key); early != nil {
				t.Fatal("early wake")
			}
			setNow(wake)
			s.Tick(ctx)
			s.Tick(ctx)
			up, _ := JobByOccurrence(ctx, r.st, key)
			if mode == "busy before shutdown" {
				if down.State != JobAborted || up != nil || len(r.world.CallLog()) != 0 {
					t.Fatal(down.State, r.world.CallLog())
				}
				return
			}
			if up == nil || up.Meta.ParentJobID != down.ID {
				t.Fatal("missing paired wake")
			}
			up = r.waitJob(up.ID, JobCompleted)
			if mode == "normal" {
				if len(up.Steps) != 2 || calls(r.world, "ipmi start") != 1 || calls(r.world, "arduino_relay start") != 1 || calls(r.world, "proxmox_guest start") != 0 {
					t.Fatal(r.world.CallLog())
				}
			} else if len(up.Steps) != 1 || up.Steps[0].SystemID != "vm1" || calls(r.world, "proxmox_guest start") != 1 {
				t.Fatal(r.world.CallLog())
			}
		})
	}
}
