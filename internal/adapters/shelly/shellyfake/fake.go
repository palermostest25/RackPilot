// SPDX-License-Identifier: Apache-2.0

// Package shellyfake is an in-process Shelly Gen2 device for tests.
package shellyfake

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// Device is a fake single-channel Shelly plug.
type Device struct {
	Server   *httptest.Server
	ID       string
	Password string // empty disables authentication
	mu       sync.Mutex
	on       bool
	Calls    []string
}

// New starts a fake device.
func New(password string, on bool) *Device {
	d := &Device{ID: "shellyplusplugs-0200005e0053", Password: password, on: on}
	d.Server = httptest.NewServer(http.HandlerFunc(d.serve))
	return d
}

// Addr returns host:port.
func (d *Device) Addr() string { return strings.TrimPrefix(d.Server.URL, "http://") }

// Close stops the server.
func (d *Device) Close() { d.Server.Close() }

// On reports the relay state.
func (d *Device) On() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.on }

func hash(s string) string { b := sha256.Sum256([]byte(s)); return hex.EncodeToString(b[:]) }

func field(h, k string) string {
	for _, p := range strings.Split(strings.TrimPrefix(h, "Digest "), ",") {
		a, b, ok := strings.Cut(strings.TrimSpace(p), "=")
		if ok && a == k {
			return strings.Trim(b, `"`)
		}
	}
	return ""
}

func (d *Device) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if r.URL.Path != "/rpc" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	if d.Password != "" {
		a := r.Header.Get("Authorization")
		const nonce = "1700000000"
		ok := false
		if strings.HasPrefix(a, "Digest ") && field(a, "nonce") == nonce && field(a, "username") == "admin" {
			ha1 := hash("admin:" + d.ID + ":" + d.Password)
			ha2 := hash("POST:" + field(a, "uri"))
			ok = field(a, "response") == hash(ha1+":"+nonce+":"+field(a, "nc")+":"+field(a, "cnonce")+":auth:"+ha2)
		}
		if !ok {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Digest qop="auth", realm="%s", nonce="%s", algorithm=SHA-256`, d.ID, nonce))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	var req struct {
		ID     int             `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	_ = json.Unmarshal(b, &req)
	d.Calls = append(d.Calls, req.Method)
	var result any
	switch req.Method {
	case "Shelly.GetDeviceInfo":
		result = map[string]any{"id": d.ID, "model": "SNPL-00112EU", "mac": "02005E005301", "gen": 2, "ver": "1.0.0", "auth_en": d.Password != ""}
	case "Switch.GetStatus":
		p := 0.0
		if d.on {
			p = 37.5
		}
		result = map[string]any{"id": 0, "output": d.on, "apower": p, "aenergy": map[string]any{"total": 1234.5}}
	case "Switch.Set":
		var p struct {
			On *bool `json:"on"`
		}
		if json.Unmarshal(req.Params, &p) != nil || p.On == nil {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": req.ID, "error": map[string]any{"code": -103, "message": "bad on"}})
			return
		}
		result = map[string]any{"was_on": d.on}
		d.on = *p.On
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"id": req.ID, "error": map[string]any{"code": -114, "message": "no method"}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"id": req.ID, "result": result})
}
