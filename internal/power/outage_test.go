// SPDX-License-Identifier: Apache-2.0
package power

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/nut"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/settings"
	"github.com/palermostest25/RackPilot/internal/store"
)

type rig struct {
	s     *Service
	st    *store.Store
	world *sim.World
	armed bool
}

func newRig(t *testing.T, armedDomain bool) *rig {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := store.InitDataDir(dir); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, dir, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	key, err := secrets.LoadOrCreateKey(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	v, err := secrets.New(st, key)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := settings.New(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	bus := events.New(st)
	world := sim.NewWorld()
	reg := adapters.NewRegistry()
	sim.Register(reg, world)
	ex := engine.NewExecutor(st, bus, reg, &engine.Observer{Reg: reg, Timeout: time.Second})
	r := &rig{st: st, world: world}
	ex.Armed = func() bool { return r.armed }
	ex.Cfg = func() engine.Config {
		return engine.Config{PollInterval: 50 * time.Millisecond, EvidenceMaxAge: time.Minute, ReadinessTimeout: time.Minute, MaxParallel: 4, ContinueIndependent: true}
	}
	r.s = New(st, v, bus, cfg, ex, false)
	ex.Outlets = r.s
	p := model.DefaultOutagePolicy()
	p.DebounceSec, p.GraceSec, p.StaleAfterSec = 10, 20, 30
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.Put(ctx, store.KindDomain, "rack", model.Domain{ID: "rack", Name: "Rack", UPS: []model.UPSRef{{SourceID: "src", UPS: "ups"}}, Policy: p, PolicyOwner: "coexist", OutageArmed: armedDomain}))
	sys := model.System{ID: "vm", Name: "VM", Kind: model.KindGuest, DomainID: "rack", Methods: []model.Method{{Type: model.MDemo, Roles: []string{"observe", "shutdown", "start"}, Commissioned: true}}}
	sys.Defaults()
	must(st.Put(ctx, store.KindSystem, sys.ID, sys))
	world.Add("vm", &sim.Device{ShutdownDelay: 10 * time.Millisecond, StartDelay: 10 * time.Millisecond})
	return r
}

func (r *rig) feed(status string, charge float64, at time.Time) {
	vars := map[string]string{"ups.status": status, "battery.charge": "100", "battery.runtime": "3600"}
	snap := nut.Decode("src", "ups", vars, nil, nil, at)
	snap.Charge = nut.Num{V: charge, Valid: true}
	r.s.mu.Lock()
	r.s.readings["src/ups"] = snap
	r.s.mu.Unlock()
}

func (r *rig) state() string {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	return r.s.states["rack"].State
}

func events_(t *testing.T, st *store.Store, category string) int {
	t.Helper()
	var n int
	if err := st.DB.QueryRow("SELECT COUNT(*) FROM audit WHERE category=?", category).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestStartupGraceAvoidsSpuriousStaleAlarm(t *testing.T) {
	r := newRig(t, false)
	ctx := context.Background()
	if err := r.s.advance(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := events_(t, r.st, "ups.stale"); n != 0 {
		t.Fatalf("stale alarm raised before the first poll: %d", n)
	}
	if !r.s.Suppressed("rack") {
		t.Fatal("schedules must stay suppressed until telemetry is fresh")
	}
	r.feed("OL", 100, time.Now())
	if err := r.s.advance(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if r.state() != engine.OSOnline || r.s.Suppressed("rack") {
		t.Fatalf("state %s suppressed %v", r.state(), r.s.Suppressed("rack"))
	}
	r.s.started = time.Now().Add(-time.Hour)
	r.s.mu.Lock()
	delete(r.s.readings, "src/ups")
	r.s.mu.Unlock()
	if err := r.s.advance(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if r.state() != engine.OSStale || events_(t, r.st, "ups.stale") != 1 {
		t.Fatalf("lost telemetry after warm-up must alarm: %s", r.state())
	}
}

func TestOutageMonitorOnlyNeverIssuesCommands(t *testing.T) {
	r := newRig(t, false) // domain not armed
	ctx := context.Background()
	now := time.Now()
	r.feed("OL", 100, now)
	_ = r.s.advance(ctx, now)
	for i := 1; i <= 60; i++ {
		at := now.Add(time.Duration(i) * time.Second)
		r.feed("OB DISCHRG", 90, at)
		if err := r.s.advance(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if log := r.world.CallLog(); len(log) != 0 {
		t.Fatalf("unarmed domain issued %v", log)
	}
}

func TestArmedOutageShutsDownAfterDebounceAndGrace(t *testing.T) {
	r := newRig(t, true)
	r.armed = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.s.ex.Start(ctx, time.Minute); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); r.s.ex.Stop(); r.s.ex.Wait() }()
	now := time.Now()
	r.feed("OL", 100, now)
	_ = r.s.advance(ctx, now)
	// A short blip inside the debounce window does nothing.
	for i := 1; i <= 5; i++ {
		at := now.Add(time.Duration(i) * time.Second)
		r.feed("OB", 99, at)
		_ = r.s.advance(ctx, at)
	}
	now = now.Add(6 * time.Second)
	r.feed("OL", 99, now)
	_ = r.s.advance(ctx, now)
	if st := r.state(); st != engine.OSOnline {
		t.Fatalf("blip changed state to %s", st)
	}
	// A sustained outage triggers after debounce + grace.
	start := now
	for i := 1; i <= 40; i++ {
		at := start.Add(time.Duration(i) * time.Second)
		r.feed("OB DISCHRG", 95, at)
		if err := r.s.advance(ctx, at); err != nil {
			t.Fatal(err)
		}
		if i < 29 && len(r.world.CallLog()) != 0 {
			t.Fatalf("acted after %ds, before debounce+grace", i)
		}
	}
	for i := 0; i < 100 && len(r.world.CallLog()) == 0; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	log := r.world.CallLog()
	if len(log) != 1 {
		t.Fatalf("calls %v state %s", log, r.state())
	}
}

// upsd usually listens on IPv4 only while "localhost" often resolves to ::1
// first. A local source must use the IPv4 loopback whenever one exists.
func TestLocalhostSourcePrefersIPv4(t *testing.T) {
	ips, err := net.DefaultResolver.LookupIP(context.Background(), "ip4", "localhost")
	if err != nil || len(ips) == 0 {
		t.Skip("localhost has no IPv4 address here")
	}
	c, err := endpoint(context.Background(), model.NUTSource{Host: "localhost", Port: 3493})
	if err != nil {
		t.Fatal(err)
	}
	if host, _, _ := net.SplitHostPort(c.Addr); net.ParseIP(host).To4() == nil {
		t.Fatalf("localhost resolved to %s, want an IPv4 loopback", c.Addr)
	}
}

func TestScheduleInterlockBetweenEvaluations(t *testing.T) {
	r := newRig(t, false)
	ctx := context.Background()
	if !r.s.Suppressed("rack") {
		t.Fatal("schedule admitted before domain evaluation")
	}
	r.feed("OL", 100, time.Now())
	if err := r.s.advance(ctx, time.Now()); err != nil || r.s.Suppressed("rack") {
		t.Fatalf("healthy domain blocked: %v", err)
	}
	r.feed("OB", 98, time.Now())
	if !r.s.Suppressed("rack") {
		t.Fatal("new on-battery poll ignored between evaluations")
	}
	r.feed("OL", 100, time.Now().Add(-time.Minute))
	if !r.s.Suppressed("rack") {
		t.Fatal("expired mains reading permitted schedule")
	}
	r.s.invalidate("src")
	if !r.s.Suppressed("rack") {
		t.Fatal("invalidated source permitted schedule")
	}
}

func TestPartialPollFailureKeepsHealthyUPSOnSchedule(t *testing.T) {
	r := newRig(t, false)
	src := model.NUTSource{ID: "src", UPS: []string{"ups", "missing"}}
	now := time.Now()
	poll := result{source: src, readings: []nut.Snapshot{
		nut.Decode("src", "ups", map[string]string{"ups.status": "OB"}, nil, nil, now),
		{Error: "unavailable"},
	}}
	if r.s.accept(t.Context(), poll) {
		t.Fatal("one failed UPS triggered backoff for a healthy UPS on battery")
	}
	if !r.s.readings["src/ups"].Status.OnBattery || !r.s.readings["src/missing"].Stale {
		t.Fatal("mixed poll statuses lost")
	}
	if !r.s.accept(t.Context(), result{source: src}) || !r.s.readings["src/ups"].Stale {
		t.Fatal("fully disconnected source should back off and mark old data stale")
	}
}

func TestInterruptedShutdownRecoversOriginalSnapshot(t *testing.T) {
	r := newRig(t, true)
	r.armed = true
	ctx := t.Context()
	now := time.Now()
	d := mustInv(t, r).Domains["rack"]
	intent := journal{DomainState: engine.DomainState{DomainID: "rack", State: engine.OSPrepare, OBSince: now, Since: now}, Live: true, Pending: engine.EffStartShutdown}
	if err := r.s.persist(ctx, d, intent, now); err != nil {
		t.Fatal(err)
	}
	intent.Snapshot = map[string]model.PowerState{"vm": model.StateOn}
	job, err := r.s.issue(ctx, d, &intent, engine.Effect{Kind: engine.EffStartShutdown})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate restart after admission and before linking the job to the journal.
	clear(r.s.journals)
	r.feed("OB", 90, now)
	if err := r.s.advance(ctx, now); err != nil {
		t.Fatal(err)
	}
	got := r.s.journals["rack"]
	if got.Pending != "" || got.JobID != job.ID || got.Snapshot["vm"] != model.StateOn {
		t.Fatalf("lost original job or pre-outage state: %+v", got)
	}
	if jobs, err := engine.ListJobs(ctx, r.st, false, 10); err != nil || len(jobs) != 1 {
		t.Fatalf("expected exactly one job after restart, got %d: %v", len(jobs), err)
	}
}
