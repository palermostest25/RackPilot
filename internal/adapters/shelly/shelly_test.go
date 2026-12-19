// SPDX-License-Identifier: Apache-2.0

package shelly_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/palermostest25/RackPilot/internal/adapters/shelly"
	"github.com/palermostest25/RackPilot/internal/adapters/shelly/shellyfake"
	"github.com/palermostest25/RackPilot/internal/netx"
)

func TestMain(m *testing.M) {
	netx.BlockLoopback.Store(false)
	m.Run()
}

func TestShellyDigestInfoSwitch(t *testing.T) {
	ctx := context.Background()
	d := shellyfake.New("s3cret", true)
	defer d.Close()
	c, err := shelly.New(ctx, d.Addr(), "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	i, err := c.Info(ctx)
	if err != nil || i.ID != d.ID || i.Gen != 2 {
		t.Fatalf("%+v %v", i, err)
	}
	st, err := c.Status(ctx, 0)
	if err != nil || !st.Output || !st.Metered || st.PowerW != 37.5 {
		t.Fatalf("%+v %v", st, err)
	}
	if err := c.Switch(ctx, 0, false); err != nil || d.On() {
		t.Fatalf("off: %v", err)
	}
	bad, _ := shelly.New(ctx, d.Addr(), "nope")
	if _, err := bad.Info(ctx); !errors.Is(err, shelly.ErrAuth) {
		t.Fatalf("want auth error, got %v", err)
	}
	none, _ := shelly.New(ctx, d.Addr(), "")
	if err := none.Switch(ctx, 0, true); !errors.Is(err, shelly.ErrAuth) || d.On() {
		t.Fatalf("switched without password: %v", err)
	}
}

func TestShellyNoAuth(t *testing.T) {
	ctx := context.Background()
	d := shellyfake.New("", false)
	defer d.Close()
	c, _ := shelly.New(ctx, d.Addr(), "")
	if err := c.Switch(ctx, 0, true); err != nil || !d.On() {
		t.Fatalf("on: %v", err)
	}
}

func TestSwitchEvidence(t *testing.T) {
	for _, tc := range []struct {
		body           string
		valid, metered bool
	}{
		{`{"id":1,"result":{"id":0,"output":false,"apower":0}}`, true, true},
		{`{"id":1,"result":{"id":0,"output":false}}`, true, false},
		{`{"id":1,"result":{"id":0,"output":false,"apower":-1}}`, true, false},
		{`{"id":1,"result":{"id":0,"apower":0}}`, false, false},
		{`{"id":1,"result":{"id":1,"output":false}}`, false, false},
		{`{"id":2,"result":{"id":0,"output":false}}`, false, false},
		{`{"id":1,"result":null}`, false, false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.body) }))
		c, err := shelly.New(t.Context(), s.Listener.Addr().String(), "")
		if err != nil {
			s.Close()
			t.Fatal(err)
		}
		st, err := c.Status(t.Context(), 0)
		c.Close()
		s.Close()
		if (err == nil) != tc.valid || st.Metered != tc.metered {
			t.Fatal(tc, st, err)
		}
	}
}
