// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

type meteredOutlets struct {
	*fakeOutlets
	watts float64
}

func (m *meteredOutlets) PowerW(context.Context, model.Outlet) (float64, error) { return m.watts, nil }

// skew lets a test jump the executor clock forward.
func skew(r *rig) *atomic.Int64 {
	var off atomic.Int64
	r.ex.Now = func() time.Time { return time.Now().Add(time.Duration(off.Load())) }
	return &off
}

func graceRig(t *testing.T, grace int, standby float64) (*rig, *Job) {
	r := newRig(t)
	r.armed = true
	ctx := context.Background()
	_ = r.st.Put(ctx, store.KindOutlet, "p1", model.Outlet{ID: "p1", Name: "strip", Source: "tapo", Host: "192.0.2.50", DeviceID: "D1", CutEnabled: true, Commissioned: true, UnverifiedGraceMin: grace, StandbyMaxW: standby})
	// Two loads with no BMC: they can only finish done_unverified.
	r.add(model.System{ID: "nas", Name: "nas", Kind: model.KindNAS, OutletIDs: []string{"p1"}, Methods: []model.Method{m(model.MAgent, "observe", "shutdown")}}, &sim.Device{ShutdownDelay: 5 * time.Millisecond})
	r.add(model.System{ID: "pve", Name: "pve", Kind: model.KindServer, OutletIDs: []string{"p1"}, Methods: []model.Method{m(model.MAgent, "observe", "shutdown")}}, &sim.Device{ShutdownDelay: 5 * time.Millisecond})
	return r, nil
}

func TestGraceCutsAfterLoadsGoSilent(t *testing.T) {
	r, _ := graceRig(t, 10, 0)
	off := skew(r)
	ctx := context.Background()
	j, err := r.ex.Create(ctx, JobSpec{Kind: "shutdown", Targets: []string{"nas", "pve"}, Reason: "night", Priority: PrioManual, RequestedBy: "t", Meta: JobMeta{OutletCut: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stepFor(j, "p1").Name, "strip") {
		t.Fatal("plan has no outlet step")
	}
	// Wait until both loads finished unverified and the outlet is waiting.
	deadline := time.Now().Add(5 * time.Second)
	for {
		jj, _ := LoadJob(ctx, r.st, j.ID)
		if s := stepFor(jj, "p1"); s.State == StepPending && strings.Contains(s.LastError, "waiting 10 min") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("outlet never entered the grace wait: %+v", jj.Steps)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(r.outlets.calls) != 0 {
		t.Fatalf("cut before the grace period: %v", r.outlets.calls)
	}
	off.Store(int64(11 * time.Minute))
	// Clear the backoff so the next tick re-evaluates under the new clock.
	jj, _ := LoadJob(ctx, r.st, j.ID)
	s := stepFor(jj, "p1")
	s.Deadline = time.Time{}
	_ = SaveStep(ctx, r.st, s)
	r.ex.Poke(j.ID)
	jj = r.waitJob(j.ID, JobCompleted, JobBlocked)
	if s := stepFor(jj, "p1"); s.State != StepDone {
		t.Fatalf("outlet: %s %s", s.State, s.LastError)
	}
	if len(r.outlets.calls) != 1 || r.outlets.calls[0] != "off p1" {
		t.Fatalf("calls %v", r.outlets.calls)
	}
}

func TestGraceZeroKeepsStrictRule(t *testing.T) {
	r, _ := graceRig(t, 0, 0)
	ctx := context.Background()
	j, _ := r.ex.Create(ctx, JobSpec{Kind: "shutdown", Targets: []string{"nas", "pve"}, Reason: "t", Priority: PrioManual, RequestedBy: "t", Meta: JobMeta{OutletCut: true}})
	j = r.waitJob(j.ID, JobBlocked, JobCompleted)
	if s := stepFor(j, "p1"); s.State != StepBlocked || len(r.outlets.calls) != 0 {
		t.Fatalf("strict outlet must not be cut: %s %v", s.State, r.outlets.calls)
	}
}

func TestGraceRefusesWhileLoadAnswersOrDrawsPower(t *testing.T) {
	r, _ := graceRig(t, 1, 15)
	mo := &meteredOutlets{fakeOutlets: r.outlets, watts: 120}
	r.ex.Outlets = mo
	off := skew(r)
	off.Store(int64(2 * time.Minute)) // grace already elapsed whenever loads go silent
	ctx := context.Background()
	j, _ := r.ex.Create(ctx, JobSpec{Kind: "shutdown", Targets: []string{"nas", "pve"}, Reason: "t", Priority: PrioManual, RequestedBy: "t", Meta: JobMeta{OutletCut: true}})
	j = r.waitJob(j.ID, JobBlocked, JobCompleted)
	s := stepFor(j, "p1")
	if s.State != StepBlocked || !strings.Contains(s.LastError, "still draws 120.0 W") || len(r.outlets.calls) != 0 {
		t.Fatalf("plug drawing power must not be cut: %s %q %v", s.State, s.LastError, r.outlets.calls)
	}
}

func TestGraceDryRunSimulatesCut(t *testing.T) {
	r, _ := graceRig(t, 10, 0)
	r.armed = false
	ctx := context.Background()
	j, _ := r.ex.Create(ctx, JobSpec{Kind: "shutdown", Targets: []string{"nas", "pve"}, Reason: "t", Priority: PrioManual, RequestedBy: "t", DryRun: true, Meta: JobMeta{OutletCut: true}})
	j = r.waitJob(j.ID, JobCompleted, JobBlocked)
	if s := stepFor(j, "p1"); s.State != StepSimulated || len(r.outlets.calls) != 0 {
		t.Fatalf("dry run: %s %q %v", s.State, s.LastError, r.outlets.calls)
	}
}
