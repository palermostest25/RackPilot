// SPDX-License-Identifier: Apache-2.0

// Package sim is a simulated device world for demo mode and tests. It is
// registered under every method type so the real engine runs unchanged, but
// it has no network or hardware access. The UI labels demo mode clearly.
package sim

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
)

// Device is a simulated system.
type Device struct {
	State          model.PowerState
	Parent         string
	ShutdownDelay  time.Duration
	StartDelay     time.Duration
	IgnoreShutdown bool          // e.g. guest that ignores ACPI (Kemp, Windows without QGA)
	FailAfter      time.Duration // task fails after this when IgnoreShutdown
	StartFails     bool
	Unreachable    bool
	Locked         string // config lock name
	HA             bool

	pendingAt time.Time
	pending   model.PowerState
	issuedAt  time.Time
}

// World holds simulated devices.
type World struct {
	mu    sync.Mutex
	devs  map[string]*Device
	Calls []string
	Now   func() time.Time
}

// NewWorld creates an empty world.
func NewWorld() *World { return &World{devs: map[string]*Device{}, Now: time.Now} }

// Add registers a device.
func (w *World) Add(id string, d *Device) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if d.State == "" {
		d.State = model.StateOn
	}
	w.devs[id] = d
}

// Get returns a copy of a device's state.
func (w *World) Get(id string) (Device, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	d, ok := w.devs[id]
	if !ok {
		return Device{}, false
	}
	return *d, true
}

// Mutate changes a device under lock.
func (w *World) Mutate(id string, fn func(d *Device)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if d, ok := w.devs[id]; ok {
		fn(d)
	}
}

// CallLog returns recorded calls.
func (w *World) CallLog() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string{}, w.Calls...)
}

func (w *World) advance() {
	now := w.Now()
	for _, d := range w.devs {
		if d.pending != "" && !now.Before(d.pendingAt) {
			d.State = d.pending
			d.pending = ""
		}
	}
}

// Adapter simulates one method type.
type Adapter struct {
	W *World
	T model.MethodType
}

// Register adds sim adapters for every method type to a registry.
func Register(r *adapters.Registry, w *World) {
	for _, t := range []model.MethodType{model.MAgent, model.MProxmoxGuest, model.MProxmoxNode, model.MRedfish, model.MIPMI, model.MWoL, model.MPiKVM, model.MTrueNAS, model.MKemp, model.MManual, model.MProbe, model.MRelay, model.MDemo} {
		r.Register(Adapter{W: w, T: t})
	}
	r.Demo = true
}

// Type implements adapters.Adapter.
func (a Adapter) Type() model.MethodType { return a.T }

func (a Adapter) trusted() bool {
	switch a.T {
	case model.MProxmoxGuest, model.MRedfish, model.MIPMI, model.MProxmoxNode, model.MDemo:
		return true
	}
	return false
}

func (a Adapter) log(op string, t adapters.Target) {
	a.W.Calls = append(a.W.Calls, fmt.Sprintf("%s %s %s", a.T, op, t.System.ID))
}

// Observe implements adapters.Adapter.
func (a Adapter) Observe(_ context.Context, t adapters.Target) (model.Evidence, error) {
	w := a.W
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	switch a.T {
	case model.MWoL, model.MKemp, model.MManual:
		return adapters.Ev(t, model.StateUnknown, false, "simulated: method cannot observe"), adapters.ErrUnsupported
	}
	d, ok := w.devs[t.System.ID]
	if !ok {
		return adapters.Ev(t, model.StateUnknown, false, "simulated: unknown device"), errors.New("unknown simulated device")
	}
	if d.Unreachable {
		return adapters.Ev(t, model.StateUnreachable, false, "simulated: no response"), errors.New("simulated timeout")
	}
	st := d.State
	if d.pending != "" {
		if d.pending == model.StateOff {
			st = model.StateStopping
		} else {
			st = model.StateBooting
		}
	}
	// An OS agent or probe cannot report "off": it just goes silent.
	if (a.T == model.MAgent || a.T == model.MProbe || a.T == model.MTrueNAS || a.T == model.MProxmoxNode) && st == model.StateOff {
		return adapters.Ev(t, model.StateUnreachable, false, "simulated: agent silent"), nil
	}
	return adapters.Ev(t, st, a.trusted(), "simulated "+string(st)), nil
}

