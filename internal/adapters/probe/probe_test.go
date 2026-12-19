// SPDX-License-Identifier: Apache-2.0
package probe

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

func TestObserveShutdownSilence(t *testing.T) {
	old := netx.BlockLoopback.Swap(false)
	defer netx.BlockLoopback.Store(old)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/busy" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer s.Close()
	params := map[string]string{"type": "http", "target": s.Listener.Addr().String()}
	target := adapters.Target{Method: model.Method{Params: params}}
	check := func(path string, want model.PowerState) {
		t.Helper()
		params["path"] = path
		ev, err := Adapter{}.Observe(t.Context(), target)
		if err != nil || ev.Trusted || ev.State != want {
			t.Fatal(path, ev, err)
		}
	}
	check("/", model.StateOn)
	check("/busy", model.StateUnknown)
	check("invalid", model.StateUnknown)
	s.Close()
	check("/", model.StateUnreachable)
}
