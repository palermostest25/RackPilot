// SPDX-License-Identifier: Apache-2.0
package pikvm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

type kvmd struct {
	mu      sync.Mutex
	enabled bool
	power   bool
	busy    bool
	posts   []string
}

func fixture(t *testing.T) (*kvmd, adapters.Target) {
	t.Helper()
	netx.BlockLoopback.Store(false)
	t.Cleanup(func() { netx.BlockLoopback.Store(true) })
	k := &kvmd{enabled: true, power: true}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k.mu.Lock()
		defer k.mu.Unlock()
		if r.Header.Get("X-KVMD-User") != "admin" || r.Header.Get("X-KVMD-Passwd") != "fixture-secret" {
			http.Error(w, `{"ok":false}`, 403)
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/atx":
			fmt.Fprintf(w, `{"ok":true,"result":{"enabled":%v,"busy":%v,"leds":{"power":%v,"hdd":false}}}`, k.enabled, k.busy, k.power)
		case r.Method == "POST" && r.URL.Path == "/api/atx/power":
			action := r.URL.Query().Get("action")
			k.posts = append(k.posts, action)
			if action != "on" && action != "off" {
				t.Errorf("unsafe ATX action %q", action)
			}
			fmt.Fprint(w, `{"ok":true,"result":{}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return k, adapters.Target{
		System:      model.System{Name: "desktop"},
		Method:      model.Method{Commissioned: true},
		Integration: &model.Integration{Endpoint: srv.URL, Username: "admin", TLS: model.TLSConfig{PinSHA256: netx.Fingerprint(srv.Certificate().Raw)}},
		Secret:      func(context.Context) (string, error) { return "fixture-secret", nil },
	}
}

func TestSoftOffIsOptIn(t *testing.T) {
	k, target := fixture(t)
	ctx := context.Background()
	if _, err := (Adapter{}).Shutdown(ctx, target); !errors.Is(err, adapters.ErrUnsupported) {
		t.Fatalf("want opt-in refusal, got %v", err)
	}
	target.Method.Params = map[string]string{"allow_soft_off": "true"}
	op, err := Adapter{}.Shutdown(ctx, target)
	if err != nil || !op.NoRetry {
		t.Fatal(op, err)
	}
	if len(k.posts) != 1 || k.posts[0] != "off" {
		t.Fatal(k.posts)
	}
}

func TestObserveStartAndBusy(t *testing.T) {
	k, target := fixture(t)
	ctx := context.Background()
	ev, err := Adapter{}.Observe(ctx, target)
	if err != nil || ev.State != model.StateOn || !ev.Trusted {
		t.Fatal(ev, err)
	}
	if op, err := (Adapter{}).Start(ctx, target); err != nil || !op.Noop {
		t.Fatal(op, err)
	}
	k.mu.Lock()
	k.power, k.busy = false, true
	k.mu.Unlock()
	if _, err := (Adapter{}).Start(ctx, target); !errors.Is(err, adapters.ErrAmbiguous) {
		t.Fatalf("busy ATX must be ambiguous, got %v", err)
	}
	k.mu.Lock()
	k.busy = false
	k.mu.Unlock()
	if _, err := (Adapter{}).Start(ctx, target); err != nil {
		t.Fatal(err)
	}
	if len(k.posts) != 1 || k.posts[0] != "on" {
		t.Fatal(k.posts)
	}
	target.Method.Commissioned = false
	if ev, _ := (Adapter{}).Observe(ctx, target); ev.Trusted {
		t.Fatal("uncommissioned LED evidence must not be trusted")
	}
}

func TestDisabledATXAndBadCredentials(t *testing.T) {
	k, target := fixture(t)
	k.mu.Lock()
	k.enabled = false
	k.mu.Unlock()
	res, err := Adapter{}.Test(context.Background(), target)
	if err != nil || !res.OK || res.Capabilities[0].Supported {
		t.Fatal(res, err)
	}
	target.Secret = func(context.Context) (string, error) { return "wrong", nil }
	if ev, err := (Adapter{}).Observe(context.Background(), target); err == nil || ev.State != model.StateUnknown {
		t.Fatal(ev, err)
	}
}
