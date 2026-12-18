// SPDX-License-Identifier: Apache-2.0

// Package adapters defines the typed device-integration contract and the
// registry. Adapters only perform graceful operations; there is no force-off
// operation in the interface at all, so the engine cannot call one.
package adapters

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
)

var (
	// ErrUnsupported means the method cannot perform the operation.
	ErrUnsupported = errors.New("operation not supported by this method")
	// ErrManual means an operator must perform the step (e.g. appliance WUI).
	ErrManual = errors.New("manual operator action required")
	// ErrNotConfigured means credentials or parameters are missing.
	ErrNotConfigured = errors.New("method is not fully configured")
	// ErrAmbiguous means the outcome of a command is unknown (do not retry blindly).
	ErrAmbiguous = errors.New("command outcome is ambiguous")
)

// ManualError carries operator instructions.
type ManualError struct{ Instructions string }

func (e *ManualError) Error() string { return "manual action required: " + e.Instructions }
func (e *ManualError) Unwrap() error { return ErrManual }

// Target is what an adapter acts on.
type Target struct {
	// Set by the executor only after checking shutdown history and current state.
	RelayStartAuthorized bool
	System               model.System
	Method               model.Method
	Integration          *model.Integration
	// Parent is the parent system (Proxmox node for guests).
	Parent *model.System
	// Secret returns the integration credential lazily.
	Secret func(ctx context.Context) (string, error)
}

// Param returns a method parameter.
func (t Target) Param(k string) string {
	if t.Method.Params == nil {
		return ""
	}
	return t.Method.Params[k]
}

// OpRef identifies an issued operation (e.g. a Proxmox UPID).
type OpRef struct {
	Ref    string `json:"ref,omitempty"`
	Detail string `json:"detail,omitempty"`
	// NoRetry marks toggle-style commands (power button press) whose repeat
	// could reverse the effect: never re-issued automatically.
	NoRetry bool `json:"no_retry,omitempty"`
	// Noop means nothing was sent (already in the requested state).
	Noop bool `json:"noop,omitempty"`
}

// OpStatus is a polled operation status.
type OpStatus struct {
	Done   bool   `json:"done"`
	Failed bool   `json:"failed"`
	Detail string `json:"detail,omitempty"`
}

// TestResult is a read-only connectivity test outcome.
type TestResult struct {
	OK           bool               `json:"ok"`
	Message      string             `json:"message"`
	Version      string             `json:"version,omitempty"`
	Identity     string             `json:"identity,omitempty"`
	Capabilities []model.Capability `json:"capabilities"`
	Warnings     []string           `json:"warnings,omitempty"`
}

// Adapter is implemented by every integration.
type Adapter interface {
	Type() model.MethodType
	// Observe reports the current power state with evidence. Transport errors
	// must yield StateUnreachable/StateUnknown, never StateOff.
	Observe(ctx context.Context, t Target) (model.Evidence, error)
	// Shutdown requests a graceful shutdown. Never forces.
	Shutdown(ctx context.Context, t Target) (OpRef, error)
	// Start requests power-on / start.
	Start(ctx context.Context, t Target) (OpRef, error)
	// Poll checks an issued operation (may return ErrUnsupported).
	Poll(ctx context.Context, t Target, op OpRef) (OpStatus, error)
	// Test performs a read-only connectivity / capability check.
	Test(ctx context.Context, t Target) (TestResult, error)
}

// Registry maps method types to adapters.
type Registry struct {
	mu sync.RWMutex
	m  map[model.MethodType]Adapter
	// Demo marks a registry made only of simulated adapters.
	Demo bool
}

// NewRegistry creates an empty registry.
func NewRegistry() *Registry { return &Registry{m: map[model.MethodType]Adapter{}} }

// Register adds an adapter.
func (r *Registry) Register(a Adapter) {
	r.mu.Lock()
	r.m[a.Type()] = a
	r.mu.Unlock()
}

// Get returns an adapter.
func (r *Registry) Get(t model.MethodType) (Adapter, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.m[t]
	if !ok {
		return nil, fmt.Errorf("no adapter for method %q", t)
	}
	return a, nil
}

// Ev is a helper to build evidence.
func Ev(t Target, st model.PowerState, trusted bool, detail string) model.Evidence {
	return model.Evidence{SystemID: t.System.ID, State: st, Source: string(t.Method.Type), Trusted: trusted, At: time.Now().UTC(), Detail: detail}
}

// Cap builds a capability.
func Cap(name string, supported, safe bool, source, detail string) model.Capability {
	return model.Capability{Name: name, Supported: supported, Safe: safe, Source: source, CheckedAt: time.Now().UTC(), Detail: detail}
}

// Credential prevents empty credentials and provider errors from reaching
// device APIs or being reflected into logs and operation history.
func (t Target) Credential(ctx context.Context) (string, error) {
	if t.Secret == nil {
		return "", ErrNotConfigured
	}
	s, err := t.Secret(ctx)
	if err != nil || s == "" || strings.ContainsAny(s, "\x00\r\n") {
		return "", ErrNotConfigured
	}
	return s, nil
}
