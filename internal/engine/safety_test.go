// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

func TestFailedIntentNeverSends(t *testing.T) {
	for _, action := range []string{"shutdown", "outlet_off"} {
		t.Run(action, func(t *testing.T) {
			r := proxmoxRig(t)
			ctx := context.Background()
			if _, err := r.st.DB.Exec("CREATE TRIGGER reject_intent BEFORE UPDATE ON job_steps WHEN NEW.state='issuing' AND NEW.action='" + action + "' BEGIN SELECT RAISE(FAIL, 'disk full'); END"); err != nil {
				t.Fatal(err)
			}
			if err := r.st.Put(ctx, store.KindOutlet, "bank", model.Outlet{ID: "bank", Commissioned: true, CutEnabled: true}); err != nil {
				t.Fatal(err)
			}
			r.add(model.System{ID: "host", OutletIDs: []string{"bank"}, Methods: []model.Method{m(model.MIPMI, "observe", "shutdown")}}, &sim.Device{})
			j, err := r.ex.Create(ctx, JobSpec{Kind: "shutdown", Targets: []string{"host"}, Meta: JobMeta{OutletCut: true}})
			if err != nil {
				t.Fatal(err)
			}
			r.waitJob(j.ID, JobBlocked)
			r.ex.Wait()
			if len(r.outlets.calls) > 0 || action == "shutdown" && len(r.world.CallLog()) > 0 {
				t.Fatalf("unrecorded dispatch: %v %v", r.world.CallLog(), r.outlets.calls)
			}
		})
	}
}

func TestAdmissionCoversImplicitGuestsAndUnrelatedJobs(t *testing.T) {
	r := proxmoxRig(t)
	ctx := context.Background()
	submit := func(id string, priority int, dry bool) error {
		_, err := r.ex.Create(ctx, JobSpec{Kind: "shutdown", Targets: []string{id}, Priority: priority, DryRun: dry, NotBefore: time.Now().Add(time.Hour)})
		return err
	}
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if err := submit("vm1", PrioScheduled, false); err == nil {
				admitted.Add(1)
			} else if !errors.Is(err, ErrConflict) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if admitted.Load() != 1 {
		t.Fatal("admitted overlapping jobs", admitted.Load())
	}
	if err := submit("pve1", PrioScheduled, false); !errors.Is(err, ErrConflict) {
		t.Fatal("implicit guest overlap missed", err)
	}
	if err := submit("vm2", PrioManual, false); err != nil {
		t.Fatal(err)
	}
	if err := submit("vm1", PrioOutage, true); err != nil {
		t.Fatal(err)
	}
	jobs, err := ListJobs(ctx, r.st, true, 10)
	if err != nil || len(jobs) != 3 {
		t.Fatal("unrelated or dry-run job superseded live work", jobs, err)
	}
}

type observingGate struct {
	sim.Adapter
	entered, release chan struct{}
	once             sync.Once
}

func (g *observingGate) Observe(ctx context.Context, t adapters.Target) (model.Evidence, error) {
	g.once.Do(func() {
		close(g.entered)
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	})
	return g.Adapter.Observe(ctx, t)
}

func TestInterlockDuringObservation(t *testing.T) {
	for _, action := range []string{"abort", "cancel", "disarm", "skip", "protect"} {
		t.Run(action, func(t *testing.T) {
			r := proxmoxRig(t)
			var armed atomic.Bool
			armed.Store(true)
			r.ex.Armed = armed.Load
			gate := &observingGate{Adapter: sim.Adapter{T: model.MProxmoxGuest, W: r.world}, entered: make(chan struct{}), release: make(chan struct{})}
			r.ex.Reg.Register(gate)
			ctx := context.Background()
			j, err := r.ex.Create(ctx, JobSpec{Kind: "shutdown", Targets: []string{"vm1"}})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-gate.entered:
			case <-time.After(3 * time.Second):
				t.Fatal("no observation")
			}
			switch action {
			case "abort":
				err = r.ex.Abort(ctx, j.ID, "test")
			case "cancel":
				err = r.ex.Cancel(ctx, j.ID, "test", "test")
			case "disarm":
				armed.Store(false)
			case "skip":
				err = r.ex.Skip(ctx, j.ID, 0, "test")
			case "protect":
				sys, e := store.Get[model.System](ctx, r.st, store.KindSystem, "vm1")
				if e != nil {
					t.Fatal(e)
				}
				sys.ControlPlane = true
				err = r.st.Put(ctx, store.KindSystem, sys.ID, sys)
			}
			close(gate.release)
			if err != nil {
				t.Fatal(err)
			}
			r.waitJob(j.ID, JobAborted, JobCancelled, JobBlocked, JobCompleted)
			r.ex.Wait()
			if len(r.world.CallLog()) != 0 {
				t.Fatalf("%s bypassed: %v", action, r.world.CallLog())
			}
		})
	}
}

