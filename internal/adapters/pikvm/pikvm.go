// SPDX-License-Identifier: Apache-2.0

// Package pikvm uses the official PiKVM API ATX endpoints (GET /api/atx,
// POST /api/atx/power?action=on|off) with X-KVMD-User/X-KVMD-Passwd
// headers. off_hard and reset_hard are never sent. DIY V2 builds may have no
// ATX board; capability detection reports that. Accounts with 2FA enabled
// require the TOTP code appended to the password and are not supported for
// unattended use.
package pikvm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

// Adapter implements adapters.Adapter for PiKVM ATX.
type Adapter struct{}

// Type implements adapters.Adapter.
func (Adapter) Type() model.MethodType { return model.MPiKVM }

type atx struct {
	Enabled bool  `json:"enabled"`
	Busy    *bool `json:"busy"`
	Leds    struct {
		Power *bool `json:"power"`
		HDD   bool  `json:"hdd"`
	} `json:"leds"`
}

func call(ctx context.Context, t adapters.Target, method, path string, out any) error {
	if t.Integration == nil {
		return adapters.ErrNotConfigured
	}
	u, err := netx.HTTPSOrigin(t.Integration.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("PiKVM endpoint must be https://pikvm-host")
	}
	hc, err := netx.DeviceClient(t.Integration.TLS, u.Hostname(), 15*time.Second)
	if err != nil {
		return err
	}
	pass, err := t.Credential(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(t.Integration.Endpoint, "/")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-KVMD-User", t.Integration.Username)
	req.Header.Set("X-KVMD-Passwd", pass)
	req.Header.Set("Cache-Control", "no-cache")
	defer hc.CloseIdleConnections()
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := netx.ReadBody(resp.Body, 1<<20)
	if err != nil {
		return err
	}
	if resp.StatusCode == 403 || resp.StatusCode == 401 {
		return errors.New("PiKVM rejected the credentials (2FA accounts are not supported for automation)")
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("PiKVM %s %s: %d", method, path, resp.StatusCode)
	}
	{
		var env struct {
			OK     bool            `json:"ok"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(b, &env); err != nil {
			return err
		}
		if !env.OK {
			return errors.New("PiKVM rejected the ATX request")
		}
		if out != nil {
			return json.Unmarshal(env.Result, out)
		}
	}
	return nil
}

func state(ctx context.Context, t adapters.Target) (*atx, error) {
	var a atx
	if err := call(ctx, t, http.MethodGet, "/api/atx", &a); err != nil {
		return nil, err
	}
	if a.Enabled && (a.Leds.Power == nil || a.Busy == nil) {
		return nil, errors.New("incomplete ATX status")
	}
	return &a, nil
}

// Observe reads the power LED. The LED shows motherboard power, not clean OS
// shutdown; it is trusted only when the method was commissioned.
func (Adapter) Observe(ctx context.Context, t adapters.Target) (model.Evidence, error) {
	a, err := state(ctx, t)
	if err != nil {
		return adapters.Ev(t, netx.APIAvailability(err), false, err.Error()), err
	}
	if !a.Enabled {
		return adapters.Ev(t, model.StateUnknown, false, "ATX is disabled/not wired on this PiKVM"), adapters.ErrUnsupported
	}
	if *a.Busy {
		return adapters.Ev(t, model.StateUnknown, false, "ATX is busy"), adapters.ErrAmbiguous
	}
	if *a.Leds.Power {
		return adapters.Ev(t, model.StateOn, t.Method.Commissioned, "PiKVM power LED on"), nil
	}
	return adapters.Ev(t, model.StateOff, t.Method.Commissioned, "PiKVM power LED off"), nil
}

// Shutdown sends a short power-button press only with explicit opt-in.
func (Adapter) Shutdown(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	if t.Param("allow_soft_off") != "true" {
		return adapters.OpRef{}, fmt.Errorf("%w: short-press shutdown via ATX is opt-in (enable 'allow_soft_off' after commissioning)", adapters.ErrUnsupported)
	}
	a, err := state(ctx, t)
	if err != nil {
		return adapters.OpRef{}, err
	}
	if a.Enabled && *a.Busy {
		return adapters.OpRef{}, adapters.ErrAmbiguous
	}
	if !a.Enabled {
		return adapters.OpRef{}, fmt.Errorf("%w: ATX not available", adapters.ErrUnsupported)
	}
	if !*a.Leds.Power {
		return adapters.OpRef{Noop: true, Detail: "power LED already off"}, nil
	}

	if err := call(ctx, t, http.MethodPost, "/api/atx/power?action=off", nil); err != nil {
		return adapters.OpRef{NoRetry: true}, fmt.Errorf("%w: %v", adapters.ErrAmbiguous, err)
	}
	return adapters.OpRef{Detail: "ATX short press (soft off) sent; not retried", NoRetry: true}, nil
}

// Start uses action=on, which PiKVM documents as doing nothing if already on.
func (Adapter) Start(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	a, err := state(ctx, t)
	if err != nil {
		return adapters.OpRef{}, err
	}
	if a.Enabled && *a.Busy {
		return adapters.OpRef{}, adapters.ErrAmbiguous
	}
	if !a.Enabled {
		return adapters.OpRef{}, fmt.Errorf("%w: ATX not available", adapters.ErrUnsupported)
	}
	if *a.Leds.Power {
		return adapters.OpRef{Noop: true, Detail: "power LED already on"}, nil
	}
	if err := call(ctx, t, http.MethodPost, "/api/atx/power?action=on", nil); err != nil {
		return adapters.OpRef{NoRetry: true}, fmt.Errorf("%w: %v", adapters.ErrAmbiguous, err)
	}
	return adapters.OpRef{NoRetry: true, Detail: "ATX power on sent"}, nil
}

// Poll is unsupported.
func (Adapter) Poll(context.Context, adapters.Target, adapters.OpRef) (adapters.OpStatus, error) {
	return adapters.OpStatus{}, adapters.ErrUnsupported
}

// Test reads ATX state.
func (Adapter) Test(ctx context.Context, t adapters.Target) (adapters.TestResult, error) {
	a, err := state(ctx, t)
	if err != nil {
		return adapters.TestResult{Message: err.Error()}, nil
	}
	if !a.Enabled {
		return adapters.TestResult{OK: true, Message: "PiKVM reachable; ATX is disabled or not wired (common on DIY V2). KVM functions are unaffected.", Capabilities: []model.Capability{adapters.Cap("atx", false, true, "/api/atx", "not enabled")}}, nil
	}
	return adapters.TestResult{OK: true, Message: fmt.Sprintf("ATX enabled, power LED %v", *a.Leds.Power), Capabilities: []model.Capability{
		adapters.Cap("observe_led", true, true, "/api/atx", "LED ≠ clean OS shutdown"),
		adapters.Cap("power_on", true, true, "action=on", ""),
		adapters.Cap("soft_off", true, false, "action=off", "short press; opt-in"),
		adapters.Cap("hard_off", false, false, "rackpilot policy", "long press never used"),
	}}, nil
}
