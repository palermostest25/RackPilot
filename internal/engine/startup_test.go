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
