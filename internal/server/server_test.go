// SPDX-License-Identifier: Apache-2.0
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/store"
)

type browser struct {
	a            *App
	cookie       *http.Cookie
	csrf, origin string
}

func rig(t *testing.T, demo bool) *browser {
	dir := t.TempDir()
	ctx := context.Background()
	if _, e := store.InitDataDir(dir); e != nil {
		t.Fatal(e)
	}
	if e := Bootstrap(dir); e != nil {
		t.Fatal(e)
	}
	st, e := store.Open(ctx, dir, store.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { st.Close() })
	key, e := secrets.LoadOrCreateKey(dir, true)
	if e != nil {
		t.Fatal(e)
	}
	v, e := secrets.New(st, key)
	if e != nil {
		t.Fatal(e)
	}
	a, e := New(ctx, st, v, Options{Demo: demo})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(a.Close)
	return &browser{a: a, origin: "http://example.com"}
}
func (b *browser) call(t *testing.T, path string, body any, status int) object {
	t.Helper()
	data, _ := json.Marshal(body)
	method := "POST"
	if body == nil {
		method = "GET"
	}
	r := httptest.NewRequest(method, "/api/v1/"+path, bytes.NewReader(data))
	r.Header.Set("Origin", b.origin)
	r.Header.Set("X-CSRF-Token", b.csrf)
	if b.cookie != nil {
		r.AddCookie(b.cookie)
	}
	w := httptest.NewRecorder()
	b.a.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s status %d, wanted %d, error %s", path, w.Code, status, w.Body.String()[:min(128, w.Body.Len())])
	}
	for _, c := range w.Result().Cookies() {
		b.cookie = c
	}
	var res object
	json.Unmarshal(w.Body.Bytes(), &res)
	if csrf, ok := res["csrf"].(string); ok {
		b.csrf = csrf
	}
	return res
}
func TestOwnerBoundaries(t *testing.T) {
	b := rig(t, false)
	if b.call(t, "session", nil, 200)["setup"] != true {
		t.Fatal("setup unavailable")
	}
	b.call(t, "state", nil, 401)
	pw := token()
	creds := object{"username": "owner", "password": pw}
	b.call(t, "setup", creds, 400)
	file := filepath.Join(b.a.st.Dir, "setup-token")
	raw, e := os.ReadFile(file)
	if e != nil {
		t.Fatal(e)
	}
	creds["token"] = string(bytes.TrimSpace(raw))
	b.origin = "https://elsewhere.invalid"
	b.call(t, "setup", creds, 403)
	b.origin = "http://example.com"
	b.call(t, "setup", creds, 200)
	if !b.cookie.HttpOnly || b.cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("insecure cookie")
	}
	if _, e = os.Stat(file); !os.IsNotExist(e) {
		t.Fatal("token not consumed")
	}
	b.call(t, "setup", creds, 400)
	other := *b
	other.csrf = "invalid"
	other.call(t, "settings", object{}, 403)
	b.call(t, "settings", object{"values": object{"automation.armed": true}}, 400)
	if b.a.ex.Armed() {
		t.Fatal("fresh installation armed")
	}
	viewer := object{"username": "audit", "password": token(), "role": "viewer"}
	b.call(t, "user", viewer, 200)
	v := &browser{a: b.a, origin: b.origin}
	v.call(t, "login", viewer, 200)
	v.call(t, "state", nil, 200)
	for _, p := range []string{"execute", "user", "settings", "power/command", "fleet/token", "backup", "insights/tariff"} {
		v.call(t, p, object{}, 403)
	}
	b.call(t, "user", object{"username": "audit", "remove": true}, 200)
	v.call(t, "state", nil, 401)
	b.a.st.DB.Exec("UPDATE sessions SET reauth_at=0")
	b.call(t, "backup", object{}, 428)
	b.call(t, "reauth", creds, 200)
	secret := token()
	b.call(t, "save", object{"kind": "integration", "value": object{"name": "Lab API", "type": "redfish", "endpoint": "https://bmc.example.invalid"}, "secret": secret}, 200)
	for _, p := range []string{"state", "export", "diagnostics"} {
		raw, _ := json.Marshal(b.call(t, p, nil, 200))
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatal("secret exposed", p)
		}
	}
	b.call(t, "save", object{"kind": "integration", "value": object{"name": "Unsafe", "endpoint": "https://account:pw@example.invalid"}}, 400)
	before := *b
	b.call(t, "logout", object{}, 200)
	before.call(t, "state", nil, 401)
}
func TestDemoOrchestration(t *testing.T) {
	b := rig(t, true)
	b.call(t, "session", nil, 200)
	b.call(t, "enroll/report", object{}, 403)
	x := object{"action": "shutdown", "systems": []string{"worker"}}
	b.call(t, "plan", x, 200)
	b.call(t, "execute", x, 400)
	x["dry_run"] = true
	b.call(t, "execute", x, 200)
	time.Sleep(500 * time.Millisecond)
	if len(b.a.world.CallLog()) != 0 {
		t.Fatal("dry run issued command")
	}
	b.call(t, "settings", object{"values": object{"automation.armed": true}, "confirm": "ARM"}, 200)
	x["dry_run"] = false
	x["confirm"] = "SHUTDOWN"
	// Armed actions are refused until fresh telemetry shows the domain online.
	for i := 0; i < 100 && b.a.sc.Suppressed([]string{"worker"}); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	res := b.call(t, "execute", x, 200)
	id := res["id"].(string)
	for i := 0; i < 80; i++ {
		j, e := engine.LoadJob(t.Context(), b.a.st, id)
		if e != nil {
			t.Fatal(e)
		}
		if j.State == engine.JobCompleted && len(b.a.world.CallLog()) == 1 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	j, _ := engine.LoadJob(t.Context(), b.a.st, id)
	t.Fatalf("job %v %+v", j.State, j.Steps)
}
func TestRateLimit(t *testing.T) {
	b := rig(t, false)
	for i := 0; i <= b.a.cfg.Int("auth.login_attempts"); i++ {
		v := b.call(t, "login", object{"username": "no-account"}, 400)
		if i == b.a.cfg.Int("auth.login_attempts") && !bytes.Contains([]byte(v["error"].(string)), []byte("too many")) {
			t.Fatal(v)
		}
	}
}

// owner completes first-run setup and returns a signed-in owner session.
func owner(t *testing.T, b *browser) object {
	t.Helper()
	raw, e := os.ReadFile(filepath.Join(b.a.st.Dir, "setup-token"))
	if e != nil {
		t.Fatal(e)
	}
	creds := object{"username": "owner", "password": token(), "token": string(bytes.TrimSpace(raw))}
	b.call(t, "setup", creds, 200)
	return creds
}

func TestConfigExportImportRoundTrip(t *testing.T) {
	src := rig(t, false)
	owner(t, src)
	secret := token()
	site := src.call(t, "save", object{"kind": "site", "value": object{"name": "Lab", "timezone": "Australia/Perth"}}, 200)
	siteID, _ := site["id"].(string)
	if siteID == "" {
		t.Fatalf("save returned %v", site)
	}
	src.call(t, "save", object{"kind": "integration", "value": object{"name": "Lab BMC", "type": "redfish", "endpoint": "https://bmc.example.invalid"}, "secret": secret}, 200)
	src.call(t, "save", object{"kind": "schedule", "value": object{"name": "Nightly", "shutdown_at": "23:00", "start_at": "07:00", "days": []bool{true, true, true, true, true, true, true}, "enabled": true, "warning_min": 30, "targets": object{"sites": []string{siteID}}}}, 200)
	exported := src.call(t, "export", nil, 200)
	raw, _ := json.Marshal(exported)
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatal("export contains a secret")
	}

	dst := rig(t, false)
	owner(t, dst)
	before, _ := json.Marshal(dst.call(t, "state", nil, 200)["schedules"])
	preview := dst.call(t, "import", object{"config": exported}, 200)
	if changes, _ := preview["changes"].([]any); len(changes) < 3 {
		t.Fatalf("preview %v", preview)
	}
	after, _ := json.Marshal(dst.call(t, "state", nil, 200)["schedules"])
	if !bytes.Equal(before, after) {
		t.Fatal("preview wrote records")
	}
	dst.call(t, "import", object{"config": exported, "apply": true}, 200)
	state := dst.call(t, "state", nil, 200)
	scheds, _ := state["schedules"].([]any)
	if len(scheds) != 1 {
		t.Fatalf("schedules after import: %v", state["schedules"])
	}
	if s := scheds[0].(map[string]any); s["armed"] == true || s["enabled"] == true {
		t.Fatalf("imported schedule is active: %v", s)
	}
	ints, _ := state["integrations"].([]any)
	if len(ints) != 1 || ints[0].(map[string]any)["has_secret"] == true {
		t.Fatalf("integration imported with a credential: %v", ints)
	}
	// Import only adds: a second apply is refused.
	dst.call(t, "import", object{"config": exported, "apply": true}, 400)
}

