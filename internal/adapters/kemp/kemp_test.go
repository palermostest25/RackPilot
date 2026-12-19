// SPDX-License-Identifier: Apache-2.0
package kemp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

func TestShutdownIsManualAndTestIsReadOnly(t *testing.T) {
	netx.BlockLoopback.Store(false)
	t.Cleanup(func() { netx.BlockLoopback.Store(true) })
	var requests []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
	}))
	defer srv.Close()
	target := adapters.Target{System: model.System{Name: "lb"}, Integration: &model.Integration{Endpoint: srv.URL, TLS: model.TLSConfig{PinSHA256: netx.Fingerprint(srv.Certificate().Raw)}}}
	_, err := Adapter{}.Shutdown(context.Background(), target)
	var manual *adapters.ManualError
	if !errors.As(err, &manual) || manual.Instructions == "" {
		t.Fatalf("want manual instructions, got %v", err)
	}
	res, err := Adapter{}.Test(context.Background(), target)
	if err != nil || !res.OK || len(res.Warnings) == 0 {
		t.Fatal(res, err)
	}
	if len(requests) != 1 || requests[0] != "GET /" {
		t.Fatalf("test made %v", requests)
	}
	if ev, err := (Adapter{}).Observe(context.Background(), target); err == nil || ev.State == model.StateOff {
		t.Fatal("appliance state must come from the hypervisor")
	}
}

func TestAPIShutdownAndAuthFailure(t *testing.T) {
	netx.BlockLoopback.Store(false)
	t.Cleanup(func() { netx.BlockLoopback.Store(true) })
	var requests []string
	apiEnabled := true
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		if r.URL.Path == "/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if !apiEnabled {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("Document is not accessible"))
			return
		}
		u, p, ok := r.BasicAuth()
		if !ok || u != "bal" || p != "secret-pass" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<Response stat="200" code="ok"><Success/></Response>`))
	}))
	defer srv.Close()

	pin := netx.Fingerprint(srv.Certificate().Raw)
	mk := func(pass string, allow bool) adapters.Target {
		params := map[string]string{}
		if allow {
			params["allow_api_shutdown"] = "true"
		}
		return adapters.Target{
			System:      model.System{Name: "lb"},
			Method:      model.Method{Type: model.MKemp, Params: params},
			Integration: &model.Integration{Endpoint: srv.URL, Username: "bal", TLS: model.TLSConfig{PinSHA256: pin}},
			Secret:      func(context.Context) (string, error) { return pass, nil },
		}
	}

	// Happy path: Test checks / and read-only /access/get, Shutdown calls /access/shutdown.
	res, err := Adapter{}.Test(context.Background(), mk("secret-pass", true))
	if err != nil || !res.OK {
		t.Fatalf("expected OK test, got %+v err=%v", res, err)
	}
	op, err := Adapter{}.Shutdown(context.Background(), mk("secret-pass", true))
	if err != nil || op.Detail == "" || !op.NoRetry {
		t.Fatalf("expected API shutdown OK, got %+v err=%v", op, err)
	}
	if len(requests) != 3 || requests[1] != "GET /access/get?param=hostname" || requests[2] != "GET /access/shutdown" {
		t.Fatalf("unexpected requests: %v", requests)
	}

	// Failure path: rejected credentials fail closed.
	if res, err := (Adapter{}).Test(context.Background(), mk("wrong", true)); err != nil || res.OK {
		t.Fatalf("expected failed auth test, got %+v err=%v", res, err)
	}
	if _, err := (Adapter{}).Shutdown(context.Background(), mk("wrong", true)); err == nil {
		t.Fatal("expected auth failure on shutdown")
	}

	// Failure path: disabled API returns error.
	apiEnabled = false
	if res, err := (Adapter{}).Test(context.Background(), mk("secret-pass", true)); err != nil || res.OK {
		t.Fatalf("expected disabled API test failure, got %+v err=%v", res, err)
	}
	if _, err := (Adapter{}).Shutdown(context.Background(), mk("secret-pass", true)); err == nil {
		t.Fatal("expected disabled API shutdown failure")
	}
}

func TestUncertainShutdownNeverRetries(t *testing.T) {
	old := netx.BlockLoopback.Swap(false)
	defer netx.BlockLoopback.Store(old)
	for _, kind := range []string{"dropped", "truncated", "server error"} {
		t.Run(kind, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch kind {
				case "dropped":
					panic(http.ErrAbortHandler)
				case "truncated":
					w.Header().Set("Content-Length", "200")
					_, _ = w.Write([]byte("<Response"))
				default:
					w.WriteHeader(http.StatusBadGateway)
				}
			}))
			defer srv.Close()
			target := adapters.Target{
				Method:      model.Method{Params: map[string]string{"allow_api_shutdown": "true"}},
				Integration: &model.Integration{Endpoint: srv.URL, Username: "operator", TLS: model.TLSConfig{PinSHA256: netx.Fingerprint(srv.Certificate().Raw)}},
				Secret:      func(context.Context) (string, error) { return "fixture", nil },
			}
			op, err := Adapter{}.Shutdown(t.Context(), target)
			if !op.NoRetry || !errors.Is(err, adapters.ErrAmbiguous) {
				t.Fatal(op, err)
			}
		})
	}
}
