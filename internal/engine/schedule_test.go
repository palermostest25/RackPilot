// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

func nightly() model.Schedule {
	return model.Schedule{ID: "s1", Name: "nightly", Enabled: true, Days: [7]bool{true, true, true, true, true, true, true}, ShutdownAt: "23:00", StartAt: "07:00", StartEnabled: true, WarningMin: 30, CatchUpMin: 10, Targets: model.Targets{Systems: []string{"vm1"}}}
}

func TestCrossMidnightPairing(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	from := time.Date(2026, 12, 17, 0, 0, 0, 0, perth)
	occ := Occurrences(nightly(), perth, from, from)
	if len(occ) != 2 {
		t.Fatalf("%d occurrences", len(occ))
	}
	if occ[0].Kind != "shutdown" || occ[0].At.Format("2006-01-02 15:04") != "2026-12-17 23:00" {
		t.Fatal(occ[0])
	}
	if occ[1].Kind != "startup" || occ[1].At.Format("2006-01-02 15:04") != "2026-12-18 07:00" || occ[1].Date != "2026-12-17" {
		t.Fatal(occ[1])
	}
	if occ[0].WarnAt.Format("15:04") != "22:30" {
		t.Fatal(occ[0].WarnAt)
	}
	if h := OffHoursPerWeek(nightly()); h != 56 {
		t.Fatalf("off hours %v", h)
	}
}

func TestDSTTransitionsOneOccurrencePerDate(t *testing.T) {
	syd, _ := time.LoadLocation("Australia/Sydney")
	s := nightly()
	s.ShutdownAt, s.StartAt = "02:30", "06:00" // 02:30 does not exist on 2026-10-04 in Sydney
	from := time.Date(2026, 10, 3, 0, 0, 0, 0, syd)
	to := time.Date(2026, 10, 5, 0, 0, 0, 0, syd)
	occ := Occurrences(s, syd, from, to)
	seen := map[string]int{}
	for _, o := range occ {
		seen[o.Key]++
	}
	for k, n := range seen {
		if n != 1 {
			t.Fatalf("%s appears %d times", k, n)
		}
	}
	if len(seen) != 6 {
		t.Fatalf("expected 3 dates × 2 kinds, got %d", len(seen))
	}
	// Ambiguous hour (fall back, 2027-04-04 02:30 occurs twice): still one occurrence.
	from = time.Date(2027, 4, 4, 0, 0, 0, 0, syd)
	occ = Occurrences(s, syd, from, from)
	if len(occ) != 2 {
		t.Fatal(len(occ))
	}
}

func TestTimezoneChangeAndExceptions(t *testing.T) {
	s := nightly()
	s.Exceptions = []string{"2026-12-25"}
	perth, _ := time.LoadLocation("Australia/Perth")
	occ := Occurrences(s, perth, time.Date(2026, 12, 25, 0, 0, 0, 0, perth), time.Date(2026, 12, 25, 0, 0, 0, 0, perth))
	if occ[0].Skipped != "exception date" {
		t.Fatal(occ[0])
	}
	s.Timezone = "Europe/London"
	occ = Occurrences(s, perth, time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC), time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))
	if occ[0].At.UTC().Hour() != 23 {
		t.Fatalf("schedule timezone override ignored: %v", occ[0].At.UTC())
	}
	// Weekday filter: weekend only.
	s = nightly()
	s.Days = [7]bool{true, false, false, false, false, false, true}
	occ = Occurrences(s, perth, time.Date(2026, 12, 14, 0, 0, 0, 0, perth), time.Date(2026, 12, 20, 0, 0, 0, 0, perth))
	if len(occ) != 4 {
		t.Fatalf("weekend filter: %d", len(occ))
	}
}

func schedRig(t *testing.T, now time.Time) (*rig, *Scheduler, func(time.Time)) {
	var clock atomic.Value
	clock.Store(now)
	r := proxmoxRig(t)
	r.armed = true
	perth, _ := time.LoadLocation("Australia/Perth")
	sc := nightly()
	sc.Armed = true
	if err := r.st.Put(context.Background(), store.KindSchedule, sc.ID, sc); err != nil {
		t.Fatal(err)
	}
	r.ex.Now = func() time.Time { return clock.Load().(time.Time) }
	s := &Scheduler{St: r.st, Ex: r.ex, Bus: r.ex.Bus, Loc: func() *time.Location { return perth }, CatchUp: func() time.Duration { return 10 * time.Minute }, Now: func() time.Time { return clock.Load().(time.Time) }}
	return r, s, func(at time.Time) { clock.Store(at) }
}

