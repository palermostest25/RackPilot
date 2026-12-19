// SPDX-License-Identifier: Apache-2.0
package redfish

import (
	"context"
	"encoding/json"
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

type bmc struct {
	mu      sync.Mutex
	power   string
	allowed []string
	resets  []string
	fail    bool
}

func (b *bmc) sent() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.resets...)
}

func fixture(t *testing.T, allowed ...string) (*bmc, adapters.Target) {
	t.Helper()
	netx.BlockLoopback.Store(false)
	t.Cleanup(func() { netx.BlockLoopback.Store(true) })
	b := &bmc{power: "On", allowed: allowed}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if u, p, ok := r.BasicAuth(); !ok || u != "operator" || p != "fixture-secret" {
			http.Error(w, "auth", 401)
			return
		}
		if b.fail {
			http.Error(w, "busy", 503)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /redfish/v1":
			fmt.Fprint(w, `{"RedfishVersion":"1.0.0","Product":"Example BMC"}`)
		case "GET /redfish/v1/Managers":
			fmt.Fprint(w, `{"Members":[{"@odata.id":"/redfish/v1/Managers/1"}]}`)
		case "GET /redfish/v1/Managers/1":
			fmt.Fprint(w, `{"FirmwareVersion":"2.80","Model":"Example BMC"}`)
		case "GET /redfish/v1/Systems":
			fmt.Fprint(w, `{"Members":[{"@odata.id":"/redfish/v1/Systems/1"}]}`)
		case "GET /redfish/v1/Systems/1":
			out, _ := json.Marshal(map[string]any{"Id": "1", "PowerState": b.power, "Model": "Example", "Manufacturer": "Example", "SerialNumber": "fixture-serial",
				"Actions": map[string]any{"#ComputerSystem.Reset": map[string]any{"target": "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset", "ResetType@Redfish.AllowableValues": b.allowed}}})
			w.Write(out)
		case "POST /redfish/v1/Systems/1/Actions/ComputerSystem.Reset":
			var body struct{ ResetType string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			b.resets = append(b.resets, body.ResetType)
			w.WriteHeader(204)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return b, adapters.Target{
		System:      model.System{Name: "host"},
		Integration: &model.Integration{Endpoint: srv.URL, Username: "operator", TLS: model.TLSConfig{PinSHA256: netx.Fingerprint(srv.Certificate().Raw)}},
		Secret:      func(context.Context) (string, error) { return "fixture-secret", nil },
	}
}

func TestGracefulShutdownWhenAdvertised(t *testing.T) {
	b, target := fixture(t, "On", "GracefulShutdown", "ForceOff")
	op, err := Adapter{}.Shutdown(t.Context(), target)
	if err != nil || op.NoRetry {
		t.Fatal(op, err)
	}
	if got := b.sent(); len(got) != 1 || got[0] != "GracefulShutdown" {
		t.Fatalf("sent %v", got)
	}
}

func TestILO4WithoutGracefulNeverForces(t *testing.T) {
	b, target := fixture(t, "On", "ForceOff", "ForceRestart", "Nmi", "PushPowerButton")
	if _, err := (Adapter{}).Shutdown(t.Context(), target); !errors.Is(err, adapters.ErrUnsupported) {
		t.Fatalf("want ErrUnsupported, got %v", err)
	}
	if got := b.sent(); len(got) != 0 {
		t.Fatalf("sent %v without opt-in", got)
	}
	target.Method.Params = map[string]string{"allow_push_button": "true"}
	op, err := Adapter{}.Shutdown(t.Context(), target)
	if err != nil || !op.NoRetry {
		t.Fatal("push button must be NoRetry", op, err)
	}
	if got := b.sent(); len(got) != 1 || got[0] != "PushPowerButton" {
		t.Fatalf("sent %v", got)
	}
	res, err := Adapter{}.Test(t.Context(), target)
	if err != nil || !res.OK || len(res.Warnings) == 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestObserveAndStart(t *testing.T) {
	b, target := fixture(t, "On", "GracefulShutdown")
	ev, err := Adapter{}.Observe(t.Context(), target)
	if err != nil || ev.State != model.StateOn || !ev.Trusted {
		t.Fatal(ev, err)
	}
	if op, err := (Adapter{}).Start(t.Context(), target); err != nil || !op.Noop {
		t.Fatal("start on a running host must be a no-op", op, err)
	}
	b.mu.Lock()
	b.power = "Off"
	b.mu.Unlock()
	if op, err := (Adapter{}).Shutdown(t.Context(), target); err != nil || !op.Noop {
		t.Fatal("shutdown of an off host must be a no-op", op, err)
	}
	if _, err := (Adapter{}).Start(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	if got := b.sent(); len(got) != 1 || got[0] != "On" {
		t.Fatalf("sent %v", got)
	}
}

func TestUnreachableIsNotOff(t *testing.T) {
	b, target := fixture(t, "On", "GracefulShutdown")
	b.mu.Lock()
	b.fail = true
	b.mu.Unlock()
	ev, err := Adapter{}.Observe(t.Context(), target)
	if err == nil || ev.State != model.StateUnknown || ev.Trusted {
		t.Fatal("BMC error reported as trusted off", ev, err)
	}
}

func TestPinMismatchRefused(t *testing.T) {
	_, target := fixture(t, "On", "GracefulShutdown")
	target.Integration.TLS.PinSHA256 = "00"
	if ev, err := (Adapter{}).Observe(t.Context(), target); err == nil || ev.State == model.StateOn {
		t.Fatal("pin mismatch accepted", ev)
	}
	target.Integration.Endpoint = "http://bmc.invalid"
	if _, err := (Adapter{}).Shutdown(t.Context(), target); err == nil {
		t.Fatal("plain HTTP accepted")
	}
}
