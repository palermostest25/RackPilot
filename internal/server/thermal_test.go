// SPDX-License-Identifier: Apache-2.0
package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/palermostest25/RackPilot/internal/netx"
)

// Fan Control is display only: roles, trust, a revoked token, and no power job whatever it says.
func TestThermalPanel(t *testing.T) {
	old := netx.BlockLoopback.Swap(false)
	defer netx.BlockLoopback.Store(old)
	var status atomic.Int32
	status.Store(200)
	fan := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v1/thermal" || r.Header.Get("Authorization") != "Bearer fc_example" {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(int(status.Load()))
		w.Write([]byte(`{"schema":"fan-control.thermal/v1","servers":[{"id":"rack-1u","name":"Rack 1U","last_sample_at":null,"hottest_cpu_celsius":99,"health":"critical","faults":["Fan 1 failed"],"fans":[],"later":true}]}`))
	}))
	defer fan.Close()

	b := rig(t, false)
	raw, _ := os.ReadFile(filepath.Join(b.a.st.Dir, "setup-token"))
	b.call(t, "setup", object{"username": "owner", "password": token(), "token": string(bytes.TrimSpace(raw))}, 200)
	viewer := object{"username": "audit", "password": token(), "role": "viewer"}
	b.call(t, "user", viewer, 200)
	v := &browser{a: b.a, origin: b.origin}
	v.call(t, "thermal/state", nil, 401)
	v.call(t, "login", viewer, 200)

	pin := netx.Fingerprint(fan.Certificate().Raw)
	cfg := object{"url": fan.URL, "token": "fc_example", "tls": object{"pin_sha256": pin}, "hosts": object{"sys1": "rack-1u"}}
	v.call(t, "thermal/config", cfg, 403)
	b.call(t, "thermal/config", object{"url": fan.URL, "token": "fc_example"}, 400) // an unknown certificate
	b.call(t, "thermal/config", object{"url": strings.Replace(fan.URL, "https", "http", 1), "token": "fc_example"}, 400)
	b.call(t, "thermal/config", object{"url": fan.URL, "token": "wrong", "tls": object{"pin_sha256": pin}}, 400)
	b.call(t, "thermal/config", cfg, 200)
	got := v.call(t, "thermal/state", nil, 200)
	if len(got["servers"].([]any)) != 1 || got["stale"] != false || got["hosts"].(object)["sys1"] != "rack-1u" {
		t.Fatalf("state %v", got)
	}
	if got["token"] != nil {
		t.Fatal("token returned")
	}
	delete(cfg, "token")
	b.call(t, "thermal/config", cfg, 200) // the token is kept
	moved := object{"url": "https://other.example.invalid", "tls": object{"pin_sha256": pin}}
	b.call(t, "thermal/config", moved, 400) // but never sent to another address
	status.Store(401)
	b.call(t, "thermal/config", cfg, 400)
	b.call(t, "thermal/config", object{"url": ""}, 200)
	if got := v.call(t, "thermal/state", nil, 200); got["url"] != "" || len(got["servers"].([]any)) != 0 {
		t.Fatalf("not removed: %v", got)
	}
	b.a.st.DB.Exec("UPDATE sessions SET reauth_at=0")
	b.call(t, "thermal/config", object{"url": ""}, 428)
	var jobs int
	if err := b.a.st.DB.QueryRow("SELECT count(*) FROM jobs").Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("a critical temperature made a job: %d %v", jobs, err)
	}
}

func TestThermalRemovalAndDemo(t *testing.T) {
	b := rig(t, false)
	raw, _ := os.ReadFile(filepath.Join(b.a.st.Dir, "setup-token"))
	b.call(t, "setup", object{"username": "owner", "password": token(), "token": string(bytes.TrimSpace(raw))}, 200)
	b.call(t, "thermal/config", object{"url": ""}, 200)
	d := rig(t, true)
	d.call(t, "session", nil, 200)
	d.call(t, "thermal/config", object{"url": "https://fans.example.invalid", "token": "x"}, 403)
}
