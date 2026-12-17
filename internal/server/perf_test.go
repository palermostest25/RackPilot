// SPDX-License-Identifier: Apache-2.0
package server

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
)

// TestFleetPerformance is opt-in: RACKPILOT_PERF=60 go test -run FleetPerformance -v ./internal/server/
// It simulates 10 physical hosts, 50 guests and 2 UPS power domains with fake
// adapters (no network, no hardware) and reports CPU, heap and RSS.
func TestFleetPerformance(t *testing.T) {
	secs, _ := strconv.Atoi(os.Getenv("RACKPILOT_PERF"))
	if secs <= 0 {
		t.Skip("set RACKPILOT_PERF=<seconds> to run")
	}
	b := rig(t, true)
	ctx := context.Background()
	put := func(kind, id string, v any) {
		if err := b.a.st.Put(ctx, kind, id, v); err != nil {
			t.Fatal(err)
		}
	}
	for d := 0; d < 2; d++ {
		src := fmt.Sprintf("ups%d", d)
		put("nut_source", src, model.NUTSource{ID: src, Name: src, Host: "ups.example.invalid", Port: 3493, UPS: []string{"ups"}, PollSec: 5})
		put("domain", "dom"+src, model.Domain{ID: "dom" + src, Name: "Domain " + src, UPS: []model.UPSRef{{SourceID: src, UPS: "ups"}}, Policy: model.DefaultOutagePolicy(), PolicyOwner: "coexist"})
	}
	var ids []string
	for h := 0; h < 10; h++ {
		id := fmt.Sprintf("host%d", h)
		s := model.System{ID: id, Name: id, Kind: model.KindProxmoxNode, DomainID: fmt.Sprintf("domups%d", h%2), WattsOn: 120, WattsStandby: 5}
		s.Defaults()
		s.Methods = []model.Method{{Type: model.MRedfish, Roles: []string{"observe", "shutdown", "start"}, Commissioned: true}}
		put("system", id, s)
		b.a.world.Add(id, &sim.Device{ShutdownDelay: 50 * time.Millisecond, StartDelay: 50 * time.Millisecond})
		ids = append(ids, id)
		for g := 0; g < 5; g++ {
			gid := fmt.Sprintf("%s-g%d", id, g)
			gs := model.System{ID: gid, Name: gid, Kind: model.KindGuest, ParentID: id, GuestType: "qemu", VMID: 1000 + h*10 + g, DomainID: s.DomainID}
			gs.Defaults()
			gs.Methods = []model.Method{{Type: model.MProxmoxGuest, Roles: []string{"observe", "shutdown", "start"}, Commissioned: true}}
			put("system", gid, gs)
			b.a.world.Add(gid, &sim.Device{Parent: id, ShutdownDelay: 20 * time.Millisecond, StartDelay: 20 * time.Millisecond})
			ids = append(ids, gid)
		}
	}
	inv, err := engine.LoadInventory(ctx, b.a.st)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	plan, err := engine.BuildShutdownPlan(inv, ids, engine.PlanOptions{Kind: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("shutdown plan for %d systems: %d steps in %v", len(ids), len(plan.Steps), time.Since(start))

	var r0, r1 syscall.Rusage
	time.Sleep(5 * time.Second) // settle: first observation sweep
	syscall.Getrusage(syscall.RUSAGE_SELF, &r0)
	time.Sleep(time.Duration(secs) * time.Second)
	syscall.Getrusage(syscall.RUSAGE_SELF, &r1)
	cpu := time.Duration(r1.Utime.Nano()+r1.Stime.Nano()-r0.Utime.Nano()-r0.Stime.Nano()) * time.Nanosecond
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	status, _ := os.ReadFile("/proc/self/status")
	rss := ""
	for _, l := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(l, "VmRSS") || strings.HasPrefix(l, "VmHWM") {
			rss += strings.Join(strings.Fields(l), " ") + "; "
		}
	}
	t.Logf("idle window %ds: CPU %v (%.3f%% of one core), heap %.1f MiB, goroutines %d, %s(test binary)",
		secs, cpu, 100*cpu.Seconds()/float64(secs), float64(m.HeapAlloc)/(1<<20), runtime.NumGoroutine(), rss)
	if len(b.a.world.CallLog()) != 0 {
		t.Fatal("idle fleet issued power commands")
	}
}
