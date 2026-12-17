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