func TestSchedulerWarningSkipAndNoDuplicates(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 22, 35, 0, 0, perth)
	r, s, setNow := schedRig(t, now)
	ctx := context.Background()
	s.Tick(ctx)
	s.Tick(ctx) // idempotent
	key := OccKey("s1", "2026-12-17", "shutdown")
	j, _ := JobByOccurrence(ctx, r.st, key)
	if j == nil || j.State != JobPending {
		t.Fatalf("expected pending job in warning period: %+v", j)
	}
	jobs, _ := ListJobs(ctx, r.st, false, 10)
	if len(jobs) != 1 {
		t.Fatalf("duplicate jobs: %d", len(jobs))
	}
	if err := s.Skip(ctx, key, "phone"); err != nil {
		t.Fatal(err)
	}
	j, _ = JobByOccurrence(ctx, r.st, key)
	if j.State != JobCancelled {
		t.Fatal(j.State)
	}
	setNow(now.Add(30 * time.Minute))
	s.Tick(ctx)
	if n := len(r.world.CallLog()); n != 0 {
		t.Fatalf("skipped occurrence ran: %v", r.world.CallLog())
	}
}

func TestSchedulerDelayAndMaxDelay(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 22, 40, 0, 0, perth)
	r, s, _ := schedRig(t, now)
	ctx := context.Background()
	s.Tick(ctx)
	key := OccKey("s1", "2026-12-17", "shutdown")
	nb, err := s.Delay(ctx, key, 2*time.Hour, 3*time.Hour, "phone")
	if err != nil {
		t.Fatal(err)
	}
	if nb.In(perth).Format("15:04") != "01:00" {
		t.Fatal(nb)
	}
	if _, err := s.Delay(ctx, key, 2*time.Hour, 3*time.Hour, "phone"); err == nil {
		t.Fatal("max delay not enforced")
	}
	_ = r
}

func TestSchedulerMissedOutsideCatchUp(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 23, 30, 0, 0, perth) // 30 min late, window 10
	r, s, _ := schedRig(t, now)
	ctx := context.Background()
	s.Tick(ctx)
	if j, _ := JobByOccurrence(ctx, r.st, OccKey("s1", "2026-12-17", "shutdown")); j != nil {
		t.Fatal("late shutdown created after catch-up window")
	}
	if _, ok := GetOverride(ctx, r.st, OvMissed, OccKey("s1", "2026-12-17", "shutdown")); !ok {
		t.Fatal("missed not recorded")
	}
}

func TestSchedulerIgnoresOccurrencesBeforeActiveSince(t *testing.T) {
	for _, minute := range []int{7, 30} {
		perth, _ := time.LoadLocation("Australia/Perth")
		now := time.Date(2026, 12, 17, 23, minute, 0, 0, perth)
		r, s, _ := schedRig(t, now)
		ctx := context.Background()
		sc, _ := store.Get[model.Schedule](ctx, r.st, store.KindSchedule, "s1")
		since := now.Add(-5 * time.Minute) // created after the 23:00 occurrence
		sc.ActiveSince = &since
		if err := r.st.Put(ctx, store.KindSchedule, sc.ID, sc); err != nil {
			t.Fatal(err)
		}
		s.Tick(ctx)
		key := OccKey("s1", "2026-12-17", "shutdown")
		if j, _ := JobByOccurrence(ctx, r.st, key); j != nil {
			t.Fatal("job created for occurrence before schedule existed")
		}
		if _, ok := GetOverride(ctx, r.st, OvMissed, key); ok {
			t.Fatal("occurrence before schedule existed reported as missed")
		}
	}

}
func TestSchedulerStartupRestoresOnlyWhatItStopped(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 22, 59, 59, 0, perth)
	r, s, setNow := schedRig(t, now)
	// vm2 was already off before the schedule: must not be started in the morning.
	r.world.Mutate("vm2", func(d *sim.Device) { d.State = model.StateOff })
	sc := nightly()
	sc.Armed = true
	sc.Targets = model.Targets{Systems: []string{"vm1", "vm2"}}
	_ = r.st.Put(context.Background(), store.KindSchedule, sc.ID, sc)
	ctx := context.Background()
	inv, _ := LoadInventory(ctx, r.st)
	for _, id := range []string{"vm1", "vm2", "pve1"} {
		r.ex.Obs.Observe(ctx, inv, inv.Systems[id])
	}
	s.Tick(ctx)
	key := OccKey("s1", "2026-12-17", "shutdown")
	j, _ := JobByOccurrence(ctx, r.st, key)
	if j == nil {
		t.Fatal("no job")
	}
	setNow(now.Add(2 * time.Second))
	r.ex.Poke(j.ID)
	r.waitJob(j.ID, JobCompleted)
	setNow(time.Date(2026, 12, 18, 7, 0, 30, 0, perth))
	s.Tick(ctx)
	up, _ := JobByOccurrence(ctx, r.st, OccKey("s1", "2026-12-17", "startup"))
	if up == nil {
		t.Fatal("no startup job")
	}
	// The guest only gets a start request after Proxmox had its grace period.
	stop := make(chan struct{})
	go func() {
		at := time.Date(2026, 12, 18, 7, 0, 30, 0, perth)
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				at = at.Add(time.Second)
				setNow(at)
			}
		}
	}()
	up = r.waitJob(up.ID, JobCompleted, JobFailed, JobBlocked)
	close(stop)
	for _, st := range up.Steps {
		if st.SystemID == "vm2" {
			t.Fatal("vm2 was off before the shutdown and must stay off")
		}
	}
	if d, _ := r.world.Get("vm1"); d.State != model.StateOn {
		t.Fatalf("vm1 not restored: %s", d.State)
	}
}
