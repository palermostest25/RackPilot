// SPDX-License-Identifier: Apache-2.0

package climate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/tapo"
	"github.com/palermostest25/RackPilot/internal/adapters/tapo/tapofake"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/store"
)

func TestMain(m *testing.M) {
	netx.BlockLoopback.Store(false)
	m.Run()
}

type fakeElitech struct {
	mu          sync.Mutex
	temp        float64
	observedAt  time.Time
	intervalSec int
	ok          bool
	errMsg      string
	status      int
	srv         *httptest.Server
}

func newFakeElitech(temp float64, obs time.Time) *fakeElitech {
	f := &fakeElitech{temp: temp, observedAt: obs, intervalSec: 900, ok: true, status: 200}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.status != 200 {
			w.WriteHeader(f.status)
			return
		}
		doc := map[string]any{
			"model":       "RC-5",
			"intervalSec": f.intervalSec,
			"temperature": f.temp,
			"observedAt":  f.observedAt.UTC().Format(time.RFC3339Nano),
			"ok":          f.ok,
		}
		if f.errMsg != "" {
			doc["error"] = f.errMsg
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)
	}))
	return f
}

func (f *fakeElitech) set(temp float64, obs time.Time, ok bool) {
	f.mu.Lock()
	f.temp, f.observedAt, f.ok = temp, obs, ok
	f.mu.Unlock()
}

func (f *fakeElitech) Close() { f.srv.Close() }

