// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
)

// Only an untouched job can be cancelled as a unit. Recovery of a partially
// executed job must reconcile existing commands instead.
func (e *Executor) checkNodeTasks(ctx context.Context, inv *Inventory, j *Job) error {
	for _, st := range j.Steps {
		if st.State != StepPending || st.Attempts != 0 || !st.IssuedAt.IsZero() {
			return nil
		}
	}
	for _, st := range j.Steps {
		sys := inv.Systems[st.SystemID]
		if sys.Kind != model.KindProxmoxNode || j.Meta.Snapshot[sys.ID] == model.StateOff {
			continue
		}
		methods := sys.MethodsFor(model.RoleShutdown)
		if len(methods) == 0 || methods[0].Type != model.MProxmoxNode {
			continue
		}
		adapter, err := e.Reg.Get(model.MProxmoxNode)
		if err != nil {
			return err
		}
		if checker, ok := adapter.(interface {
			CheckNodeTasks(context.Context, adapters.Target) error
		}); ok {
			checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			err = checker.CheckNodeTasks(checkCtx, TargetFor(inv, sys, methods[0], e.Obs.Secret))
			cancel()
			if err != nil {
				return fmt.Errorf("%s: %w", sys.Name, err)
			}
		}
	}
	return nil
}

func (e *Executor) checkHostMethods(ctx context.Context, inv *Inventory, sys model.System) error {
	for _, role := range []string{model.RoleShutdown, model.RoleStart} {
		methods := sys.MethodsFor(role)
		if len(methods) == 0 {
			return fmt.Errorf("%s has no %s method", sys.Name, role)
		}
		m := methods[0]
		if m.Type == model.MManual || m.Type == model.MRelay && !m.Commissioned {
			return fmt.Errorf("check automatic %s permission for %s", role, sys.Name)
		}
		ad, err := e.Reg.Get(m.Type)
		if err != nil {
			return err
		}
		test, err := ad.Test(ctx, TargetFor(inv, sys, m, e.Obs.Secret))
		if err != nil || !test.OK || len(test.Warnings) > 0 {
			return fmt.Errorf("%s %s check failed: %s %s", sys.Name, role, test.Message, strings.Join(test.Warnings, ", "))
		}
		if m.Type == model.MTrueNAS && !e.Reg.Demo {
			supported := false
			for _, cap := range test.Capabilities {
				if cap.Name == "graceful_shutdown" && cap.Supported {
					supported = true
				}
			}
			if !supported {
				return errors.New("TrueNAS did not report compatible shutdown support")
			}
		}
	}

	return nil
}
