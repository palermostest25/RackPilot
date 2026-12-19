// SPDX-License-Identifier: Apache-2.0

// Package redfish implements the DMTF Redfish ComputerSystem power subset:
// PowerState and ComputerSystem.Reset with only the reset types the BMC
// advertises in ResetType@Redfish.AllowableValues. HPE iLO 4 advertises
// On/ForceOff/ForceRestart/Nmi/PushPowerButton (no GracefulShutdown), so on
// iLO 4 a graceful request needs the explicit, non-retried PushPowerButton
// opt-in or the IPMI "chassis power soft" method. ForceOff/ForceRestart are
// never sent. Manager resets are never confused with system resets: only the
// ComputerSystem action target is used.
package redfish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

// Adapter implements adapters.Adapter for Redfish.
type Adapter struct{}

// Type implements adapters.Adapter.
func (Adapter) Type() model.MethodType { return model.MRedfish }

type client struct {
	base       string
	hc         *http.Client
	user, pass string
}

func newClient(ctx context.Context, t adapters.Target) (*client, error) {
	if t.Integration == nil {
		return nil, adapters.ErrNotConfigured
	}
	u, err := netx.HTTPSOrigin(t.Integration.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("redfish endpoint must be https://bmc-host")
	}
	hc, err := netx.DeviceClient(t.Integration.TLS, u.Hostname(), 20*time.Second)
	if err != nil {
		return nil, err
	}
	pass, err := t.Credential(ctx)
	if err != nil {
		return nil, err
	}
	return &client{base: strings.TrimRight(t.Integration.Endpoint, "/"), hc: hc, user: t.Integration.Username, pass: pass}, nil
}

