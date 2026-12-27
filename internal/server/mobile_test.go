// SPDX-License-Identifier: Apache-2.0
package server

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
)

func phoneCall(t *testing.T, a *App, method, path, tok string, body any, status int) object {
	t.Helper()
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, "/api/v1/mobile/"+path, bytes.NewReader(data))
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s status %d, wanted %d: %s", path, w.Code, status, w.Body.String())
	}
	var res object
	json.Unmarshal(w.Body.Bytes(), &res)
	return res
}

func ownerRig(t *testing.T) *browser {
	b := rig(t, false)
	b.call(t, "session", nil, 200)
	raw, err := os.ReadFile(filepath.Join(b.a.st.Dir, "setup-token"))
	if err != nil {
		t.Fatal(err)
	}
	b.call(t, "setup", object{"username": "owner", "password": token(), "token": string(bytes.TrimSpace(raw))}, 200)
	return b
}

func TestPhonePairingAndRevocation(t *testing.T) {
	b := ownerRig(t)
	b.call(t, "phones", object{"action": "pair"}, 400) // no controller URL yet
	b.call(t, "settings", object{"values": object{"general.base_url": "https://rackpilot.example.invalid:8787"}}, 200)
	p := b.call(t, "phones", object{"action": "pair"}, 200)
	code, _ := p["code"].(string)
	if len(code) != 9 || !strings.HasPrefix(p["qr"].(string), "data:image/png;base64,") || !strings.HasPrefix(p["link"].(string), "rackpilot://pair?") {
		t.Fatalf("bad pairing payload: %v", p["link"])
	}
	// Wrong code, browser requests and bad platforms are refused.
	phoneCall(t, b.a, "POST", "pair", "", object{"code": "AAAA-AAAA", "name": "iPhone", "platform": "ios"}, 403)
	r := httptest.NewRequest("POST", "/api/v1/mobile/pair", strings.NewReader(`{"code":"`+code+`","name":"x","platform":"ios"}`))
	r.Header.Set("Origin", "https://evil.example.invalid")
	w := httptest.NewRecorder()
	b.a.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("browser pairing allowed", w.Code)
	}
	phoneCall(t, b.a, "POST", "pair", "", object{"code": code, "name": "x", "platform": "web"}, 400)
	// Codes are case- and dash-insensitive and single use.
	res := phoneCall(t, b.a, "POST", "pair", "", object{"code": strings.ToLower(strings.ReplaceAll(code, "-", "")), "name": "Sam's iPhone", "platform": "ios"}, 200)
	tok, _ := res["token"].(string)
	if !strings.HasPrefix(tok, phoneToken) {
		t.Fatal("no token")
	}
	phoneCall(t, b.a, "POST", "pair", "", object{"code": code, "name": "again", "platform": "android"}, 403)
	var stored string
	b.a.st.DB.QueryRow("SELECT token_hash FROM devices").Scan(&stored)
	if stored == tok || stored != hash(tok) {
		t.Fatal("token stored in clear")
	}
	phoneCall(t, b.a, "GET", "status", "", nil, 401)
	phoneCall(t, b.a, "GET", "status", phoneToken+"forged", nil, 401)
	st := phoneCall(t, b.a, "GET", "status", tok, nil, 200)
	if st["version"] == nil || st["guests"] == nil {
		t.Fatal("status incomplete", st)
	}
	phones := b.call(t, "state", nil, 200)["phones"].([]any)
	if len(phones) != 1 {
		t.Fatal("phone not listed")
	}
	raw, _ := json.Marshal(phones)
	if bytes.Contains(raw, []byte(tok)) || bytes.Contains(raw, []byte(stored)) {
		t.Fatal("token exposed in state")
	}
	id := phones[0].(map[string]any)["id"].(string)
	b.a.st.DB.Exec("UPDATE sessions SET reauth_at=0")
	b.call(t, "phones", object{"action": "revoke", "id": id}, 428)
	b.call(t, "reauth", object{"password": "wrong"}, 400)
	b.a.st.DB.Exec("UPDATE sessions SET reauth_at=unixepoch()")
	b.call(t, "phones", object{"action": "revoke", "id": id}, 200)
	phoneCall(t, b.a, "GET", "status", tok, nil, 401)
}

