// SPDX-License-Identifier: Apache-2.0
package engine

import (
	"context"
	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/adapters/proxmox"
	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
	"slices"
	"testing"
	"time"
)

type refuseNode struct {
	adapters.Adapter
	err error
}

func (n refuseNode) Shutdown(context.Context, adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, n.err
}

func TestTrialRestore(t *testing.T) {
	for _, mode := range []string{"success", "guest locked", "cancel", "nas already up", "host only", "recover blocked", "no recovery", "node refused", "ambiguous"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			r := proxmoxRig(t)
			refused := mode == "node refused" || mode == "ambiguous"
			if refused {
				a, _ := r.ex.Reg.Get(model.MProxmoxNode)
				var err error = &proxmox.BlockedError{Reason: "active node task: backup"}
				if mode == "ambiguous" {
					err = adapters.ErrAmbiguous
				}
				r.ex.Reg.Register(refuseNode{a, err})
			}
			if refused || mode == "host only" || mode == "recover blocked" || mode == "no recovery" {
				cfg := r.ex.Cfg()
				cfg.GuestBootGrace = 0
				cfg.RecoverBlockedGuests = mode != "no recovery"
				cfg.IndependentHosts = true
				r.ex.Cfg = func() Config { return cfg }
			}
			off := skew(r)
			now := time.Now().UTC()
			// The test clock always has a six-hour window before the next nightly shutdown.
			sc := nightly()
			sc.Timezone = "UTC"
			sc.ShutdownAt = now.Add(6 * time.Hour).Format("15:04")
			sc.StartAt = now.Add(10 * time.Hour).Format("15:04")
			sc.Armed = true
			sc.Targets.Systems = []string{"pve1", "storage"}
			if err := r.st.Put(ctx, store.KindSchedule, sc.ID, sc); err != nil {
				t.Fatal(err)
			}
			relay := m(model.MRelay, "start")
			relay.Commissioned = true
			r.add(model.System{ID: "storage", Kind: model.KindTrueNAS, Name: "Storage", Methods: []model.Method{m(model.MTrueNAS, "observe", "shutdown"), relay}}, &sim.Device{})
			inv, _ := LoadInventory(ctx, r.st)
			pve := inv.Systems["pve1"]
			pve.DependsOn = []string{"storage"}
			r.add(pve, nil)
			r.world.Mutate("vm2", func(d *sim.Device) {
				if mode == "guest locked" || mode == "recover blocked" || mode == "no recovery" {
					d.Locked = "backup"
				} else {
					d.State = model.StateOff
				}
			})
			s := &Scheduler{St: r.st, Ex: r.ex, Now: r.ex.Now, Bus: r.ex.Bus, Loc: func() *time.Location { return time.UTC }, CatchUp: func() time.Duration { return time.Minute }}
			r.ex.MainsOK = func(model.Domain) bool { return false }
			if _, err := s.TestRun(ctx, sc.ID, "admin", true); err == nil {
				t.Fatal("accepted without mains")
			}
			r.ex.MainsOK = func(model.Domain) bool { return true }
			if _, err := s.TestRun(ctx, sc.ID, "admin", false); err != nil {
				t.Fatal(err)
			}
			node, _ := r.ex.Reg.Get(model.MProxmoxNode)
			r.ex.Reg.Register(busyNode{node})
			if _, err := s.TestRun(ctx, sc.ID, "admin", false); err == nil {
				t.Fatal("preview ignored busy node")
			}
			r.ex.Reg.Register(node)
			result, err := s.TestRun(ctx, sc.ID, "admin", true)
			if err != nil {
				t.Fatal(err)
			}
			down := result.(*Job)
			if _, err := s.TestRun(ctx, sc.ID, "admin", true); err == nil {
				t.Fatal("duplicate test")
			}
			if len(r.world.CallLog()) > 0 {
				t.Fatal("early command")
			}
			if mode == "cancel" {
				if err := r.ex.Cancel(ctx, down.ID, "admin", "cancel trial"); err != nil {
					t.Fatal(err)
				}
				s.Tick(ctx)
				if j, _ := JobByOccurrence(ctx, r.st, "test-up:"+down.ID); j != nil {
					t.Fatal("cancelled run restored")
				}
				return
			}
			off.Store(int64(61 * time.Second))
			r.ex.Poke(down.ID)
			down = r.waitJob(down.ID, JobCompleted, JobFailed)
			s.Tick(ctx)
			s.Tick(ctx)
			up, err := JobByOccurrence(ctx, r.st, "test-up:"+down.ID)
			if err != nil || up == nil {
				t.Fatal("missing restore", err, down.Summary)
			}
			if mode == "no recovery" || mode == "ambiguous" {
				full := r.waitJob(up.ID, JobFailed)
				if len(full.Steps) != 0 || calls(r.world, "proxmox_guest start") != 0 {
					t.Fatal(full.Summary)
				}
				return
			}
			if mode == "node refused" || mode == "guest locked" || mode == "recover blocked" {
				if down.State != JobFailed {
					t.Fatal("should have stopped")
				}
				for i := 0; i < 400; i++ {
					if j, _ := LoadJob(ctx, r.st, up.ID); j.State == JobCompleted {
						break
					}
					off.Add(int64(time.Second))
					time.Sleep(5 * time.Millisecond)
				}
				r.waitJob(up.ID, JobCompleted)
				if calls(r.world, "proxmox_guest start") != 1 || !slices.Contains(r.world.CallLog(), "proxmox_guest start vm1") || slices.Contains(r.world.CallLog(), "proxmox_node shutdown pve1") {
					t.Fatal(r.world.CallLog())
				}
				return
			}
			if up.State != JobPending || up.NotBefore.Sub(down.FinishedAt) != 10*time.Minute {
				t.Fatal("invalid timer", up.NotBefore, down.FinishedAt)
			}
			if mode == "nas already up" {
				r.world.Mutate("storage", func(d *sim.Device) { d.State = model.StateOn })
			}
			off.Store(int64(11 * time.Minute))
			r.ex.Poke(up.ID)
			for i := 0; i < 80; i++ {
				j, _ := LoadJob(ctx, r.st, up.ID)
				if j.State == JobCompleted {
					break
				}
				off.Add(int64(5 * time.Second))
				time.Sleep(20 * time.Millisecond)
			}
			r.waitJob(up.ID, JobCompleted)
			if mode == "host only" {
				full, err := LoadJob(ctx, r.st, up.ID)
				if err != nil || len(full.Steps) != 2 || calls(r.world, "proxmox_guest start") != 0 {
					t.Fatal(err, r.world.CallLog())
				}
			}
			log := r.world.CallLog()
			if slices.Contains(log, "arduino_relay start storage") != (mode == "success" || mode == "host only") || !slices.Contains(log, "ipmi start pve1") || slices.Contains(log, "proxmox_guest start vm2") || len(r.outlets.calls) > 0 {
				t.Fatal(log)
			}
		})
	}
}

type busyNode struct{ adapters.Adapter }

func (busyNode) CheckNodeTasks(context.Context, adapters.Target) error {
	return &proxmox.BlockedError{Reason: "active node task: backup"}
}
func TestBusyNodeLeavesGuestsRunning(t *testing.T) {
	r := proxmoxRig(t)
	a, _ := r.ex.Reg.Get(model.MProxmoxNode)
	r.ex.Reg.Register(busyNode{a})
	job, err := r.ex.Create(t.Context(), JobSpec{Kind: "shutdown", Priority: PrioScheduled, Targets: []string{"pve1"}})
	if err != nil {
		t.Fatal(err)
	}
	r.waitJob(job.ID, JobAborted)
	if len(r.world.CallLog()) != 0 {
		t.Fatal(r.world.CallLog())
	}
}
