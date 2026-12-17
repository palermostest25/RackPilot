// SPDX-License-Identifier: Apache-2.0

// Package manual represents steps an operator performs. The job blocks with
// the instructions until the operator confirms or another method provides
// evidence.
package manual

import (
	"context"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
)

// Adapter implements adapters.Adapter.
type Adapter struct{}

// Type implements adapters.Adapter.
func (Adapter) Type() model.MethodType { return model.MManual }

func instr(t adapters.Target, def string) string {
	if s := t.Param("instructions"); s != "" {
		return s
	}
	return def
}

// Observe is unknown.
func (Adapter) Observe(_ context.Context, t adapters.Target) (model.Evidence, error) {
	return adapters.Ev(t, model.StateUnknown, false, "manual system: no automatic observation"), adapters.ErrUnsupported
}

// Shutdown needs the operator.
func (Adapter) Shutdown(_ context.Context, t adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, &adapters.ManualError{Instructions: instr(t, "Shut this system down by hand, then confirm in RackPilot.")}
}

// Start needs the operator.
func (Adapter) Start(_ context.Context, t adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, &adapters.ManualError{Instructions: instr(t, "Power this system on by hand, then confirm in RackPilot.")}
}

// Poll is unsupported.
func (Adapter) Poll(context.Context, adapters.Target, adapters.OpRef) (adapters.OpStatus, error) {
	return adapters.OpStatus{}, adapters.ErrUnsupported
}

// Test explains.
func (Adapter) Test(context.Context, adapters.Target) (adapters.TestResult, error) {
	return adapters.TestResult{OK: true, Message: "manual method: RackPilot will ask an operator to act and confirm", Capabilities: []model.Capability{}}, nil
}