func TestSmartPlugOutletValidation(t *testing.T) {
	b := rig(t, true)
	b.call(t, "session", nil, 200)
	dom := b.call(t, "save", object{"kind": "domain", "value": object{"name": "Rack"}}, 200)
	o := b.call(t, "save", object{"kind": "outlet", "value": object{"name": "Strip", "domain_id": dom["id"], "source": "tapo", "host": "192.0.2.50", "device_id": "FORGED", "unverified_grace_min": 10}}, 200)
	if o["device_id"] != nil && o["device_id"] != "" {
		t.Fatalf("client-supplied device ID accepted: %v", o["device_id"])
	}
	// Cut cannot be enabled before the plug is connected and bound.
	o["commissioned"], o["cut_enabled"] = true, true
	b.call(t, "save", object{"kind": "outlet", "value": o, "confirm": "ARM"}, 400)
	b.call(t, "save", object{"kind": "outlet", "value": object{"name": "Bad", "domain_id": dom["id"], "source": "tapo", "host": "192.0.2.50/x"}}, 400)
	b.call(t, "save", object{"kind": "outlet", "value": object{"name": "Bad", "domain_id": dom["id"], "source": "kasa"}}, 400)
	b.call(t, "save", object{"kind": "outlet", "value": object{"name": "Bad", "domain_id": dom["id"], "source": "tapo", "unverified_grace_min": 500}}, 400)
	// Demo connect binds a device ID server-side; then commissioning works.
	sys := b.call(t, "save", object{"kind": "system", "value": object{"name": "NAS", "kind": "nas", "domain_id": dom["id"], "outlet_ids": []string{o["id"].(string)}}}, 200)
	_ = sys
	r := b.call(t, "power/plug", object{"plug": object{"id": o["id"], "source": "tapo", "host": "192.0.2.50", "username": "u@example.invalid", "password": "pw"}}, 200)
	bound := r["outlet"].(map[string]any)
	if bound["device_id"] == "" || bound["model"] != "P110M" {
		t.Fatalf("not bound: %v", bound)
	}
	bound["commissioned"], bound["cut_enabled"] = true, true
	b.call(t, "save", object{"kind": "outlet", "value": bound}, 400) // needs ARM
	saved := b.call(t, "save", object{"kind": "outlet", "value": bound, "confirm": "ARM"}, 200)
	if saved["device_id"] != bound["device_id"] {
		t.Fatal("binding lost on save")
	}
	// Changing the address drops the binding and the cut permission.
	bound["host"] = "192.0.2.51"
	moved := b.call(t, "save", object{"kind": "outlet", "value": bound, "confirm": "ARM"}, 200)
	if moved["device_id"] != nil && moved["device_id"] != "" || moved["cut_enabled"] == true || moved["commissioned"] == true {
		t.Fatalf("binding or cut survived an address change: %v", moved)
	}
	b.call(t, "delete", object{"kind": "system", "id": sys["id"]}, 200)
	b.call(t, "delete", object{"kind": "outlet", "id": o["id"]}, 200)
	if b.a.vault.Has(t.Context(), "outlet:"+o["id"].(string)) {
		t.Fatal("plug credentials not deleted with the outlet")
	}
}