func (c *client) req(ctx context.Context, method, path string, body any, out any) error {
	if !strings.HasPrefix(path, "/redfish/") {
		return errors.New("refusing non-Redfish path")
	}
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	r, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	r.Header.Set("Cache-Control", "no-cache")
	r.SetBasicAuth(c.user, c.pass)
	r.Header.Set("Accept", "application/json")
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := netx.ReadBody(resp.Body, 2<<20)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("redfish %s: HTTP %d", method, resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

var managerPath = regexp.MustCompile(`^/redfish/v1/Managers/[A-Za-z0-9_-][A-Za-z0-9_.-]*/?$`)
var systemPath = regexp.MustCompile(`^/redfish/v1/Systems/[A-Za-z0-9_-][A-Za-z0-9_.-]*/?$`)

type system struct {
	ID           string `json:"Id"`
	PowerState   string `json:"PowerState"`
	Model        string `json:"Model"`
	Manufacturer string `json:"Manufacturer"`
	SerialNumber string `json:"SerialNumber"` // read but never displayed/stored
	Actions      struct {
		Reset struct {
			Info    string   `json:"@Redfish.ActionInfo"`
			Target  string   `json:"target"`
			Allowed []string `json:"ResetType@Redfish.AllowableValues"`
		} `json:"#ComputerSystem.Reset"`
	} `json:"Actions"`
}

func (c *client) system(ctx context.Context, path string) (*system, string, error) {
	if path == "" {
		var col struct {
			Members []struct {
				ID string `json:"@odata.id"`
			} `json:"Members"`
		}
		if err := c.req(ctx, http.MethodGet, "/redfish/v1/Systems", nil, &col); err != nil {
			return nil, "", err
		}
		if len(col.Members) != 1 {
			return nil, "", fmt.Errorf("BMC reports %d systems; set the system path explicitly", len(col.Members))
		}
		path = col.Members[0].ID
	}
	if !systemPath.MatchString(path) {
		return nil, "", errors.New("invalid ComputerSystem resource path")
	}
	var s system
	if err := c.req(ctx, http.MethodGet, path, nil, &s); err != nil {
		return nil, path, err
	}
	if s.PowerState == "" {
		return nil, path, errors.New("ComputerSystem lacks PowerState")
	}
	reset := &s.Actions.Reset
	if reset.Target != "" && strings.TrimSuffix(reset.Target, "/") != strings.TrimSuffix(path, "/")+"/Actions/ComputerSystem.Reset" {
		reset.Target = ""
		reset.Allowed = nil
	}
	if reset.Target == "" {
		reset.Allowed = nil
	} else if len(reset.Allowed) == 0 && strings.HasPrefix(reset.Info, strings.TrimSuffix(path, "/")+"/") && !strings.ContainsAny(reset.Info, "?#%\\") && !strings.Contains(reset.Info, "..") {
		var info struct {
			Parameters []struct {
				Name            string
				AllowableValues []string
			}
		}
		if c.req(ctx, http.MethodGet, reset.Info, nil, &info) == nil {
			for _, p := range info.Parameters {
				if p.Name == "ResetType" {
					reset.Allowed = p.AllowableValues
				}
			}
		}
	}
	return &s, path, nil
}

func allowed(s *system, v string) bool {
	for _, a := range s.Actions.Reset.Allowed {
		if a == v {
			return true
		}
	}
	return false
}

// Observe reads PowerState. Off from the BMC is independent, trusted evidence.
func (Adapter) Observe(ctx context.Context, t adapters.Target) (model.Evidence, error) {
	c, err := newClient(ctx, t)
	if err != nil {
		return adapters.Ev(t, model.StateUnknown, false, err.Error()), err
	}
	defer c.hc.CloseIdleConnections()
	s, _, err := c.system(ctx, t.Param("system_path"))
	if err != nil {
		return adapters.Ev(t, netx.APIAvailability(err), false, "BMC: "+err.Error()), err
	}
	switch s.PowerState {
	case "On":
		return adapters.Ev(t, model.StateOn, true, "Redfish PowerState On"), nil
	case "Off":
		return adapters.Ev(t, model.StateOff, true, "Redfish PowerState Off"), nil
	case "PoweringOn":
		return adapters.Ev(t, model.StateBooting, true, "Redfish PoweringOn"), nil
	case "PoweringOff":
		return adapters.Ev(t, model.StateStopping, true, "Redfish PoweringOff"), nil
	}
	return adapters.Ev(t, model.StateUnknown, false, "Redfish PowerState "+s.PowerState), nil
}

// Shutdown sends GracefulShutdown when advertised; PushPowerButton only with
// explicit opt-in (param allow_push_button=true) and never retried.
func (Adapter) Shutdown(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	c, err := newClient(ctx, t)
	if err != nil {
		return adapters.OpRef{}, err
	}
	defer c.hc.CloseIdleConnections()
	s, _, err := c.system(ctx, t.Param("system_path"))
	if err != nil {
		return adapters.OpRef{}, err
	}
	if s.PowerState == "Off" {
		return adapters.OpRef{Noop: true, Detail: "already off"}, nil
	}
	if s.PowerState != "On" {
		return adapters.OpRef{}, fmt.Errorf("%w: chassis is not on", adapters.ErrAmbiguous)
	}
	if s.Actions.Reset.Target == "" {
		return adapters.OpRef{}, fmt.Errorf("%w: BMC does not advertise ComputerSystem.Reset", adapters.ErrUnsupported)
	}
	switch {
	case allowed(s, "GracefulShutdown"):
		if err := c.req(ctx, http.MethodPost, s.Actions.Reset.Target, map[string]string{"ResetType": "GracefulShutdown"}, nil); err != nil {
			return adapters.OpRef{NoRetry: true}, fmt.Errorf("%w: %v", adapters.ErrAmbiguous, err)
		}
		return adapters.OpRef{Detail: "Redfish GracefulShutdown sent"}, nil
	case allowed(s, "PushPowerButton") && t.Param("allow_push_button") == "true":
		if err := c.req(ctx, http.MethodPost, s.Actions.Reset.Target, map[string]string{"ResetType": "PushPowerButton"}, nil); err != nil {
			return adapters.OpRef{NoRetry: true}, fmt.Errorf("%w: %v", adapters.ErrAmbiguous, err)
		}
		return adapters.OpRef{Detail: "momentary power-button press sent (ACPI); not retried", NoRetry: true}, nil
	}
	return adapters.OpRef{}, fmt.Errorf("%w: BMC allows %v; GracefulShutdown not offered (iLO 4: use IPMI 'soft' or enable the PushPowerButton opt-in)", adapters.ErrUnsupported, s.Actions.Reset.Allowed)
}

// Start sends On when the system is Off.
func (Adapter) Start(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	c, err := newClient(ctx, t)
	if err != nil {
		return adapters.OpRef{}, err
	}
	defer c.hc.CloseIdleConnections()
	s, _, err := c.system(ctx, t.Param("system_path"))
	if err != nil {
		return adapters.OpRef{}, err
	}
	if s.PowerState == "On" || s.PowerState == "PoweringOn" {
		return adapters.OpRef{Noop: true, Detail: "already " + s.PowerState}, nil
	}
	if s.PowerState != "Off" {
		return adapters.OpRef{}, fmt.Errorf("%w: power state %q", adapters.ErrAmbiguous, s.PowerState)
	}
	if !allowed(s, "On") {
		return adapters.OpRef{}, fmt.Errorf("%w: reset type On not advertised (%v)", adapters.ErrUnsupported, s.Actions.Reset.Allowed)
	}
	if err := c.req(ctx, http.MethodPost, s.Actions.Reset.Target, map[string]string{"ResetType": "On"}, nil); err != nil {
		return adapters.OpRef{NoRetry: true}, fmt.Errorf("%w: %v", adapters.ErrAmbiguous, err)
	}
	return adapters.OpRef{Detail: "Redfish On sent"}, nil
}

// Poll is not used; verification is by Observe.
func (Adapter) Poll(context.Context, adapters.Target, adapters.OpRef) (adapters.OpStatus, error) {
	return adapters.OpStatus{}, adapters.ErrUnsupported
}

// Test reads service root, manager firmware and allowable reset types.
func (Adapter) Test(ctx context.Context, t adapters.Target) (adapters.TestResult, error) {
	c, err := newClient(ctx, t)
	if err != nil {
		return adapters.TestResult{Message: err.Error()}, nil
	}
	defer c.hc.CloseIdleConnections()
	var root struct {
		RedfishVersion string `json:"RedfishVersion"`
		Product        string `json:"Product"`
		Vendor         string `json:"Vendor"`
	}
	if err := c.req(ctx, http.MethodGet, "/redfish/v1", nil, &root); err != nil {
		return adapters.TestResult{Message: "service root: " + err.Error()}, nil
	}
	res := adapters.TestResult{OK: true, Version: root.RedfishVersion}
	var mgrs struct {
		Members []struct {
			ID string `json:"@odata.id"`
		} `json:"Members"`
	}
	if c.req(ctx, http.MethodGet, "/redfish/v1/Managers", nil, &mgrs) == nil && len(mgrs.Members) > 0 && managerPath.MatchString(mgrs.Members[0].ID) {
		var m struct {
			FirmwareVersion string `json:"FirmwareVersion"`
			Model           string `json:"Model"`
		}
		if c.req(ctx, http.MethodGet, mgrs.Members[0].ID, nil, &m) == nil {
			res.Identity = strings.TrimSpace(m.Model + " firmware " + m.FirmwareVersion)
		}
	}
	s, _, err := c.system(ctx, t.Param("system_path"))
	if err != nil {
		res.OK = false
		res.Message = "systems: " + err.Error()
		return res, nil
	}
	res.Message = fmt.Sprintf("Redfish %s, %s %s, power %s", root.RedfishVersion, s.Manufacturer, s.Model, s.PowerState)
	res.Capabilities = []model.Capability{
		adapters.Cap("observe", true, true, "Redfish PowerState", ""),
		adapters.Cap("graceful_shutdown", allowed(s, "GracefulShutdown"), true, "AllowableValues", strings.Join(s.Actions.Reset.Allowed, ",")),
		adapters.Cap("push_power_button", allowed(s, "PushPowerButton"), false, "AllowableValues", "toggle: opt-in only, never retried"),
		adapters.Cap("start", allowed(s, "On"), true, "AllowableValues", ""),
		adapters.Cap("force_off", allowed(s, "ForceOff"), false, "AllowableValues", "advertised by BMC but never used by RackPilot"),
	}
	if !allowed(s, "GracefulShutdown") {
		res.Warnings = append(res.Warnings, "GracefulShutdown is not advertised (typical for HPE iLO 4). Use the IPMI method with 'chassis power soft', or explicitly enable the PushPowerButton opt-in.")
	}
	return res, nil
}
