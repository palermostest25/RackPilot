// SPDX-License-Identifier: Apache-2.0
package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/model"
)

// A NAS whose relay press is refused must not hold the rest of the startup.
func startupRig(t *testing.T) *rig {
	r := proxmoxRig(t)
	relay := m(model.MRelay, "start")
	relay.Commissioned = true
	r.add(model.System{ID: "storage", Kind: model.KindTrueNAS, Name: "Storage", Methods: []model.Method{m(model.MTrueNAS, "observe", "shutdown"), relay}}, &sim.Device{State: model.StateOff})
	inv, _ := LoadInventory(context.Background(), r.st)
	pve := inv.Systems["pve1"]
	pve.DependsOn = []string{"storage"}
	r.add(pve, nil)
	r.world.Mutate("pve1", func(d *sim.Device) { d.State = model.StateOff })
	r.world.Mutate("vm1", func(d *sim.Device) { d.State = model.StateOff })
	return r
}

func TestStartupBlockedNASDoesNotBlockTheRest(t *testing.T) {
	r := startupRig(t)
	j, err := r.ex.Create(context.Background(), JobSpec{Kind: "startup", Targets: []string{"storage", "pve1", "vm1"}, Priority: PrioManual, RequestedBy: "admin", Reason: "t"})
	if err != nil {
		t.Fatal(err)
	}
	j = r.waitJob(j.ID, JobBlocked, JobCompleted, JobFailed)
	if st := stepFor(j, "storage"); st.State != StepBlocked || !strings.Contains(st.LastError, "relay press refused") {
		t.Fatalf("storage should name why it was refused: %+v", st)
	}
	if !slices.Contains(r.world.CallLog(), "ipmi start pve1") {
		t.Fatalf("pve1 must start on its own: %v", r.world.CallLog())
	}
	if slices.Contains(r.world.CallLog(), "arduino_relay start storage") {
		t.Fatal("unpaired relay press")
	}
	if st := stepFor(j, "pve1"); st.BlockedBy != "" {
		t.Fatalf("pve1 should not be waiting on the NAS: %+v", st)
	}
}