func newEnv(t *testing.T, plugOn bool, tempC float64) (*Service, *store.Store, *secrets.Vault, *tapofake.Device, *fakeElitech, *time.Time, *bool) {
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
	t.Cleanup(func() { _ = st.Close() })
	key, err := secrets.LoadOrCreateKey(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	v, err := secrets.New(st, key)
	if err != nil {
		t.Fatal(err)
	}
	bus := events.New(st)
	plug := tapofake.New("owner@example.invalid", "secret-pass", plugOn)
	plug.SetPowerMW(212400) // 212.4 W
	t.Cleanup(plug.Close)

	clock := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	sensor := newFakeElitech(tempC, clock.Add(-2*time.Minute))
	t.Cleanup(sensor.Close)

	armed := true
	svc := New(st, v, bus, func() bool { return armed }, false)
	svc.now = func() time.Time { return clock }

	d := Device{
		ID:             "coolzy",
		Name:           "Coolzy",
		Host:           plug.Addr(),
		TempURL:        sensor.srv.URL + "/",
		OnAboveC:       32,
		OffAtOrBelowC:  30,
		MinOnSec:       4 * 3600,
		MinOffSec:      10 * 60,
		ManualPauseSec: 4 * 3600,
		TempStaleSec:   2100,
		LowDrawW:       10,
		LowDrawMin:     3,
		AutoArmed:      true,
	}
	if _, err := svc.Save(t.Context(), d, "owner@example.invalid", "secret-pass", "ARM", "owner"); err != nil {
		t.Fatal(err)
	}
	return svc, st, v, plug, sensor, &clock, &armed
}

func TestAutoRuleLifecycleAndRestartPersistence(t *testing.T) {
	svc, st, v, plug, sensor, clock, _ := newEnv(t, false, 30.5)
	ctx := t.Context()

	// 1. At 30.5 °C (below 32 °C): stays OFF.
	svc.PollOnce(ctx)
	snaps := svc.Snapshots(ctx)
	if len(snaps) != 1 || snaps[0].On == nil || *snaps[0].On || !snaps[0].Reachable || snaps[0].Health != "ok" {
		t.Fatalf("expected off/ok, got %+v", snaps)
	}

	// 2. Temp rises to 32.4 °C (above 32 °C): turns ON and starts 4 h min run.
	*clock = clock.Add(5 * time.Minute)
	sensor.set(32.4, clock.Add(-1*time.Minute), true)
	svc.PollOnce(ctx)
	if !plug.On() {
		t.Fatal("expected plug to turn ON above 32 °C")
	}
	snaps = svc.Snapshots(ctx)
	if snaps[0].On == nil || !*snaps[0].On || snaps[0].OnSince == nil || snaps[0].MinOnUntil == nil {
		t.Fatalf("expected on with timers, got %+v", snaps[0])
	}
	origOnSince := *snaps[0].OnSince
	origMinUntil := *snaps[0].MinOnUntil

	// 3. Simulate controller restart 2 hours later while temp drops to 28 °C:
	//    Must preserve on_since / min_on_until and stay ON inside the 4 h window!
	*clock = clock.Add(2 * time.Hour)
	sensor.set(28.0, clock.Add(-1*time.Minute), true)
	svc2 := New(st, v, events.New(st), func() bool { return true }, false)
	svc2.now = func() time.Time { return *clock }
	svc2.PollOnce(ctx)
	if !plug.On() {
		t.Fatal("plug turned OFF before 4 h minimum run after restart")
	}
	s2 := svc2.Snapshots(ctx)[0]
	if s2.OnSince == nil || !s2.OnSince.Equal(origOnSince) || s2.MinOnUntil == nil || !s2.MinOnUntil.Equal(origMinUntil) {
		t.Fatalf("restart reset timers: got on=%v until=%v want on=%v until=%v", s2.OnSince, s2.MinOnUntil, origOnSince, origMinUntil)
	}

	// 4. After 4 hours total, temp is 31.0 °C (still above 30 °C): must stay ON indefinitely.
	*clock = origMinUntil.Add(15 * time.Minute)
	sensor.set(31.0, clock.Add(-1*time.Minute), true)
	svc2.PollOnce(ctx)
	if !plug.On() {
		t.Fatal("plug turned OFF at 31 °C when off threshold is 30 °C")
	}

	// 5. Temp drops to 30.0 °C after min run: turns OFF and sets 10 min compressor cooldown.
	*clock = clock.Add(30 * time.Minute)
	sensor.set(30.0, clock.Add(-1*time.Minute), true)
	svc2.PollOnce(ctx)
	if plug.On() {
		t.Fatal("expected plug to turn OFF at 30.0 °C after 4 h minimum run")
	}

	// 6. 3 minutes later temp spikes back to 33.5 °C: compressor cooldown (10 min) holds OFF.
	*clock = clock.Add(3 * time.Minute)
	sensor.set(33.5, clock.Add(-30*time.Second), true)
	svc2.PollOnce(ctx)
	if plug.On() {
		t.Fatal("compressor cooldown failed to hold plug OFF")
	}
	if !strings.Contains(svc2.Snapshots(ctx)[0].Reason, "cooldown") {
		t.Fatalf("expected cooldown reason, got %q", svc2.Snapshots(ctx)[0].Reason)
	}

	// 7. After 10 min cooldown passes, temp still 33.5 °C: turns back ON.
	*clock = clock.Add(8 * time.Minute)
	sensor.set(33.5, clock.Add(-30*time.Second), true)
	svc2.PollOnce(ctx)
	if !plug.On() {
		t.Fatal("expected plug to turn ON after compressor cooldown elapsed")
	}
}

func TestStaleTemperatureNeverSwitches(t *testing.T) {
	svc, _, _, plug, sensor, clock, _ := newEnv(t, false, 30.5)
	ctx := t.Context()

	// Make observedAt 45 minutes old (> 35 min stale window) even though HTTP returns 200 OK.
	sensor.set(34.0, clock.Add(-45*time.Minute), true)
	svc.PollOnce(ctx)
	if plug.On() {
		t.Fatal("stale temperature caused plug to switch ON")
	}
	snap := svc.Snapshots(ctx)[0]
	if snap.Health != "warning" || !snap.TemperatureStale || !strings.Contains(snap.Reason, "stale") {
		t.Fatalf("expected stale warning, got health=%q stale=%v reason=%q", snap.Health, snap.TemperatureStale, snap.Reason)
	}
}

func TestUnreachablePlugReportsNullOnAndOldSampledAt(t *testing.T) {
	svc, _, _, plug, _, clock, _ := newEnv(t, true, 31.0)
	ctx := t.Context()

	svc.PollOnce(ctx)
	first := svc.Snapshots(ctx)[0]
	if !first.Reachable || first.On == nil || !*first.On || first.SampledAt == nil {
		t.Fatalf("expected initial reachable on, got %+v", first)
	}
	firstSample := *first.SampledAt

	// Shut down plug server to simulate network loss.
	plug.Close()
	*clock = clock.Add(5 * time.Minute)
	svc.PollOnce(ctx)

	after := svc.Snapshots(ctx)[0]
	if after.Reachable || after.On != nil || after.PowerW != nil || after.Health != "critical" {
		t.Fatalf("expected unreachable/null on/critical, got %+v", after)
	}
	if after.SampledAt == nil || !after.SampledAt.Equal(firstSample) {
		t.Fatalf("expected old sampled_at %v, got %v", firstSample, after.SampledAt)
	}
}

func TestManualCommandsAndIdempotency(t *testing.T) {
	svc, _, _, plug, sensor, clock, _ := newEnv(t, false, 33.5)
	ctx := t.Context()

	// Manual ON turns plug on and starts 4 h run.
	snap, err := svc.Command(ctx, "coolzy", "on", "owner")
	if err != nil || !plug.On() || snap.On == nil || !*snap.On || snap.Mode != "on" || snap.MinOnUntil == nil {
		t.Fatalf("manual on failed: %+v err=%v", snap, err)
	}
	origOnSince := *snap.OnSince

	// Repeating manual ON 10 min later is harmless and does not reset on_since.
	*clock = clock.Add(10 * time.Minute)
	sensor.set(33.5, clock.Add(-1*time.Minute), true)
	snap2, err := svc.Command(ctx, "coolzy", "on", "owner")
	if err != nil || snap2.OnSince == nil || !snap2.OnSince.Equal(origOnSince) {
		t.Fatalf("repeated manual on reset on_since: %+v err=%v", snap2, err)
	}

	// Manual OFF works immediately even inside the 4 h minimum run and pauses auto for 4 h.
	snapOff, err := svc.Command(ctx, "coolzy", "off", "owner")
	if err != nil || plug.On() || snapOff.On == nil || *snapOff.On || snapOff.Mode != "off" || snapOff.AutoPausedUntil == nil {
		t.Fatalf("manual off failed: %+v err=%v", snapOff, err)
	}

	// Polling while paused at 33.5 °C must NOT turn it back on.
	*clock = clock.Add(30 * time.Minute)
	sensor.set(33.5, clock.Add(-1*time.Minute), true)
	svc.PollOnce(ctx)
	if plug.On() {
		t.Fatal("auto rule overrode manual off pause")
	}

	// Repeating manual OFF is harmless.
	if _, err := svc.Command(ctx, "coolzy", "off", "owner"); err != nil || plug.On() {
		t.Fatalf("repeated manual off failed: %v", err)
	}

	// Auto clears the pause; since cooldown (10 min) elapsed and temp is 33.5 °C, it turns on.
	snapAuto, err := svc.Command(ctx, "coolzy", "auto", "owner")
	if err != nil || snapAuto.AutoPausedUntil != nil || !plug.On() || snapAuto.Mode != "auto" {
		t.Fatalf("auto resume failed: %+v err=%v", snapAuto, err)
	}
}

func TestLowDrawWarning(t *testing.T) {
	svc, _, _, plug, sensor, clock, _ := newEnv(t, true, 31.0)
	ctx := t.Context()

	// Plug is ON, but cooler draw drops to 1.2 W.
	plug.SetPowerMW(1200)
	svc.PollOnce(ctx)
	if h := svc.Snapshots(ctx)[0].Health; h != "ok" {
		t.Fatalf("should wait 3 min before low-draw warning, got %q", h)
	}

	// After 4 minutes at 1.2 W, warning fires.
	*clock = clock.Add(4 * time.Minute)
	sensor.set(31.0, clock.Add(-1*time.Minute), true)
	svc.PollOnce(ctx)
	snap := svc.Snapshots(ctx)[0]
	if snap.Health != "warning" || !strings.Contains(snap.HealthReason, "cooler itself may be off") {
		t.Fatalf("expected low-draw warning, got health=%q reason=%q", snap.Health, snap.HealthReason)
	}

	// Draw recovers to 210 W -> warning clears.
	plug.SetPowerMW(210000)
	*clock = clock.Add(1 * time.Minute)
	svc.PollOnce(ctx)
	if snap := svc.Snapshots(ctx)[0]; snap.Health != "ok" || snap.HealthReason != "" {
		t.Fatalf("expected warning cleared, got health=%q reason=%q", snap.Health, snap.HealthReason)
	}
}

func TestDisarmedAndIdentityAndOutletOverlapRefused(t *testing.T) {
	svc, st, _, plug, sensor, clock, armed := newEnv(t, false, 30.5)
	ctx := t.Context()

	// Global disarmed prevents auto switch even at 34 °C.
	*armed = false
	sensor.set(34.0, clock.Add(-1*time.Minute), true)
	svc.PollOnce(ctx)
	if plug.On() {
		t.Fatal("switched ON while global automation disarmed")
	}

	// Saving a device with auto_armed=true without ARM confirmation fails.
	d2 := Device{ID: "coolzy2", Name: "Coolzy 2", Host: plug.Addr(), TempURL: sensor.srv.URL + "/", AutoArmed: true}
	if _, err := svc.Save(ctx, d2, "owner@example.invalid", "secret-pass", "", "owner"); err == nil {
		t.Fatal("accepted auto_armed without ARM confirmation")
	}

	// Plug already mapped as a rack outlet cannot be saved as a cooler.
	if err := st.Put(ctx, store.KindOutlet, "rack-plug", model.Outlet{
		ID: "rack-plug", Name: "Rack Strip", Source: "tapo", Host: plug.Addr(), DeviceID: "OTHER-ID",
	}); err != nil {
		t.Fatal(err)
	}
	plug2 := tapofake.New("owner@example.invalid", "secret-pass", false)
	plug2.DeviceID = "OTHER-ID"
	defer plug2.Close()
	d3 := Device{ID: "coolzy3", Name: "Coolzy 3", Host: plug2.Addr(), TempURL: sensor.srv.URL + "/"}
	if _, err := svc.Save(ctx, d3, "owner@example.invalid", "secret-pass", "", "owner"); err == nil || !strings.Contains(err.Error(), "rack outlet") {
		t.Fatalf("expected rack outlet overlap refusal, got %v", err)
	}

	// Identity mismatch on existing cooler refuses polling/switching.
	*armed = true
	plug.DeviceID = "SWAPPED-PLUG-ID"
	svc.PollOnce(ctx)
	snap := svc.Snapshots(ctx)[0]
	if snap.Reachable || snap.On != nil || snap.Health != "critical" || !strings.Contains(snap.HealthReason, tapo.ErrIdentity.Error()) {
		t.Fatalf("expected identity mismatch critical, got %+v", snap)
	}
}

func TestValidateTempURL(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:7659/", "http://192.0.2.10:7659/reading", "https://sensor.example.invalid/"} {
		if _, err := ValidateTempURL(ok); err != nil {
			t.Fatalf("rejected valid URL %q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "ftp://127.0.0.1/", "http://user:pass@127.0.0.1/", "http://127.0.0.1/?a=1", "http://127.0.0.1/#frag", "http://127.0.0.1:0/"} {
		if _, err := ValidateTempURL(bad); err == nil {
			t.Fatalf("accepted invalid URL %q", bad)
		}
	}
}

func TestTimedRunLifecycleRestartAndStale(t *testing.T) {
	svc, st, v, plug, sensor, clock, _ := newEnv(t, false, 30.5)
	ctx := t.Context()

	// Validation bounds for run_sec.
	if _, err := svc.CommandWithDuration(ctx, "coolzy", "on", 600, "owner"); err == nil {
		t.Fatal("accepted run_sec < 1800")
	}
	if _, err := svc.CommandWithDuration(ctx, "coolzy", "on", 90000, "owner"); err == nil {
		t.Fatal("accepted run_sec > 86400")
	}
	if _, err := svc.CommandWithDuration(ctx, "coolzy", "off", 3600, "owner"); err == nil {
		t.Fatal("accepted run_sec with off")
	}

	// 1. Shorter than 4h minimum (1h = 3600s) wins over the 4h minimum!
	snap, err := svc.CommandWithDuration(ctx, "coolzy", "on", 3600, "owner")
	if err != nil || !plug.On() || snap.Mode != "on" || snap.RunUntil == nil || !snap.CanRunTimer || !snap.CanConfigure {
		t.Fatalf("timed on failed: %+v err=%v", snap, err)
	}
	if !strings.Contains(snap.Reason, "Timed run") {
		t.Fatalf("expected timed run reason, got %q", snap.Reason)
	}

	// Replacing end time while already on sets new run_until from now (2h = 7200s).
	*clock = clock.Add(15 * time.Minute)
	sensor.set(30.5, clock.Add(-1*time.Minute), true)
	snap2, err := svc.CommandWithDuration(ctx, "coolzy", "on", 7200, "owner")
	if err != nil || snap2.RunUntil == nil || !snap2.RunUntil.Equal(clock.Add(2*time.Hour)) {
		t.Fatalf("replace timed run failed: %+v err=%v", snap2, err)
	}

	// 2. Simulate restart AFTER timed run ended while RackPilot was down, with stale temp:
	//    Must turn OFF on startup (even with stale temp!), go back to auto with NO 4h pause,
	//    and apply normal compressor cooldown.
	*clock = snap2.RunUntil.Add(5 * time.Minute)
	sensor.set(34.0, clock.Add(-60*time.Minute), true) // stale!
	svc2 := New(st, v, events.New(st), func() bool { return true }, false)
	svc2.now = func() time.Time { return *clock }
	svc2.PollOnce(ctx)
	if plug.On() {
		t.Fatal("timed run did not turn off after restart with stale temp")
	}
	after := svc2.Snapshots(ctx)[0]
	if after.RunUntil != nil || after.Mode != "auto" || after.AutoPausedUntil != nil || after.MinOffUntil == nil {
		t.Fatalf("unexpected state after timed run expiry: %+v", after)
	}

	// 3. Timed run ends while temp is fresh and ABOVE on_above_c with auto armed -> stays ON under auto!
	*clock = clock.Add(15 * time.Minute)
	sensor.set(33.2, clock.Add(-1*time.Minute), true)
	snap3, err := svc2.CommandWithDuration(ctx, "coolzy", "on", 3600, "owner")
	if err != nil || !plug.On() || snap3.RunUntil == nil {
		t.Fatalf("timed run 2 failed: %+v err=%v", snap3, err)
	}
	*clock = snap3.RunUntil.Add(time.Minute)
	sensor.set(33.2, clock.Add(-1*time.Minute), true)
	svc2.PollOnce(ctx)
	if !plug.On() {
		t.Fatal("timed run turned off even though rack air was above on_above_c with auto enabled")
	}
	stay := svc2.Snapshots(ctx)[0]
	if stay.RunUntil != nil || stay.Mode != "auto" {
		t.Fatalf("expected handover to auto, got %+v", stay)
	}

	// 4. off / auto clear active timed run.
	snap4, err := svc2.CommandWithDuration(ctx, "coolzy", "on", 3600, "owner")
	if err != nil || snap4.RunUntil == nil {
		t.Fatalf("timed run 3 failed: %+v err=%v", snap4, err)
	}
	snapAuto, err := svc2.Command(ctx, "coolzy", "auto", "owner")
	if err != nil || snapAuto.RunUntil != nil || snapAuto.Mode != "auto" {
		t.Fatalf("auto did not clear timed run: %+v err=%v", snapAuto, err)
	}
}

func TestUpdateRuleAppliesMinOnToInProgressRun(t *testing.T) {
	svc, _, _, plug, sensor, clock, _ := newEnv(t, false, 30.5)
	ctx := t.Context()

	// Trigger automatic ON at 32.5 °C (4 h minimum run).
	sensor.set(32.5, clock.Add(-1*time.Minute), true)
	svc.PollOnce(ctx)
	if !plug.On() {
		t.Fatal("expected auto ON")
	}

	// Advance 90 minutes and cool to 29.0 °C: still inside 4 h min run so stays ON.
	*clock = clock.Add(90 * time.Minute)
	sensor.set(29.0, clock.Add(-1*time.Minute), true)
	svc.PollOnce(ctx)
	if !plug.On() {
		t.Fatal("expected still ON inside 4 h min run")
	}

	// Patch min_on_sec to 3600 (1 h): applies immediately to the in-progress automatic run,
	// so since 90 min >= 1 h and temp is 29.0 °C <= 30 °C, it turns OFF!
	oneHour := 3600
	newOn := 31.0
	newOff := 29.5
	disarm := false
	snap, err := svc.UpdateRule(ctx, "coolzy", RulePatch{
		OnAboveC:      &newOn,
		OffAtOrBelowC: &newOff,
		MinOnSec:      &oneHour,
	}, "phone:iPhone")
	if err != nil {
		t.Fatal(err)
	}
	if plug.On() || snap.OnAboveC != 31.0 || snap.OffAtOrBelowC != 29.5 || snap.MinOnSec != 3600 {
		t.Fatalf("UpdateRule did not apply min_on_sec to in-progress run: on=%v snap=%+v", plug.On(), snap)
	}

	// Partial update of only auto_armed leaves other fields intact.
	snap2, err := svc.UpdateRule(ctx, "coolzy", RulePatch{AutoArmed: &disarm}, "service:RackLume")
	if err != nil || snap2.AutoArmed || snap2.OnAboveC != 31.0 || snap2.MinOnSec != 3600 {
		t.Fatalf("partial UpdateRule failed: %+v err=%v", snap2, err)
	}

	// Invalid thresholds rejected without changing saved rule.
	badOff := 31.0
	if _, err := svc.UpdateRule(ctx, "coolzy", RulePatch{OffAtOrBelowC: &badOff}, "owner"); err == nil {
		t.Fatal("accepted off_at_or_below_c == on_above_c")
	}
}