func TestObservationAgeAndConflict(t *testing.T) {
	now := time.Now()
	ev := model.Evidence{State: model.StateOff, Source: "BMC", Trusted: true, At: now.Add(-2 * time.Minute)}
	o := Combine("host", []model.Evidence{ev}, now)
	if freshOff(o, Config{EvidenceMaxAge: time.Minute}) {
		t.Fatal("stale BMC indication refreshed")
	}
	ev.At = now
	for _, other := range []model.PowerState{model.StateOn, model.StateBooting, model.StateReady} {
		o = Combine("host", []model.Evidence{ev, {State: other, Source: "agent", At: now}}, now)
		if o.Trusted || o.State == model.StateOff {
			t.Fatal("conflict allowed cut", other)
		}
	}
	if (Step{State: StepDoneUnverified}).Succeeded() {
		t.Fatal("unverified shutdown released dependencies")
	}
}

func TestRecoveryRequiresContinuousPositiveMains(t *testing.T) {
	p := model.DefaultOutagePolicy()
	for _, missing := range []PowerInput{{}, {Fresh: true}} {
		s := DomainState{State: OSRecoveryDelay, MainsSince: t0, JobID: "j"}
		s, eff := StepOutage(s, missing, p, t0.Add(10*time.Minute))
		if s.State != OSStale || has(eff, EffStartRecovery) {
			t.Fatal(s, eff)
		}
		s, eff = StepOutage(s, ol(), p, t0.Add(11*time.Minute))
		if s.State != OSRecoveryDelay || has(eff, EffStartRecovery) {
			t.Fatal(s, eff)
		}
		s, eff = StepOutage(s, ol(), p, t0.Add(17*time.Minute))
		if !has(eff, EffStartRecovery) {
			t.Fatal(s, eff)
		}
	}
}

func TestOptInStaleOutageCountdown(t *testing.T) {
	p := model.DefaultOutagePolicy()
	p.StaleIsOutage = true
	s := DomainState{State: OSOnBattery, OBSince: t0}
	for i := 1; i <= 4; i++ {
		var eff []Effect
		s, eff = StepOutage(s, PowerInput{}, p, t0.Add(time.Duration(i)*time.Minute))
		if has(eff, EffStartShutdown) != (i == 3) {
			t.Fatal(i, s, eff)
		}
	}
}

func TestDSTOffsetsAndSkippedMidnight(t *testing.T) {
	for _, c := range []struct {
		zone, date, want string
		minutes          int
	}{
		{"America/New_York", "2026-03-08", "03:30 -0400", 150},
		{"Australia/Sydney", "2027-04-04", "02:30 +1100", 150},
		{"Australia/Lord_Howe", "2026-10-04", "02:45 +1100", 135},
	} {
		loc, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		day, _ := time.Parse(time.DateOnly, c.date)
		if got := LocalInstant(day, c.minutes, loc).Format("15:04 -0700"); got != c.want {
			t.Error(c.zone, got)
		}
	}
	loc, _ := time.LoadLocation("America/Santiago")
	d := time.Date(2026, 9, 6, 12, 0, 0, 0, loc)
	if occ := Occurrences(nightly(), loc, d, d); len(occ) != 2 || occ[0].Date != "2026-09-06" {
		t.Fatal(occ)
	}
}

func TestScheduleSafetyAtDispatch(t *testing.T) {
	for _, action := range []string{"edit", "outage", "warning", "pause"} {
		t.Run(action, func(t *testing.T) {
			loc, _ := time.LoadLocation("Australia/Perth")
			now := time.Date(2026, 12, 17, 22, 50, 0, 0, loc)
			r, s, setNow := schedRig(t, now)
			ctx := context.Background()
			sc := nightly()
			sc.Armed = true
			sc.BlockIfWarningUndelivered = action == "warning"
			if err := r.st.Put(ctx, store.KindSchedule, sc.ID, sc); err != nil {
				t.Fatal(err)
			}
			r.ex.Suppressed = func([]string) bool { return action == "outage" }
			s.Tick(ctx)
			key := OccKey(sc.ID, "2026-12-17", "shutdown")
			at, err := s.Delay(ctx, key, time.Hour, 2*time.Hour, "test")
			if err != nil {
				t.Fatal(err)
			}
			if next, _ := NextShutdown(ctx, r.st, loc, now); next == nil || !next.At.Equal(at) {
				t.Fatal("delay missing from preview", next)
			}
			if action == "edit" {
				sc.Armed = false
				if err := r.st.Put(ctx, store.KindSchedule, sc.ID, sc); err != nil {
					t.Fatal(err)
				}
			}
			if action == "pause" {
				if err := SetOverride(ctx, r.st, OvPause, "all", at.Add(time.Hour).Format(time.RFC3339), "owner"); err != nil {
					t.Fatal(err)
				}
			}
			j, _ := JobByOccurrence(ctx, r.st, key)
			setNow(at)
			r.ex.Poke(j.ID)
			r.waitJob(j.ID, JobBlocked, JobCancelled)
			if len(r.world.CallLog()) != 0 {
				t.Fatal(action, r.world.CallLog())
			}
		})
	}
}
