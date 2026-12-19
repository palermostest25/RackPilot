// SPDX-License-Identifier: Apache-2.0
package truenas

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

type nas struct {
	mu      sync.Mutex
	version string
	jobs    string
	posts   []string
}

func fixture(t *testing.T) (*nas, adapters.Target) {
	t.Helper()
	netx.BlockLoopback.Store(false)
	t.Cleanup(func() { netx.BlockLoopback.Store(true) })
	n := &nas{version: "TrueNAS-SCALE-24.10.2", jobs: "[]"}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		defer n.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer fixture-key" {
			http.Error(w, "denied", 401)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2.0/system/info":
			fmt.Fprintf(w, `{"version":%q,"hostname":"nas","uptime_seconds":1234}`, n.version)
		case "GET /api/v2.0/core/get_jobs":
			if r.URL.Query().Get("state") != "RUNNING" {
				t.Error("job filter missing")
			}
			fmt.Fprint(w, n.jobs)
		case "POST /api/v2.0/system/shutdown":
			b, _ := io.ReadAll(r.Body)
			n.posts = append(n.posts, string(b))
			fmt.Fprint(w, "42")
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return n, adapters.Target{
		System:      model.System{Name: "nas"},
		Integration: &model.Integration{Endpoint: srv.URL, TLS: model.TLSConfig{PinSHA256: netx.Fingerprint(srv.Certificate().Raw)}},
		Secret:      func(context.Context) (string, error) { return "fixture-key", nil },
	}
}

func TestShutdownBlockedByRunningJobs(t *testing.T) {
	n, target := fixture(t)
	n.jobs = `[{"id":7,"method":"pool.scrub.scrub","state":"RUNNING"},{"id":8,"method":"core.ping","state":"RUNNING"}]`
	if _, err := (Adapter{}).Shutdown(context.Background(), target); err == nil {
		t.Fatal("shutdown issued during a scrub")
	}
	if len(n.posts) != 0 {
		t.Fatal("shutdown posted")
	}
	n.jobs = `[]`
	op, err := Adapter{}.Shutdown(context.Background(), target)
	if err != nil || op.Ref != "42" || !op.NoRetry {
		t.Fatal(op, err)
	}
	if len(n.posts) != 1 || n.posts[0] != "{}" {
		t.Fatalf("24.x body %v", n.posts)
	}
}

func TestShutdownVersionGate(t *testing.T) {
	n, target := fixture(t)
	n.version = "TrueNAS-25.04.1"
	if _, err := (Adapter{}).Shutdown(context.Background(), target); err != nil {
		t.Fatal(err)
	}
	if n.posts[0] != `{"reason":"RackPilot graceful shutdown"}` {
		t.Fatalf("25.x body %v", n.posts)
	}
	n.version = "TrueNAS-26.10.0"
	if _, err := (Adapter{}).Shutdown(context.Background(), target); !errors.Is(err, adapters.ErrUnsupported) {
		t.Fatalf("unverified version must be refused, got %v", err)
	}
	res, _ := Adapter{}.Test(context.Background(), target)
	if !res.OK || len(res.Warnings) == 0 {
		t.Fatalf("%+v", res)
	}
}

func TestObserveUnreachableIsNotOff(t *testing.T) {
	_, target := fixture(t)
	target.Secret = func(context.Context) (string, error) { return "wrong", nil }
	ev, err := Adapter{}.Observe(context.Background(), target)
	if err == nil || ev.State != model.StateUnknown || ev.Trusted {
		t.Fatal(ev, err)
	}
	if _, err := (Adapter{}).Start(context.Background(), target); !errors.Is(err, adapters.ErrUnsupported) {
		t.Fatal(err)
	}
}
