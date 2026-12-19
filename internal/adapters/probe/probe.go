// SPDX-License-Identifier: Apache-2.0

// Package probe provides typed TCP/HTTP(S) reachability checks. Reachable
// means "on"; unreachable is reported as unreachable, never as off.
package probe

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

// Check runs one probe.
func Check(ctx context.Context, p model.Probe) error {
	to := time.Duration(p.TimeoutSec) * time.Second
	if p.TimeoutSec > 60 {
		return fmt.Errorf("probe timeout exceeds 60 seconds")
	}
	if to <= 0 {
		to = 5 * time.Second
	}
	host, port, err := net.SplitHostPort(p.Target)
	if err != nil || !model.ValidHost(host) {
		return fmt.Errorf("invalid target")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("invalid port")
	}
	cctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	switch p.Type {
	case "tcp":
		c, err := netx.Dialer(to).DialContext(cctx, "tcp", p.Target)
		if err != nil {
			return err
		}
		return c.Close()
	case "http", "https":
		hc, err := netx.Client(model.TLSConfig{PinSHA256: p.PinSHA256}, host, to)
		if err != nil {
			return err
		}
		path := "/"
		if p.Path != "" && (!strings.HasPrefix(p.Path, "/") || strings.ContainsAny(p.Path, "?#")) {
			return fmt.Errorf("invalid probe path")
		}
		if strings.HasPrefix(p.Path, "/") {
			path = p.Path
		}
		defer hc.CloseIdleConnections()
		req, err := http.NewRequestWithContext(cctx, http.MethodGet, p.Type+"://"+p.Target+path, nil)
		if err != nil {
			return fmt.Errorf("invalid probe URL")
		}
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return nil
	}
	return fmt.Errorf("unknown probe type %q", p.Type)
}

// Adapter observes via the method's params (type, target, path).
type Adapter struct{}

// Type implements adapters.Adapter.
func (Adapter) Type() model.MethodType { return model.MProbe }

func probeOf(t adapters.Target) model.Probe {
	typ := t.Param("type")
	if typ == "" {
		typ = "tcp"
	}
	return model.Probe{Type: typ, Target: t.Param("target"), Path: t.Param("path"), PinSHA256: t.Param("pin_sha256")}
}

// Observe distinguishes a failed connection from an API that answered
// with an error. Only connection failures can count as shutdown silence.
func (Adapter) Observe(ctx context.Context, t adapters.Target) (model.Evidence, error) {
	p := probeOf(t)
	if err := Check(ctx, p); err != nil {
		return adapters.Ev(t, netx.APIAvailability(err), false, p.Type+": "+err.Error()), nil
	}
	return adapters.Ev(t, model.StateOn, false, p.Type+" "+p.Target+" answered"), nil
}

// Shutdown is unsupported.
func (Adapter) Shutdown(context.Context, adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, adapters.ErrUnsupported
}

// Start is unsupported.
func (Adapter) Start(context.Context, adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, adapters.ErrUnsupported
}

// Poll is unsupported.
func (Adapter) Poll(context.Context, adapters.Target, adapters.OpRef) (adapters.OpStatus, error) {
	return adapters.OpStatus{}, adapters.ErrUnsupported
}

// Test runs the probe.
func (a Adapter) Test(ctx context.Context, t adapters.Target) (adapters.TestResult, error) {
	ev, _ := a.Observe(ctx, t)
	return adapters.TestResult{OK: ev.State == model.StateOn, Message: ev.Detail, Capabilities: []model.Capability{adapters.Cap("observe_reachability", true, true, "probe", "reachability only; never proof of power-off")}}, nil
}