func TestPhoneMovesTonightsShutdown(t *testing.T) {
	b := ownerRig(t)
	b.call(t, "settings", object{"values": object{"general.base_url": "https://rackpilot.example.invalid:8787"}}, 200)
	code := b.call(t, "phones", object{"action": "pair"}, 200)["code"]
	tok := phoneCall(t, b.a, "POST", "pair", "", object{"code": code, "name": "Pixel", "platform": "android"}, 200)["token"].(string)

	ctx := t.Context()
	h := model.System{ID: "nas", Name: "NAS", Kind: model.KindLinux, Methods: []model.Method{{Type: "ssh", Roles: []string{"shutdown", "observe"}, Params: map[string]string{"host": "192.0.2.10"}}}}
	if err := b.a.st.Put(ctx, "system", h.ID, h); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	down := now.Add(3 * time.Hour).Truncate(time.Minute)
	sc := model.Schedule{ID: "night", Name: "Night", Enabled: true, Timezone: "UTC", Days: [7]bool{true, true, true, true, true, true, true},
		ShutdownAt: down.Format("15:04"), StartAt: down.Add(2 * time.Hour).Format("15:04"), StartEnabled: true, WarningMin: 10, Targets: model.Targets{Systems: []string{"nas"}}}
	if err := b.a.st.Put(ctx, "schedule", sc.ID, sc); err != nil {
		t.Fatal(err)
	}
	st := phoneCall(t, b.a, "GET", "status", tok, nil, 200)
	next, _ := st["routine"].(map[string]any)["next"].(map[string]any)
	if next == nil {
		t.Fatal("no next shutdown", st["routine"])
	}
	key := next["key"].(string)
	at, _ := time.Parse(time.RFC3339, next["at"].(string))
	if !at.Equal(down) || next["wake_at"] == nil {
		t.Fatal("unexpected next shutdown", next)
	}
	// Earlier through the time picker.
	early := now.Add(time.Hour).Truncate(time.Minute)
	st = phoneCall(t, b.a, "POST", "routine", tok, object{"action": "set", "key": key, "at": early}, 200)
	next = st["routine"].(map[string]any)["next"].(map[string]any)
	if at, _ = time.Parse(time.RFC3339, next["at"].(string)); !at.Equal(early) {
		t.Fatal("not moved earlier", next)
	}
	// Later again (still earlier than planned) through the same picker.
	later := early.Add(30 * time.Minute)
	st = phoneCall(t, b.a, "POST", "routine", tok, object{"action": "set", "key": key, "at": later}, 200)
	next = st["routine"].(map[string]any)["next"].(map[string]any)
	if at, _ = time.Parse(time.RFC3339, next["at"].(string)); !at.Equal(later) {
		t.Fatal("not moved later", next)
	}
	phoneCall(t, b.a, "POST", "routine", tok, object{"action": "reset", "key": key}, 200)
	// Picking a past time is rejected; "now" triggers the 1-minute warning path.
	phoneCall(t, b.a, "POST", "routine", tok, object{"action": "set", "key": key, "at": now.Add(-time.Hour)}, 409)
	phoneCall(t, b.a, "POST", "routine", tok, object{"action": "now", "key": key}, 200)
	j, _ := engine.JobByOccurrence(ctx, b.a.st, key)
	if j == nil || !j.DryRun {
		t.Fatalf("expected a dry-run job for a disarmed schedule: %+v", j)
	}
	// Notification routing flags flow to the mobile app.
	alerts, _ := st["alerts"].(map[string]any)
	if alerts["warning"] != true || alerts["shutdown"] != true || alerts["startup"] != true || alerts["failure"] != false {
		t.Fatalf("unexpected default mobile alerts: %v", alerts)
	}
	b.call(t, "settings", object{"values": object{"notify.route_warning": "ntfy", "notify.route_failure": "app"}}, 200)
	st = phoneCall(t, b.a, "GET", "status", tok, nil, 200)
	alerts, _ = st["alerts"].(map[string]any)
	if alerts["warning"] != false || alerts["failure"] != true {
		t.Fatalf("updated mobile alerts not reflected: %v", alerts)
	}
	phoneCall(t, b.a, "POST", "routine", tok, object{"action": "bogus", "key": key}, 409)
	phoneCall(t, b.a, "POST", "routine", tok, object{"action": "delay", "key": key, "minutes": 0}, 409)
	phoneCall(t, b.a, "POST", "routine", tok, object{"action": "skip", "key": "job:x"}, 400)
}

