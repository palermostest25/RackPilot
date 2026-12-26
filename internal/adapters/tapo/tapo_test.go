// SPDX-License-Identifier: Apache-2.0

package tapo_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/palermostest25/RackPilot/internal/adapters/tapo"
	"github.com/palermostest25/RackPilot/internal/adapters/tapo/tapofake"
	"github.com/palermostest25/RackPilot/internal/netx"
)

func TestMain(m *testing.M) {
	netx.BlockLoopback.Store(false)
	m.Run()
}

func TestKLAPInfoSwitchEnergy(t *testing.T) {
	ctx := context.Background()
	f := tapofake.New("owner@example.invalid", "correct horse", true)
	defer f.Close()
	c, err := tapo.New(ctx, f.Addr(), "owner@example.invalid", "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	i, err := c.Info(ctx)
	if err != nil || i.DeviceID != f.DeviceID || i.Model != "P110M" || !i.On || i.Nickname != "Rack plug" {
		t.Fatalf("info %+v %v", i, err)
	}
	e, err := c.Energy(ctx)
	if err != nil || e.PowerW != 42.5 || e.TodayWh != 512 {
		t.Fatalf("energy %+v %v", e, err)
	}
	if err := c.Switch(ctx, false); err != nil || f.On() {
		t.Fatalf("switch off: %v on=%v", err, f.On())
	}
	if e, _ := c.Energy(ctx); e.PowerW != 0 {
		t.Fatalf("power after off %v", e.PowerW)
	}
	if err := c.Switch(ctx, true); err != nil || !f.On() {
		t.Fatalf("switch on: %v", err)
	}
	for _, m := range f.Methods() {
		if !slices.Contains([]string{"get_device_info", "get_energy_usage", "set_device_info"}, m) {
			t.Fatalf("unexpected method %s", m)
		}
	}
}

func TestKLAPWrongPasswordAndUnsupported(t *testing.T) {
	ctx := context.Background()
	f := tapofake.New("owner@example.invalid", "right", true)
	defer f.Close()
	c, _ := tapo.New(ctx, f.Addr(), "owner@example.invalid", "wrong")
	if _, err := c.Info(ctx); !errors.Is(err, tapo.ErrAuth) {
		t.Fatalf("want auth error, got %v", err)
	}
	if len(f.Methods()) != 0 {
		t.Fatal("request sent without a session")
	}
	f.Unsupported = true
	c2, _ := tapo.New(ctx, f.Addr(), "owner@example.invalid", "right")
	if _, err := c2.Info(ctx); !errors.Is(err, tapo.ErrUnsupported) {
		t.Fatalf("want unsupported, got %v", err)
	}
	f.Unsupported = false
	f.HandshakeStatus = 403
	c3, _ := tapo.New(ctx, f.Addr(), "owner@example.invalid", "right")
	if _, err := c3.Info(ctx); !errors.Is(err, tapo.ErrUnsupported) {
		t.Fatalf("want HTTP 403 handshake to trigger TPAP fallback (ErrUnsupported on KLAP-only fake), got %v", err)
	}
}

func TestKLAPSessionExpiryRehandshakes(t *testing.T) {
	ctx := context.Background()
	f := tapofake.New("u@example.invalid", "p", false)
	defer f.Close()
	c, _ := tapo.New(ctx, f.Addr(), "u@example.invalid", "p")
	if _, err := c.Info(ctx); err != nil {
		t.Fatal(err)
	}
	f.ExpireNext = true
	if _, err := c.Info(ctx); err != nil {
		t.Fatalf("expected transparent re-handshake: %v", err)
	}
	f.ExpireNext = true
	if err := c.Switch(ctx, true); err == nil || f.On() || slices.Contains(f.Methods(), "set_device_info") {
		t.Fatal("replayed switch after session expiry")
	}
}

func TestResolveRefusesPublicAndMetadata(t *testing.T) {
	ctx := context.Background()
	for _, h := range []string{"8.8.8.8", "169.254.169.254", "203.0.113.5:80", "", "a b", "192.0.2.1/x", "10.0.0.1:0"} {
		if _, err := tapo.Resolve(ctx, h); err == nil {
			t.Fatalf("%q accepted", h)
		}
	}
	if a, err := tapo.Resolve(ctx, "192.168.50.20"); err != nil || a != "192.168.50.20:80" {
		t.Fatalf("private address refused: %v %v", a, err)
	}
}

func TestCredentialsRoundTrip(t *testing.T) {
	u, p, err := tapo.ParseCredentials(tapo.Credentials("a@example.invalid", "p\"w"))
	if err != nil || u != "a@example.invalid" || p != "p\"w" {
		t.Fatal(u, p, err)
	}
	if _, _, err := tapo.ParseCredentials("{}"); err == nil {
		t.Fatal("empty credentials accepted")
	}
}

func TestMissingPlugEvidence(t *testing.T) {
	for _, field := range []string{"device_on", "current_power"} {
		f := tapofake.New("owner@example.invalid", "p", true)
		defer f.Close()
		f.OmitField = field
		c, err := tapo.New(t.Context(), f.Addr(), "owner@example.invalid", "p")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if field == "device_on" {
			_, err = c.Info(t.Context())
		} else {
			_, err = c.Energy(t.Context())
		}
		if err == nil {
			t.Fatal("accepted missing", field)
		}
	}
}