// Shutdown implements adapters.Adapter.
func (a Adapter) Shutdown(_ context.Context, t adapters.Target) (adapters.OpRef, error) {
	w := a.W
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	switch a.T {
	case model.MWoL, model.MProbe:
		return adapters.OpRef{}, adapters.ErrUnsupported
	case model.MKemp:
		return adapters.OpRef{}, &adapters.ManualError{Instructions: "Simulated appliance: use the vendor UI to shut down, then recheck."}
	case model.MManual:
		return adapters.OpRef{}, &adapters.ManualError{Instructions: "Simulated manual step."}
	}
	d, ok := w.devs[t.System.ID]
	if !ok {
		return adapters.OpRef{}, errors.New("unknown simulated device")
	}
	if d.Unreachable {
		return adapters.OpRef{}, errors.New("simulated: connection timed out")
	}
	a.log("shutdown", t)
	if d.State == model.StateOff {
		return adapters.OpRef{Noop: true, Detail: "simulated: already off"}, nil
	}
	if d.Locked != "" {
		return adapters.OpRef{}, fmt.Errorf("simulated: guest has config lock %q", d.Locked)
	}
	if d.HA {
		return adapters.OpRef{}, errors.New("simulated: guest is HA-managed")
	}
	if a.T == model.MProxmoxNode {
		var running []string
		for id, c := range w.devs {
			if c.Parent == t.System.ID && c.State != model.StateOff {
				running = append(running, id)
			}
		}
		if len(running) > 0 {
			return adapters.OpRef{}, fmt.Errorf("simulated: node still has running guests: %s", strings.Join(running, ","))
		}
	}
	d.issuedAt = w.Now()
	if d.IgnoreShutdown {
		return adapters.OpRef{Ref: "sim-task-" + t.System.ID, Detail: "simulated: ACPI request sent"}, nil
	}
	d.pending = model.StateOff
	d.pendingAt = w.Now().Add(d.ShutdownDelay)
	return adapters.OpRef{Ref: "sim-task-" + t.System.ID, Detail: "simulated graceful shutdown"}, nil
}

// Start implements adapters.Adapter.
func (a Adapter) Start(_ context.Context, t adapters.Target) (adapters.OpRef, error) {
	w := a.W
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	switch a.T {
	case model.MProbe, model.MTrueNAS, model.MProxmoxNode, model.MKemp:
		return adapters.OpRef{}, adapters.ErrUnsupported
	case model.MManual:
		return adapters.OpRef{}, &adapters.ManualError{Instructions: "Simulated manual start."}
	}
	d, ok := w.devs[t.System.ID]
	if !ok {
		return adapters.OpRef{}, errors.New("unknown simulated device")
	}
	a.log("start", t)
	if d.State == model.StateOn {
		return adapters.OpRef{Noop: true, Detail: "simulated: already on"}, nil
	}
	if d.Parent != "" {
		if p, ok := w.devs[d.Parent]; ok && p.State != model.StateOn {
			return adapters.OpRef{}, errors.New("simulated: parent node is not running")
		}
	}
	if d.StartFails {
		return adapters.OpRef{Ref: "sim-start-" + t.System.ID, Detail: "simulated: start sent (will not come up)"}, nil
	}
	d.pending = model.StateOn
	d.pendingAt = w.Now().Add(d.StartDelay)
	return adapters.OpRef{Ref: "sim-start-" + t.System.ID, Detail: "simulated start"}, nil
}

// Poll implements adapters.Adapter.
func (a Adapter) Poll(_ context.Context, t adapters.Target, op adapters.OpRef) (adapters.OpStatus, error) {
	if a.T != model.MProxmoxGuest {
		return adapters.OpStatus{}, adapters.ErrUnsupported
	}
	w := a.W
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	d, ok := w.devs[t.System.ID]
	if !ok {
		return adapters.OpStatus{}, errors.New("unknown")
	}
	if strings.HasPrefix(op.Ref, "sim-task-") && d.IgnoreShutdown {
		if w.Now().Sub(d.issuedAt) >= d.FailAfter {
			return adapters.OpStatus{Done: true, Failed: true, Detail: "simulated: VM quit/powerdown failed - got timeout"}, nil
		}
		return adapters.OpStatus{Detail: "simulated: task running"}, nil
	}
	if d.pending == "" {
		return adapters.OpStatus{Done: true, Detail: "simulated: task OK"}, nil
	}
	return adapters.OpStatus{Detail: "simulated: task running"}, nil
}

// Test implements adapters.Adapter.
func (a Adapter) Test(_ context.Context, t adapters.Target) (adapters.TestResult, error) {
	return adapters.TestResult{OK: true, Message: "demo mode: simulated " + string(a.T) + " (no real device contacted)", Capabilities: []model.Capability{
		adapters.Cap("observe", true, true, "simulation", ""),
		adapters.Cap("graceful_shutdown", true, true, "simulation", ""),
	}}, nil
}
