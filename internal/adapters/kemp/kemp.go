// SPDX-License-Identifier: Apache-2.0

// Package kemp handles Kemp/Progress LoadMaster appliances. A documented
// API shutdown command could not be confirmed from the vendor documentation
// during development, so RackPilot does not guess one: shutdown is a manual
// step in the vendor WUI and completion is verified through the Proxmox
// guest state. The read-only test only checks HTTPS reachability and
// certificate identity.
package kemp

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

// Instructions shown for the manual step.
const Instructions = "Open the LoadMaster WUI → System Configuration → System Administration → System Reboot → Shutdown. RackPilot verifies the VM stopped in Proxmox. If the appliance halts but the VM stays running, confirm on the console and stop it from Proxmox yourself."

// Adapter implements adapters.Adapter.
type Adapter struct{}

// Type implements adapters.Adapter.
func (Adapter) Type() model.MethodType { return model.MKemp }

// Observe is delegated to the hypervisor method.
func (Adapter) Observe(_ context.Context, t adapters.Target) (model.Evidence, error) {
	return adapters.Ev(t, model.StateUnknown, false, "appliance state comes from its Proxmox guest method"), adapters.ErrUnsupported
}

// Shutdown requires the operator.
func (Adapter) Shutdown(context.Context, adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, &adapters.ManualError{Instructions: Instructions}
}

// Start is via the hypervisor.
func (Adapter) Start(context.Context, adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, fmt.Errorf("%w: start the appliance VM with its Proxmox guest method", adapters.ErrUnsupported)
}

// Poll is unsupported.
func (Adapter) Poll(context.Context, adapters.Target, adapters.OpRef) (adapters.OpStatus, error) {
	return adapters.OpStatus{}, adapters.ErrUnsupported
}

// Test checks HTTPS reachability with the pinned certificate.
func (Adapter) Test(ctx context.Context, t adapters.Target) (adapters.TestResult, error) {
	if t.Integration == nil {
		return adapters.TestResult{Message: "no integration"}, nil
	}
	u, err := netx.HTTPSOrigin(t.Integration.Endpoint)
	if err != nil || u.Scheme != "https" {
		return adapters.TestResult{Message: "endpoint must be https://"}, nil
	}
	hc, err := netx.DeviceClient(t.Integration.TLS, u.Hostname(), 10*time.Second)
	if err != nil {
		return adapters.TestResult{Message: err.Error()}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(t.Integration.Endpoint, "/")+"/", nil)
	if err != nil {
		return adapters.TestResult{Message: "invalid endpoint"}, nil
	}
	req.Header.Set("Cache-Control", "no-cache")
	defer hc.CloseIdleConnections()
	resp, err := hc.Do(req)
	if err != nil {
		return adapters.TestResult{Message: err.Error()}, nil
	}
	resp.Body.Close()
	return adapters.TestResult{OK: resp.StatusCode < 500, Message: fmt.Sprintf("WUI reachable (HTTP %d). Shutdown is a guided manual step.", resp.StatusCode), Capabilities: []model.Capability{
		adapters.Cap("graceful_shutdown", false, true, "vendor documentation", "API shutdown not confirmed; manual WUI step"),
		adapters.Cap("observe", false, true, "", "via Proxmox guest state"),
	}, Warnings: []string{"If ntfy, the controller UI or other management traffic is published through this LoadMaster, shutting it down cuts that path: provide a direct LAN/VPN route."}}, nil
}