func TestStartNowPressesTheRelayForAnUnpairedStartup(t *testing.T) {
	ctx := context.Background()
	r := startupRig(t)
	j, _ := r.ex.Create(ctx, JobSpec{Kind: "startup", Targets: []string{"storage"}, Priority: PrioManual, RequestedBy: "admin", Reason: "t"})
	j = r.waitJob(j.ID, JobBlocked)
	idx := stepFor(j, "storage").Idx
	if err := r.ex.StartNow(ctx, j.ID, idx, "admin"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200 && !slices.Contains(r.world.CallLog(), "arduino_relay start storage"); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !slices.Contains(r.world.CallLog(), "arduino_relay start storage") {
		j, _ = LoadJob(ctx, r.st, j.ID)
		t.Fatalf("no press: %+v", j.Steps)
	}
	// A machine that answers is never pressed, even on request.
	r2 := startupRig(t)
	r2.world.Mutate("storage", func(d *sim.Device) { d.State = model.StateOn })
	j2, _ := r2.ex.Create(ctx, JobSpec{Kind: "startup", Targets: []string{"storage"}, Priority: PrioManual, RequestedBy: "admin", Reason: "t"})
	r2.waitJob(j2.ID, JobCompleted)
	if slices.Contains(r2.world.CallLog(), "arduino_relay start storage") {
		t.Fatal("pressed a running system")
	}
}

func TestGuestsGetTimeToStartThemselves(t *testing.T) {
	ctx := context.Background()
	r := proxmoxRig(t)
	r.grace = 0 // never send a start request for guests
	r.world.Mutate("vm1", func(d *sim.Device) { d.State = model.StateOff })
	j, _ := r.ex.Create(ctx, JobSpec{Kind: "startup", Targets: []string{"vm1"}, Priority: PrioManual, RequestedBy: "admin", Reason: "t"})
	time.Sleep(300 * time.Millisecond)
	if calls(r.world, "proxmox_guest start") != 0 {
		t.Fatal("RackPilot started a guest that Proxmox owns")
	}
	// Proxmox brings it up by itself: the step completes without a command.
	r.world.Mutate("vm1", func(d *sim.Device) { d.State = model.StateOn })
	r.waitJob(j.ID, JobCompleted)
	if calls(r.world, "proxmox_guest start") != 0 {
		t.Fatal("start sent for a guest that came up by itself")
	}
}

func TestIndependentHostBoot(t *testing.T) {
	for _, kind := range []string{"scheduled", "outage"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			r := startupRig(t)
			cfg := r.ex.Cfg()
			cfg.GuestBootGrace = 0
			cfg.IndependentHosts = true
			r.ex.Cfg = func() Config { return cfg }
			inv, _ := LoadInventory(ctx, r.st)
			down, err := BuildShutdownPlan(inv, []string{"storage"}, PlanOptions{})
			if err != nil || len(down.Steps) != 4 || len(down.Steps[3].Depends) != 1 {
				t.Fatalf("shutdown order changed: %+v %v", down, err)
			}
			priority := PrioScheduled
			if kind == "outage" {
				priority = PrioOutage
			}
			j, err := r.ex.Create(ctx, JobSpec{Kind: "startup", Priority: priority, Targets: []string{"storage", "pve1", "vm1", "vm2"}, Meta: JobMeta{StaggerSec: 20}, PlanOpts: PlanOptions{Kind: kind}})
			if err != nil {
				t.Fatal(err)
			}
			if len(j.Steps) != 2 || len(j.Steps[0].Depends)+len(j.Steps[1].Depends) != 0 || j.Steps[0].Stage != j.Steps[1].Stage {
				t.Fatalf("expected two independent hosts: %+v", j.Steps)
			}
			if kind == "scheduled" && j.Meta.StaggerSec != 0 || kind == "outage" && j.Meta.StaggerSec != 20 {
				t.Fatal("incorrect stagger")
			}
			// An unpaired relay is refused. The other host must still start.
			j = r.waitJob(j.ID, JobBlocked)
			if calls(r.world, "ipmi start") != 1 || calls(r.world, "proxmox_guest start") != 0 || calls(r.world, "arduino_relay start") != 0 {
				t.Fatal(r.world.CallLog())
			}
		})
	}
}

func TestBootWindowSurvivesFallbackTimer(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.armed = true
	off := skew(r)
	r.world.Now = r.ex.Now
	r.add(model.System{ID: "node", Name: "node", Kind: model.KindServer, StartTimeoutSec: 900, Methods: []model.Method{m(model.MIPMI, "observe", "start"), m(model.MWoL, "start")}}, &sim.Device{State: model.StateOff, StartDelay: 8 * time.Minute})
	j, err := r.ex.Create(ctx, JobSpec{Kind: "startup", Targets: []string{"node"}, Priority: PrioManual})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		j, err = LoadJob(ctx, r.st, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if j.Steps[0].State == StepIssued {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	st := j.Steps[0]
	if st.Deadline.Sub(st.IssuedAt) != 15*time.Minute {
		t.Fatal("readiness was shortened", st)
	}
	off.Store(int64(5 * time.Minute))
	r.ex.Poke(j.ID)
	time.Sleep(80 * time.Millisecond)
	j, err = LoadJob(ctx, r.st, j.ID)
	if err != nil || j.Steps[0].State != StepIssued {
		t.Fatal("slow boot reported as a failure", err)
	}
	off.Store(int64(9 * time.Minute))
	r.ex.Poke(j.ID)
	r.waitJob(j.ID, JobCompleted)
	if calls(r.world, "ipmi start") != 1 || calls(r.world, "wol start") != 0 {
		t.Fatal(r.world.CallLog())
	}
}