func TestValidateBackupOnDataVolume(t *testing.T) {
	b := rig(t, true)
	b.call(t, "session", nil, 200)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	pass := token()
	file := b.call(t, "backup", object{"passphrase": pass}, 200)["file"]
	b.call(t, "restore", object{"passphrase": token(), "file": file}, 400)
	b.call(t, "restore", object{"passphrase": pass, "file": file}, 200)
	if files, err := filepath.Glob(filepath.Join(b.a.st.Dir, ".rackpilot-validate-*")); err != nil || len(files) != 0 {
		t.Fatalf("staging cleanup: %v %v", files, err)
	}
}

func TestSnapshotRetentionPreservesOperatorCopies(t *testing.T) {
	a := rig(t, true).a
	if _, err := a.cfg.Update(t.Context(), object{"backup.keep": float64(1)}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a.st.Dir, "backups")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(dir, "snapshot-manual.db")
	if err := os.WriteFile(copyPath, []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := a.snapshot(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 2 {
		t.Fatalf("initial snapshot: %v %v", files, err)
	}
	previous := filepath.Join(dir, files[0].Name())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	later := now.Add(30 * 24 * time.Hour)
	if err := a.snapshot(ctx, later); err == nil {
		t.Fatal("cancelled snapshot succeeded")
	}
	if _, err := os.Stat(previous); err != nil {
		t.Fatal("lost previous snapshot on failure", err)
	}
	if err := a.snapshot(t.Context(), later); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(previous); !os.IsNotExist(err) {
		t.Fatal("old snapshot not pruned", err)
	}
	if data, err := os.ReadFile(copyPath); err != nil || string(data) != "retained" {
		t.Fatal("operator copy changed", err)
	}
}
