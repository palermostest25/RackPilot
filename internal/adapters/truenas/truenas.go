// SPDX-License-Identifier: Apache-2.0

// Package truenas uses the TrueNAS SCALE REST API v2.0 with an API key
// (Authorization: Bearer). Verification status: implemented against the
// documented REST interface; hardware/version verification required. The
// REST API is deprecated in favour of JSON-RPC in newer releases; the Test
// call reports the version so the operator can see compatibility. Running
// jobs such as scrubs, replication and cloud sync block shutdown.
package truenas

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

// Adapter implements adapters.Adapter.
type Adapter struct{}

// Type implements adapters.Adapter.
func (Adapter) Type() model.MethodType { return model.MTrueNAS }

func call(ctx context.Context, t adapters.Target, method, path string, body any, out any) error {
	if t.Integration == nil {
		return adapters.ErrNotConfigured
	}
	u, err := netx.HTTPSOrigin(t.Integration.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("TrueNAS endpoint must be https://nas-host")
	}
	hc, err := netx.DeviceClient(t.Integration.TLS, u.Hostname(), 20*time.Second)
	if err != nil {
		return err
	}
	key, err := t.Credential(ctx)
	if err != nil {
		return err
	}
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(t.Integration.Endpoint, "/")+"/api/v2.0"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	defer hc.CloseIdleConnections()
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := netx.ReadBody(resp.Body, 4<<20)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("TrueNAS %s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return err
		}
		if i, ok := out.(*info); ok && major(i.Version) == 0 {
			return errors.New("invalid TrueNAS system version")
		}
	}
	return nil
}

type info struct {
	Version  string  `json:"version"`
	Hostname string  `json:"hostname"`
	Uptime   float64 `json:"uptime_seconds"`
}

// Blocking job methods.
var inhibitors = []string{"pool.scrub", "replication.run", "cloudsync.sync", "rsynctask.run", "pool.replace", "pool.expand", "update.", "zfs.snapshot", "cloud_backup", "pool.dataset.export", "pool.import", "pool.resilver", "pool.export", "pool.attach", "pool.detach", "pool.upgrade", "pool.remove", "zfs.pool", "pool.snapshot", "vm.start"}

// Inhibitors returns running jobs that block shutdown.
func Inhibitors(ctx context.Context, t adapters.Target) ([]string, error) {
	var jobs []struct {
		ID     int    `json:"id"`
		Method string `json:"method"`
		State  string `json:"state"`
	}
	q := url.Values{"state": {"RUNNING"}}
	if err := call(ctx, t, http.MethodGet, "/core/get_jobs?"+q.Encode(), nil, &jobs); err != nil {
		return nil, err
	}
	if jobs == nil {
		return nil, errors.New("missing TrueNAS job list")
	}
	var out []string
	for _, j := range jobs {
		if j.Method == "" || j.State != "RUNNING" {
			return nil, errors.New("invalid running job record")
		}
		for _, p := range inhibitors {
			if strings.HasPrefix(j.Method, p) {
				out = append(out, fmt.Sprintf("%s (job %d)", j.Method, j.ID))
			}
		}
	}
	return out, nil
}

// Observe: API answering means on; silence is unreachable, not off.
func (Adapter) Observe(ctx context.Context, t adapters.Target) (model.Evidence, error) {
	var i info
	if err := call(ctx, t, http.MethodGet, "/system/info", nil, &i); err != nil {
		return adapters.Ev(t, netx.APIAvailability(err), false, err.Error()), err
	}
	return adapters.Ev(t, model.StateOn, true, "TrueNAS "+i.Version+" up "+strconv.Itoa(int(i.Uptime))+"s"), nil
}

// Shutdown checks inhibitors, then calls system/shutdown.
func (Adapter) Shutdown(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	var i info
	if err := call(ctx, t, http.MethodGet, "/system/info", nil, &i); err != nil {
		return adapters.OpRef{}, err
	}
	inh, err := Inhibitors(ctx, t)
	if err != nil {
		return adapters.OpRef{}, fmt.Errorf("could not check running jobs: %w", err)
	}
	if len(inh) > 0 {
		return adapters.OpRef{}, fmt.Errorf("TrueNAS has running jobs that block shutdown: %s", strings.Join(inh, ", "))
	}
	if major(i.Version) != 24 && major(i.Version) != 25 {
		return adapters.OpRef{}, fmt.Errorf("%w: unverified TrueNAS REST shutdown version", adapters.ErrUnsupported)
	}
	body := map[string]any{}
	if major(i.Version) >= 25 {
		body["reason"] = "RackPilot graceful shutdown"
	}
	var job int
	if err := call(ctx, t, http.MethodPost, "/system/shutdown", body, &job); err != nil {
		return adapters.OpRef{NoRetry: true}, fmt.Errorf("%w: %v", adapters.ErrAmbiguous, err)
	}
	if job <= 0 {
		return adapters.OpRef{NoRetry: true}, adapters.ErrAmbiguous
	}
	return adapters.OpRef{NoRetry: true, Ref: strconv.Itoa(job), Detail: "TrueNAS system/shutdown requested (" + i.Version + ")"}, nil
}

func major(v string) int {
	// e.g. "TrueNAS-SCALE-24.10.2" or "25.04.1"
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == '-' || r == ' ' }) {
		if p := strings.SplitN(f, ".", 2); len(p) == 2 {
			if n, err := strconv.Atoi(p[0]); err == nil {
				return n
			}
		}
	}
	return 0
}

// Start is not possible over the API.
func (Adapter) Start(context.Context, adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, fmt.Errorf("%w: start the NAS with its BMC, PiKVM ATX or Wake-on-LAN", adapters.ErrUnsupported)
}

// Poll is unsupported.
func (Adapter) Poll(context.Context, adapters.Target, adapters.OpRef) (adapters.OpStatus, error) {
	return adapters.OpStatus{}, adapters.ErrUnsupported
}

// Test reads system info and running jobs.
func (Adapter) Test(ctx context.Context, t adapters.Target) (adapters.TestResult, error) {
	var i info
	if err := call(ctx, t, http.MethodGet, "/system/info", nil, &i); err != nil {
		return adapters.TestResult{Message: err.Error()}, nil
	}
	res := adapters.TestResult{OK: true, Version: i.Version, Identity: i.Hostname, Message: "TrueNAS " + i.Version}
	inh, err := Inhibitors(ctx, t)
	if err != nil {
		res.Warnings = append(res.Warnings, "Cannot verify jobs: "+err.Error())
	}
	res.Capabilities = []model.Capability{
		adapters.Cap("observe", true, true, "/system/info", ""),
		adapters.Cap("graceful_shutdown", err == nil && (major(i.Version) == 24 || major(i.Version) == 25), true, "/system/shutdown", "hardware verification required"),
		adapters.Cap("inhibitor_check", err == nil, true, "/core/get_jobs", ""),
	}
	if len(inh) > 0 {
		res.Warnings = append(res.Warnings, "currently running: "+strings.Join(inh, ", "))
	}
	if major(i.Version) >= 26 {
		res.Warnings = append(res.Warnings, "REST v2.0 may be removed in this release; if calls fail, keep this NAS observe-only and shut it down manually")
	}
	return res, nil
}
