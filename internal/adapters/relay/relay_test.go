// SPDX-License-Identifier: Apache-2.0
package relay

import (
	"errors"
	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestLocalPulse(t *testing.T) {
	ctx := t.Context()
	target := adapters.Target{Method: model.Method{Type: model.MRelay, Commissioned: true, Params: map[string]string{"pin": "3", "channel": "Storage"}}}
	calls := 0
	fail, duplicate := false, false
	a := Adapter{transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "127.0.0.1:8788" {
			t.Fatal("wrong destination")
		}
		body := `{"connected":true,"firmware":"RELAYCTL_V2 UNO D2-D12","channels":[{"pin":3,"name":"Storage","enabled":true,"momentary_ms":500}]}`
		if duplicate {
			body = strings.Replace(body, "]}", `,{"pin":3,"name":"Other","enabled":true,"momentary_ms":500}]}`, 1)
		}
		if r.Method == "POST" {
			calls++
			b, _ := io.ReadAll(r.Body)
			if r.URL.Path != "/api/channels/3/press" || string(b) != `{"duration_ms":500}` {
				t.Fatal("unexpected request")
			}
			if fail {
				return nil, io.EOF
			}
			body = `{"pin":3,"name":"Storage","duration_ms":500,"status":"completed"}`
		} else if r.Method != "GET" || r.URL.Path != "/api/status" {
			t.Fatal("unexpected status request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	if result, _ := a.Test(ctx, target); !result.OK || calls != 0 {
		t.Fatal("failed status")
	}
	if _, err := a.Start(ctx, target); err == nil {
		t.Fatal("missing authorization")
	}
	target.RelayStartAuthorized = true
	target.Method.Params["channel"] = "Other"
	if _, err := a.Start(ctx, target); err == nil || calls != 0 {
		t.Fatal("wrong channel")
	}
	target.Method.Params["channel"] = "Storage"
	duplicate = true
	if op, err := a.Start(ctx, target); err == nil || !op.NoRetry || calls != 0 {
		t.Fatal("pressed ambiguous pin")
	}
	duplicate = false
	if op, err := a.Start(ctx, target); err != nil || !op.NoRetry || calls != 1 {
		t.Fatal(err)
	}
	fail = true
	if op, err := a.Start(ctx, target); !errors.Is(err, adapters.ErrAmbiguous) || !op.NoRetry || calls != 2 {
		t.Fatal("ambiguous retry")
	}
	if _, err := a.Shutdown(ctx, target); !errors.Is(err, adapters.ErrUnsupported) {
		t.Fatal("shutdown permitted")
	}
}
