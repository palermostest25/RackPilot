// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
)

// errRelayWait is not a refusal: the press is simply not due yet.
var errRelayWait = errors.New("waiting for the system to finish shutting down before pressing its power button")

// A momentary power button press on a machine that is running asks it to shut
// down, so a press is only sent when nothing answers any more. Automatic
// presses are limited to restoring our own acknowledged shutdown of this very
// system. An operator "Start now" skips the pairing but never presses a
// machine that is answering. Every refusal names its exact reason.
func (e *Executor) authorizeRelay(ctx context.Context, inv *Inventory, j *Job, st *Step, obs Observation) error {
	if st.Action != ActStart || st.Attempts != 0 || j.DryRun {
		return errors.New("relay press refused: not a first, live start request")
	}
	switch obs.State {
	case model.StateOn, model.StateReady, model.StateBooting, model.StateStopping:
		return fmt.Errorf("relay press refused: the system is answering (%s), a press would shut it down", obs.State)
	}
	if obs.State != model.StateUnreachable && !freshOff(obs, e.Cfg()) {
		return fmt.Errorf("relay press refused: cannot tell whether it is off (observed %s: %s)", obs.State, obs.Summary)
	}
	if st.Override {
		return nil
	}
	if j.Meta.ParentJobID == "" {
		return errors.New("relay press refused: this startup is not the return from a RackPilot shutdown (use Start now to press it yourself)")
	}
	down, err := LoadJob(ctx, e.St, j.Meta.ParentJobID)
	if err != nil || down.DryRun || down.Kind != "shutdown" || down.Meta.ScheduleID != j.Meta.ScheduleID || down.Meta.DomainID != j.Meta.DomainID {
		return errors.New("relay press refused: the paired shutdown job cannot be found or does not match (use Start now to press it yourself)")
	}
	if down.Meta.InventoryHash != "" && inventoryHash(inv, down) != down.Meta.InventoryHash {
		return errors.New("relay press refused: device configuration changed since shutdown")
	}
	for _, d := range down.Steps {
		if d.SystemID != st.SystemID || d.Action != ActShutdown {
			continue
		}
		if d.Attempts < 1 || d.IssuedAt.IsZero() || d.Op.Noop || d.Method == string(model.MManual) || d.Evidence.Source == "operator" {
			return errors.New("relay press refused: RackPilot never sent a shutdown to this system in the paired job (use Start now to press it yourself)")
		}
		if d.State != StepDone && d.State != StepDoneUnverified {
			return fmt.Errorf("relay press refused: its shutdown ended as %s (use Start now to press it yourself)", d.State)
		}
		if obs.State == model.StateOff && obs.Trusted {
			return nil
		}
		if d.UpdatedAt.IsZero() || e.Now().Before(d.UpdatedAt.Add(2*time.Minute)) {
			return errRelayWait
		}
		return nil
	}
	return errors.New("relay press refused: the paired job has no shutdown step for this system (use Start now to press it yourself)")
}
