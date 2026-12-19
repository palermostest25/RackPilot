// SPDX-License-Identifier: Apache-2.0

// Package kemp handles Kemp/Progress LoadMaster appliances. By default,
// shutdown is a guided manual step in the vendor WUI. When the operator
// configures credentials and opts into allow_api_shutdown=true after testing,
// RackPilot sends the documented LoadMaster REST API graceful shutdown
// (GET /access/shutdown, which invokes init 0 / halt -p). Completion is always
// verified through the Proxmox guest state.
package kemp

import (
	"context"
	"fmt"
	"io"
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

// Shutdown uses the LoadMaster REST API (/access/shutdown) when explicitly
// opted in with credentials, otherwise returns guided manual instructions.
func (Adapter) Shutdown(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	if t.Param("allow_api_shutdown") != "true" {
		return adapters.OpRef{}, &adapters.ManualError{Instructions: Instructions}
	}
	if t.Integration == nil || t.Integration.Username == "" || t.Secret == nil {
		return adapters.OpRef{}, fmt.Errorf("%w: LoadMaster API credentials not configured", adapters.ErrNotConfigured)
	}
	u, err := netx.HTTPSOrigin(t.Integration.Endpoint)
	if err != nil || u.Scheme != "https" {
		return adapters.OpRef{}, fmt.Errorf("%w: endpoint must be https://", adapters.ErrNotConfigured)
	}
	sec, err := t.Secret(ctx)
	if err != nil || sec == "" {
		return adapters.OpRef{}, fmt.Errorf("%w: LoadMaster credential unavailable", adapters.ErrNotConfigured)
	}
	hc, err := netx.DeviceClient(t.Integration.TLS, u.Hostname(), 15*time.Second)
	if err != nil {
		return adapters.OpRef{}, err
	}
	defer hc.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(t.Integration.Endpoint, "/")+"/access/shutdown", nil)
	if err != nil {
		return adapters.OpRef{}, err
	}
	req.SetBasicAuth(t.Integration.Username, sec)
	req.Header.Set("Cache-Control", "no-cache")
	// Despite using GET this endpoint changes power state. A disconnect
	// can mean that the appliance is already shutting down.
	op := adapters.OpRef{NoRetry: true}
	resp, err := hc.Do(req)
	if err != nil {
		return op, fmt.Errorf("%w: LoadMaster shutdown response unavailable: %v", adapters.ErrAmbiguous, err)
	}
	defer resp.Body.Close()
	body, err := netx.ReadBody(resp.Body, 4096)
	if err != nil {
		return op, fmt.Errorf("%w: incomplete LoadMaster shutdown response", adapters.ErrAmbiguous)
	}
	msg := strings.TrimSpace(string(body))
	switch resp.StatusCode {
	case http.StatusOK:
		if strings.Contains(strings.ToLower(msg), "not found") || strings.Contains(strings.ToLower(msg), "not accessible") {
			return op, fmt.Errorf("LoadMaster REST API unavailable (enable API interface in WUI)")
		}
		return adapters.OpRef{NoRetry: true, Detail: "LoadMaster REST API graceful shutdown requested (verify off via Proxmox)"}, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return op, fmt.Errorf("LoadMaster API authentication failed (HTTP %d)", resp.StatusCode)
	case http.StatusNotFound:
		return op, fmt.Errorf("LoadMaster REST API disabled (HTTP 404; enable API interface in WUI)")
	default:
		return op, fmt.Errorf("%w: LoadMaster API shutdown returned HTTP %d", adapters.ErrAmbiguous, resp.StatusCode)
	}
}

// Start is via the hypervisor.
func (Adapter) Start(context.Context, adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, fmt.Errorf("%w: start the appliance VM with its Proxmox guest method", adapters.ErrUnsupported)
}

// Poll is unsupported; completion is observed through Proxmox guest state.
func (Adapter) Poll(context.Context, adapters.Target, adapters.OpRef) (adapters.OpStatus, error) {
	return adapters.OpStatus{}, adapters.ErrUnsupported
}

// Test checks HTTPS reachability with the pinned certificate, and when
// credentials are configured performs a read-only REST API check.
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
	defer hc.CloseIdleConnections()
	base := strings.TrimRight(t.Integration.Endpoint, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/", nil)
	if err != nil {
		return adapters.TestResult{Message: "invalid endpoint"}, nil
	}
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := hc.Do(req)
	if err != nil {
		return adapters.TestResult{Message: err.Error()}, nil
	}
	resp.Body.Close()
	warnings := []string{"If ntfy, the controller UI or other management traffic is published through this LoadMaster, shutting it down cuts that path: provide a direct LAN/VPN route."}
	if t.Integration.Username == "" || t.Secret == nil {
		return adapters.TestResult{OK: resp.StatusCode < 500, Message: fmt.Sprintf("WUI reachable (HTTP %d). Shutdown is a guided manual step.", resp.StatusCode), Capabilities: []model.Capability{
			adapters.Cap("graceful_shutdown", false, true, "guided manual", "configure API credentials and enable API shutdown to automate"),
			adapters.Cap("observe", false, true, "", "via Proxmox guest state"),
		}, Warnings: warnings}, nil
	}
	sec, err := t.Secret(ctx)
	if err != nil || sec == "" {
		return adapters.TestResult{OK: false, Message: "LoadMaster credential missing", Warnings: warnings}, nil
	}
	apiReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/access/get?param=hostname", nil)
	if err != nil {
		return adapters.TestResult{Message: "invalid endpoint"}, nil
	}
	apiReq.SetBasicAuth(t.Integration.Username, sec)
	apiReq.Header.Set("Cache-Control", "no-cache")
	apiResp, err := hc.Do(apiReq)
	if err != nil {
		return adapters.TestResult{OK: false, Message: "REST API check failed: " + err.Error(), Warnings: warnings}, nil
	}
	apiBody, _ := io.ReadAll(io.LimitReader(apiResp.Body, 4096))
	apiResp.Body.Close()
	if apiResp.StatusCode == http.StatusUnauthorized || apiResp.StatusCode == http.StatusForbidden {
		return adapters.TestResult{OK: false, Message: fmt.Sprintf("REST API rejected credentials (HTTP %d)", apiResp.StatusCode), Warnings: warnings}, nil
	}
	if apiResp.StatusCode == http.StatusNotFound || strings.Contains(strings.ToLower(string(apiBody)), "not accessible") {
		warnings = append(warnings, "REST API is disabled on the LoadMaster (HTTP 404). Enable the API interface in the LoadMaster WUI.")
		return adapters.TestResult{OK: false, Message: "WUI reachable, but REST API is disabled (HTTP 404)", Capabilities: []model.Capability{
			adapters.Cap("graceful_shutdown", false, true, "/access/shutdown", "REST API disabled"),
			adapters.Cap("observe", false, true, "", "via Proxmox guest state"),
		}, Warnings: warnings}, nil
	}
	if apiResp.StatusCode != http.StatusOK {
		return adapters.TestResult{OK: false, Message: fmt.Sprintf("REST API returned HTTP %d", apiResp.StatusCode), Warnings: warnings}, nil
	}
	return adapters.TestResult{OK: true, Message: "LoadMaster REST API reachable (read-only check OK)", Capabilities: []model.Capability{
		adapters.Cap("graceful_shutdown", true, true, "/access/shutdown", "opt-in via allow_api_shutdown"),
		adapters.Cap("observe", false, true, "", "via Proxmox guest state"),
	}, Warnings: warnings}, nil
}