func TestPhoneWakeOverridesAndPermanentSchedule(t *testing.T) {
	b := ownerRig(t)
	b.call(t, "settings", object{"values": object{"general.base_url": "https://rackpilot.example.invalid:8787"}}, 200)
	code := b.call(t, "phones", object{"action": "pair"}, 200)["code"]
	tok := phoneCall(t, b.a, "POST", "pair", "", object{"code": code, "name": "iPhone", "platform": "ios"}, 200)["token"].(string)

	ctx := t.Context()
	h := model.System{ID: "nas", Name: "NAS", Kind: model.KindLinux, Methods: []model.Method{{Type: "ssh", Roles: []string{"shutdown", "observe"}, Params: map[string]string{"host": "192.0.2.10"}}}}
	if err := b.a.st.Put(ctx, "system", h.ID, h); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	down := now.Add(3 * time.Hour).Truncate(time.Minute)
	wake := down.Add(4 * time.Hour)
	sc := model.Schedule{ID: "night", Name: "Night", Enabled: true, Armed: true, Timezone: "UTC", Days: [7]bool{true, true, true, true, true, true, true},
		ShutdownAt: down.Format("15:04"), StartAt: wake.Format("15:04"), StartEnabled: true, WarningMin: 10, Targets: model.Targets{Systems: []string{"nas"}}}
	if err := b.a.st.Put(ctx, "schedule", sc.ID, sc); err != nil {
		t.Fatal(err)
	}

	st := phoneCall(t, b.a, "GET", "status", tok, nil, 200)
	routine := st["routine"].(map[string]any)
	days := routine["days"].([]any)
	if len(days) != 7 {
		t.Fatalf("expected 7 weekday flags, got %v", days)
	}
	next := routine["next"].(map[string]any)
	wakeKey := next["wake_key"].(string)
	if !strings.HasSuffix(wakeKey, ":startup") {
		t.Fatalf("bad wake_key: %q", wakeKey)
	}

	// Move tonight's wake earlier (1 hour before planned), then reset.
	earlierWake := wake.Add(-time.Hour)
	st = phoneCall(t, b.a, "POST", "routine", tok, object{"action": "set_wake", "key": wakeKey, "at": earlierWake}, 200)
	next = st["routine"].(map[string]any)["next"].(map[string]any)
	gotWake, _ := time.Parse(time.RFC3339, next["wake_at"].(string))
	if !gotWake.Equal(earlierWake) {
		t.Fatalf("wake_at = %v, want %v", gotWake, earlierWake)
	}
	st = phoneCall(t, b.a, "POST", "routine", tok, object{"action": "reset_wake", "key": wakeKey}, 200)
	next = st["routine"].(map[string]any)["next"].(map[string]any)
	gotWake, _ = time.Parse(time.RFC3339, next["wake_at"].(string))
	if !gotWake.Equal(wake) {
		t.Fatalf("reset wake_at = %v, want %v", gotWake, wake)
	}
	// wake_now is refused while awake.
	phoneCall(t, b.a, "POST", "routine", tok, object{"action": "wake_now", "key": wakeKey}, 409)

	// Permanent schedule edits validate strictly and preserve Armed/Targets.
	phoneCall(t, b.a, "POST", "schedule", tok, object{"days": [7]bool{}}, 400)
	phoneCall(t, b.a, "POST", "schedule", tok, object{"shutdown_at": "22:00", "start_at": "22:00", "start_enabled": true}, 400)
	phoneCall(t, b.a, "POST", "schedule", tok, object{"shutdown_at": "99:00"}, 400)
	weekdays := [7]bool{false, true, true, true, true, true, false}
	st = phoneCall(t, b.a, "POST", "schedule", tok, object{
		"shutdown_at":   "22:30",
		"start_at":      "05:45",
		"start_enabled": true,
		"days":          weekdays,
		"warning_min":   15,
	}, 200)
	routine = st["routine"].(map[string]any)
	if routine["shutdown_at"] != "22:30" || routine["start_at"] != "05:45" || routine["armed"] != true || int(routine["warning_min"].(float64)) != 15 {
		t.Fatalf("permanent schedule not updated: %v", routine)
	}
	gotDays := routine["days"].([]any)
	if gotDays[0] != false || gotDays[1] != true || gotDays[6] != false {
		t.Fatalf("days not persisted: %v", gotDays)
	}
	// Permanent schedule edit is refused while a shutdown job is pending.
	_, err := b.a.st.DB.ExecContext(ctx, `INSERT INTO jobs(id,kind,occurrence_key,state,dry_run,reason,priority,requested_by,policy_version,created_at,updated_at,not_before,snapshot,plan,summary) VALUES('j_pend','shutdown',?,'pending',1,'test',50,'sched',1,?,?,?,'{"schedule_id":"night"}','{}','')`,
		next["key"].(string), now.UnixMilli(), now.UnixMilli(), now.Add(5*time.Minute).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	phoneCall(t, b.a, "POST", "schedule", tok, object{"shutdown_at": "22:00"}, 409)

	// Power outage settings via mobile: validates ranges, updates timings/recovery, never arms.
	dom := model.Domain{
		ID:          "dom1",
		Name:        "Rack UPS",
		OutageArmed: false,
		Policy: model.OutagePolicy{
			DebounceSec:          30,
			GraceSec:             300,
			MinChargePct:         60,
			MinRuntimeSec:        900,
			MaxOutageSec:         600,
			CancelIfMainsReturns: true,
			RecoveryMode:         "previous",
			RecoveryStableSec:    300,
			MinRechargePct:       50,
			ExpectedShutdownSec:  600,
			StaleAfterSec:        60,
			MaxParallelBoots:     2,
		},
		PolicyOwner: "rackpilot",
	}
	if err := b.a.st.Put(ctx, "domain", dom.ID, dom); err != nil {
		t.Fatal(err)
	}
	phoneCall(t, b.a, "POST", "outage", tok, object{"min_charge_pct": 150}, 400)
	phoneCall(t, b.a, "POST", "outage", tok, object{"recovery_mode": "bogus"}, 400)
	phoneCall(t, b.a, "POST", "outage", tok, object{"recovery_mode": "list"}, 400)
	st = phoneCall(t, b.a, "POST", "outage", tok, object{
		"grace_min":               4,
		"min_charge_pct":          55,
		"min_runtime_min":         12,
		"max_outage_min":          8,
		"cancel_if_mains_returns": false,
		"recovery_mode":           "remain_off",
		"recovery_stable_min":     6,
		"min_recharge_pct":        65,
	}, 200)
	outage := st["outage"].(map[string]any)
	if outage["armed"] != false || int(outage["grace_min"].(float64)) != 4 || int(outage["min_charge_pct"].(float64)) != 55 ||
		int(outage["min_runtime_min"].(float64)) != 12 || int(outage["max_outage_min"].(float64)) != 8 ||
		outage["cancel_if_mains_returns"] != false || outage["recovery_mode"] != "remain_off" ||
		int(outage["recovery_stable_min"].(float64)) != 6 || int(outage["min_recharge_pct"].(float64)) != 65 {
		t.Fatalf("outage not updated: %v", outage)
	}
	// Lowering min_charge_pct below hidden critical_charge_pct clamps critical_charge_pct,
	// and raising grace_min above hidden max_outage_sec clears max_outage_sec.
	st = phoneCall(t, b.a, "POST", "outage", tok, object{"grace_min": 20, "min_charge_pct": 25}, 200)
	outage = st["outage"].(map[string]any)
	if int(outage["grace_min"].(float64)) != 20 || int(outage["min_charge_pct"].(float64)) != 25 || int(outage["max_outage_min"].(float64)) != 0 {
		t.Fatalf("outage clamp/clear failed: %v", outage)
	}
}

func TestPhoneExplainsAndDismissesBlockedShutdown(t *testing.T) {
	b := ownerRig(t)
	b.call(t, "settings", object{"values": object{"general.base_url": "https://rackpilot.example.invalid:8787"}}, 200)
	code := b.call(t, "phones", object{"action": "pair"}, 200)["code"]
	tok := phoneCall(t, b.a, "POST", "pair", "", object{"code": code, "name": "Pixel", "platform": "android"}, 200)["token"].(string)
	ctx := t.Context()
	sc := model.Schedule{ID: "night", Name: "Night", Enabled: true, Timezone: "UTC", Days: [7]bool{true, true, true, true, true, true, true}, ShutdownAt: "23:00", StartAt: "06:00", StartEnabled: true, Targets: model.Targets{Systems: []string{"nas"}}}
	if err := b.a.st.Put(ctx, "schedule", sc.ID, sc); err != nil {
		t.Fatal(err)
	}
	date := time.Now().UTC().Format("2006-01-02")
	key := engine.OccKey("night", date, "shutdown")
	down := &engine.Job{ID: "down", Kind: "shutdown", State: engine.JobBlocked, OccurrenceKey: key, NotBefore: time.Now(), CreatedAt: time.Now(), Meta: engine.JobMeta{ScheduleID: "night"}, Steps: []engine.Step{
		{JobID: "down", Idx: 0, SystemID: "vm", Name: "Old VM", Action: engine.ActShutdown, State: engine.StepBlocked, LastError: "Proxmox no longer has a guest with ID 103"},
		{JobID: "down", Idx: 1, SystemID: "nas", Name: "NAS", Action: engine.ActShutdown, State: engine.StepBlocked, BlockedBy: "waiting on Old VM (blocked)"},
	}}
	if err := engine.InsertJob(ctx, b.a.st, down); err != nil {
		t.Fatal(err)
	}
	st := phoneCall(t, b.a, "GET", "status", tok, nil, 200)
	job, ok := st["job"].(map[string]any)
	if !ok {
		t.Fatal("no blocked job in status", st)
	}
	if job["summary"] != "Shutdown incomplete. Not shut down: NAS. Held up by Old VM.\n\nOld VM: Proxmox no longer has a guest with ID 103." {
		t.Fatalf("%q", job["summary"])
	}
	// The morning start still has to restore what this job stopped.
	if job["dismissible"] != false {
		t.Fatal("dismissible before the paired start")
	}
	phoneCall(t, b.a, "POST", "routine", tok, object{"action": "dismiss", "key": key}, 409)
	up := &engine.Job{ID: "up", Kind: "startup", State: engine.JobCompleted, OccurrenceKey: engine.OccKey("night", date, "startup"), CreatedAt: time.Now()}
	if err := engine.InsertJob(ctx, b.a.st, up); err != nil {
		t.Fatal(err)
	}
	if job = phoneCall(t, b.a, "GET", "status", tok, nil, 200)["job"].(map[string]any); job["dismissible"] != true {
		t.Fatal("not dismissible after the paired start")
	}
	if st := phoneCall(t, b.a, "POST", "routine", tok, object{"action": "dismiss", "key": key}, 200); st["job"] != nil {
		t.Fatal("still shown", st["job"])
	}
	if j, _ := engine.LoadJob(ctx, b.a.st, "down"); j.State != engine.JobAborted {
		t.Fatal(j.State)
	}
	phoneCall(t, b.a, "POST", "routine", tok, object{"action": "dismiss", "key": key}, 409)
}
