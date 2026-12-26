// SPDX-License-Identifier: Apache-2.0
package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/tapo/tapofake"
	"github.com/palermostest25/RackPilot/internal/netx"
)

func bearerReq(t *testing.T, a *App, method, path, tok string, body any, want int) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, "https://rackpilot.example.invalid/api/v1/"+path, &buf)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s: status %d want %d body=%s", method, path, rec.Code, want, rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func TestClimateContractTokensAndMobile(t *testing.T) {
	old := netx.BlockLoopback.Swap(false)
	defer netx.BlockLoopback.Store(old)

	plug := tapofake.New("owner@example.invalid", "tapo-pass", false)
	plug.SetPowerMW(212400)
	t.Cleanup(plug.Close)

	sensor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"temperature": 31.2,
			"observedAt":  time.Now().UTC().Add(-time.Minute).Format(time.RFC3339),
			"intervalSec": 900,
			"ok":          true,
		})
	}))
	t.Cleanup(sensor.Close)

	b := rig(t, false)
	raw, _ := os.ReadFile(filepath.Join(b.a.st.Dir, "setup-token"))
	b.call(t, "setup", object{"username": "owner", "password": token(), "token": string(bytes.TrimSpace(raw))}, 200)
	viewerCreds := object{"username": "viewer1", "password": token(), "role": "viewer"}
	opCreds := object{"username": "oper1", "password": token(), "role": "operator"}
	b.call(t, "user", viewerCreds, 200)
	b.call(t, "user", opCreds, 200)

	viewer := &browser{a: b.a, origin: b.origin}
	viewer.call(t, "login", viewerCreds, 200)
	oper := &browser{a: b.a, origin: b.origin}
	oper.call(t, "login", opCreds, 200)

	// Read-only probe via connect endpoint.
	probe := b.call(t, "climate/connect", object{"host": plug.Addr(), "username": "owner@example.invalid", "password": "tapo-pass"}, 200)
	if probe["model"] != "P110M" || probe["nickname"] != "Rack plug" {
		t.Fatalf("unexpected probe: %v", probe)
	}

	// Test sensor endpoint.
	tRes := b.call(t, "climate/test-temp", object{"temp_url": sensor.URL + "/"}, 200)
	if tRes["ok"] != true {
		t.Fatalf("unexpected temp probe: %v", tRes)
	}

	// Viewer and operator cannot save cooler config.
	devCfg := object{
		"device": object{
			"id":               "coolzy",
			"name":             "Coolzy",
			"host":             plug.Addr(),
			"temp_url":         sensor.URL + "/",
			"on_above_c":       32,
			"off_at_or_below_c": 30,
			"min_on_sec":       14400,
			"auto_armed":       true,
		},
		"username": "owner@example.invalid",
		"password": "tapo-pass",
	}
	viewer.call(t, "climate/save", devCfg, 403)
	oper.call(t, "climate/save", devCfg, 403)

	// Arming requires ARM confirmation.
	b.call(t, "climate/save", devCfg, 400)
	devCfg["confirm"] = "ARM"
	b.call(t, "climate/save", devCfg, 200)

	// Viewer can read climate, cannot send commands; operator can send commands.
	viewer.call(t, "climate", nil, 200)
	viewer.call(t, "climate/coolzy/command", object{"command": "on"}, 403)
	oper.call(t, "climate/coolzy/command", object{"command": "on"}, 200)
	if !plug.On() {
		t.Fatal("operator command did not turn plug on")
	}

	// Create scoped service token for RackLume.
	created := b.call(t, "tokens", object{"action": "create", "name": "RackLume", "scope": "climate"}, 200)
	svcTok, _ := created["token"].(string)
	tokID := created["item"].(map[string]any)["id"].(string)
	if svcTok == "" || tokID == "" {
		t.Fatalf("missing token in response: %v", created)
	}

	// Service token reads exact rackpilot.climate/v1 contract.
	got := bearerReq(t, b.a, "GET", "climate", svcTok, nil, 200)
	if got["schema"] != "rackpilot.climate/v1" {
		t.Fatalf("schema = %v", got["schema"])
	}
	devs, ok := got["devices"].([]any)
	if !ok || len(devs) != 1 {
		t.Fatalf("devices = %v", got["devices"])
	}
	d0 := devs[0].(map[string]any)
	for _, key := range []string{
		"id", "name", "model", "on", "mode", "reachable", "can_control",
		"can_run_timer", "can_configure", "run_until",
		"power_w", "today_wh", "month_wh", "temperature_c", "temperature_at",
		"on_above_c", "off_at_or_below_c", "min_on_sec", "on_since", "min_on_until",
		"auto_paused_until", "reason", "health", "health_reason", "sampled_at",
	} {
		if _, exists := d0[key]; !exists {
			t.Fatalf("missing contract key %q in %v", key, d0)
		}
	}
	if d0["id"] != "coolzy" || d0["on"] != true || d0["reachable"] != true || d0["power_w"] != 212.4 || d0["can_run_timer"] != true || d0["can_configure"] != true {
		t.Fatalf("unexpected device snapshot: %v", d0)
	}

	// Service token can start a timed run and update rule settings (only the 4 allowed fields).
	timedSnap := bearerReq(t, b.a, "POST", "climate/coolzy/command", svcTok, object{"command": "on", "run_sec": 7200}, 200)
	if timedSnap["on"] != true || timedSnap["mode"] != "on" || timedSnap["run_until"] == nil {
		t.Fatalf("timed run failed: %v", timedSnap)
	}
	bearerReq(t, b.a, "POST", "climate/coolzy/command", svcTok, object{"command": "on", "run_sec": 60}, 400)
	bearerReq(t, b.a, "POST", "climate/coolzy/command", svcTok, object{"command": "off", "run_sec": 3600}, 400)

	ruleSnap := bearerReq(t, b.a, "PUT", "climate/coolzy/rule", svcTok, object{"on_above_c": 31.5, "min_on_sec": 7200, "auto_armed": false}, 200)
	if ruleSnap["on_above_c"] != 31.5 || ruleSnap["off_at_or_below_c"] != 30.0 || ruleSnap["min_on_sec"] != 7200.0 || ruleSnap["auto_armed"] != false {
		t.Fatalf("rule update failed: %v", ruleSnap)
	}
	// Unknown fields (host, password, etc.) are strictly rejected.
	bearerReq(t, b.a, "PUT", "climate/coolzy/rule", svcTok, object{"host": "192.0.2.99"}, 400)
	bearerReq(t, b.a, "PUT", "climate/missing/rule", svcTok, object{"auto_armed": true}, 404)

	// Service token can send off / auto / on and gets updated snapshot.
	offSnap := bearerReq(t, b.a, "POST", "climate/coolzy/command", svcTok, object{"command": "off"}, 200)
	if offSnap["on"] != false || offSnap["mode"] != "off" || offSnap["auto_paused_until"] == nil || plug.On() {
		t.Fatalf("service token off failed: %v", offSnap)
	}
	autoSnap := bearerReq(t, b.a, "POST", "climate/coolzy/command", svcTok, object{"command": "auto"}, 200)
	if autoSnap["mode"] != "auto" || autoSnap["auto_paused_until"] != nil {
		t.Fatalf("service token auto failed: %v", autoSnap)
	}
	bearerReq(t, b.a, "POST", "climate/coolzy/command", svcTok, object{"command": "bogus"}, 400)
	bearerReq(t, b.a, "POST", "climate/missing/command", svcTok, object{"command": "on"}, 404)

	// Service token is strictly scoped: denied on every other endpoint!
	bearerReq(t, b.a, "GET", "state", svcTok, nil, 401)
	bearerReq(t, b.a, "GET", "mobile/status", svcTok, nil, 401)
	bearerReq(t, b.a, "POST", "climate/save", svcTok, devCfg, 403)
	bearerReq(t, b.a, "POST", "settings", svcTok, object{"values": object{}}, 403)

	// A cooler token is told why it cannot read the rack status.
	bearerReq(t, b.a, "GET", "status", svcTok, nil, 403)

	// A Home Assistant token reads the status and drives the cooler, nothing else.
	b.call(t, "tokens", object{"action": "create", "name": "Bad", "scope": "everything"}, 400)
	created = b.call(t, "tokens", object{"action": "create", "name": "Home Assistant", "scope": "home-assistant"}, 200)
	haTok := created["token"].(string)
	haID := created["item"].(map[string]any)["id"].(string)
	status := bearerReq(t, b.a, "GET", "status", haTok, nil, 200)
	if status["schema"] != "rackpilot.status/v1" || status["hosts"] == nil || status["armed"] == nil {
		t.Fatalf("unexpected status: %v", status)
	}
	bearerReq(t, b.a, "GET", "climate", haTok, nil, 200)
	bearerReq(t, b.a, "POST", "climate/coolzy/command", haTok, object{"command": "auto"}, 200)
	haRule := bearerReq(t, b.a, "PUT", "climate/coolzy/rule", haTok, object{"on_above_c": 31.5, "auto_armed": true}, 200)
	if haRule["on_above_c"] != 31.5 || haRule["auto_armed"] != true {
		t.Fatalf("home-assistant rule update failed: %v", haRule)
	}
	bearerReq(t, b.a, "PUT", "climate/coolzy/rule", haTok, object{"host": "192.0.2.99"}, 400)
	bearerReq(t, b.a, "POST", "status", haTok, object{}, 405)
	bearerReq(t, b.a, "POST", "climate/save", haTok, devCfg, 403)
	for _, p := range []string{"state", "export", "mobile/status", "fleet/agents"} {
		bearerReq(t, b.a, "GET", p, haTok, nil, 401)
	}
	for _, p := range []string{"execute", "emergency", "settings", "routine"} {
		bearerReq(t, b.a, "POST", p, haTok, object{}, 403)
	}
	bearerReq(t, b.a, "POST", "mobile/routine", haTok, object{}, 401)
	b.call(t, "tokens", object{"action": "revoke", "id": haID}, 200)
	bearerReq(t, b.a, "GET", "status", haTok, nil, 401)
	bearerReq(t, b.a, "GET", "status", "", nil, 401)

	// Pair a phone and verify mobile status & command.
	b.call(t, "settings", object{"values": object{"general.base_url": "https://rackpilot.example.invalid:8787"}}, 200)
	paired := b.call(t, "phones", object{"action": "pair"}, 200)
	pRes := bearerReq(t, b.a, "POST", "mobile/pair", "", object{"code": paired["code"], "name": "iPhone", "platform": "ios"}, 200)
	phoneTok := pRes["token"].(string)
	mStatus := bearerReq(t, b.a, "GET", "mobile/status", phoneTok, nil, 200)
	if cl, ok := mStatus["climate"].([]any); !ok || len(cl) != 1 {
		t.Fatalf("mobile/status missing climate: %v", mStatus["climate"])
	}
	mAfter := bearerReq(t, b.a, "POST", "mobile/climate", phoneTok, object{"id": "coolzy", "command": "on", "run_sec": 3600}, 200)
	cl0 := mAfter["climate"].([]any)[0].(map[string]any)
	if !plug.On() || cl0["on"] != true || cl0["run_until"] == nil {
		t.Fatalf("mobile/climate timed on failed: %v", cl0)
	}
	mRule := bearerReq(t, b.a, "POST", "mobile/climate/rule", phoneTok, object{"id": "coolzy", "on_above_c": 32, "off_at_or_below_c": 30, "min_on_sec": 14400, "auto_armed": true}, 200)
	cl1 := mRule["climate"].([]any)[0].(map[string]any)
	if cl1["on_above_c"] != 32.0 || cl1["auto_armed"] != true {
		t.Fatalf("mobile/climate/rule failed: %v", cl1)
	}
	bearerReq(t, b.a, "POST", "mobile/climate/rule", phoneTok, object{"id": "coolzy", "host": "192.0.2.99"}, 400)
	bearerReq(t, b.a, "GET", "status", phoneTok, nil, 401)

	// Revoke service token -> immediately rejected with 401.
	b.call(t, "tokens", object{"action": "revoke", "id": tokID}, 200)
	bearerReq(t, b.a, "GET", "climate", svcTok, nil, 401)

	// Reauth check (428) on admin climate/save and tokens.
	b.a.st.DB.Exec("UPDATE sessions SET reauth_at=0")
	b.call(t, "tokens", object{"action": "create", "name": "Another", "scope": "climate"}, 428)
	b.call(t, "climate/save", devCfg, 428)

	// Verify cooler never created any engine jobs or rack outlets.
	var jobs int
	if err := b.a.st.DB.QueryRow("SELECT count(*) FROM jobs").Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("cooler created engine jobs: %d %v", jobs, err)
	}
}
