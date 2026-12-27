// SPDX-License-Identifier: Apache-2.0

package proxmox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

// Pool caches API clients per integration.
type Pool struct {
	mu sync.Mutex
	m  map[string]*Client
	// NewClientFn allows tests to inject clients.
	NewClientFn func(endpoint, tokenID, secret string, tlsc model.TLSConfig) (*Client, error)
}

// NewPool creates a pool.
func NewPool() *Pool {
	return &Pool{m: map[string]*Client{}, NewClientFn: func(e, id, s string, t model.TLSConfig) (*Client, error) {
		return NewClient(e, id, s, t, 15*time.Second)
	}}
}

// Client returns a cached client for an integration.
func (p *Pool) Client(ctx context.Context, in *model.Integration, secret func(context.Context) (string, error)) (*Client, error) {
	if in == nil {
		return nil, adapters.ErrNotConfigured
	}
	if secret == nil {
		return nil, fmt.Errorf("%w: API token secret not stored", adapters.ErrNotConfigured)
	}
	sec, err := secret(ctx)
	if err != nil {
		return nil, adapters.ErrNotConfigured
	}
	cfg, _ := json.Marshal([]any{in.Endpoint, in.Username, sec, in.TLS})
	h := sha256.Sum256(cfg)
	key := in.ID + ":" + hex.EncodeToString(h[:])
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.m[key]; ok {
		return c, nil
	}
	c, err := p.NewClientFn(in.Endpoint, in.Username, sec, in.TLS)
	if err != nil {
		return nil, err
	}
	for k := range p.m {
		if strings.HasPrefix(k, in.ID+":") {
			p.m[k].hc.CloseIdleConnections()
			delete(p.m, k)
		}
	}
	p.m[key] = c
	return c, nil
}

// GuestAdapter controls QEMU VMs and LXC containers.
type GuestAdapter struct{ Pool *Pool }

// Type implements adapters.Adapter.
func (GuestAdapter) Type() model.MethodType { return model.MProxmoxGuest }

func (a GuestAdapter) resolve(ctx context.Context, t adapters.Target) (*Client, *Resource, error) {
	c, err := a.Pool.Client(ctx, t.Integration, t.Secret)
	if err != nil {
		return nil, nil, err
	}
	if t.System.VMID <= 0 {
		return c, nil, fmt.Errorf("%w: VMID missing", adapters.ErrNotConfigured)
	}
	res, err := c.Resources(ctx)
	if err != nil {
		return c, nil, err
	}
	var match *Resource
	for i := range res {
		r := res[i]
		if (r.Type == "qemu" || r.Type == "lxc") && r.VMID == t.System.VMID {
			if t.System.GuestType != "" && t.System.GuestType != r.Type {
				return c, nil, &BlockedError{fmt.Sprintf("Proxmox now uses ID %d for a different guest, %s (%s). Update this entry in RackPilot", r.VMID, r.Name, map[string]string{"qemu": "a VM", "lxc": "a container"}[r.Type])}
			}
			if !nodeRE.MatchString(r.Node) {
				return c, nil, &BlockedError{"guest location unknown"}
			}
			if match != nil {
				return c, nil, &BlockedError{"duplicate VMID in cluster inventory; review guest location"}
			}
			match = &res[i]
		}
	}
	if match != nil {
		return c, match, nil
	}
	return c, nil, fmt.Errorf("Proxmox no longer has a guest with ID %d. If it was deleted, remove it from RackPilot", t.System.VMID)
}

// Observe reads the hypervisor's view of the guest. The hypervisor is
// authoritative for a guest's run state, so "stopped" is trusted evidence.
func (a GuestAdapter) Observe(ctx context.Context, t adapters.Target) (model.Evidence, error) {
	c, r, err := a.resolve(ctx, t)
	if err != nil {
		return adapters.Ev(t, netx.APIAvailability(err), false, err.Error()), err
	}
	// A stale running row would skip morning startup and release dependents.
	if r.Status == "running" || r.Status == "stopped" {
		if err := verifyGuest(ctx, c, r); err != nil {
			return adapters.Ev(t, model.StateUnknown, false, err.Error()), err
		}
	}
	detail := fmt.Sprintf("%s %d on node %s: %s", r.Type, r.VMID, r.Node, r.Status)
	if r.Lock != "" {
		detail += " (lock: " + r.Lock + ")"
	}
	switch r.Status {
	case "stopped":
		return adapters.Ev(t, model.StateOff, true, detail), nil
	case "running":
		return adapters.Ev(t, model.StateOn, true, detail), nil
	case "paused", "suspended":
		return adapters.Ev(t, model.StateOn, true, detail+" (paused: not shut down)"), nil
	}
	return adapters.Ev(t, model.StateUnknown, false, detail), nil
}

// BlockedError explains why a guest/node action is refused.
type BlockedError struct{ Reason string }

func (e *BlockedError) Error() string { return e.Reason }

// Shutdown requests a graceful guest shutdown with forceStop=0.
func (a GuestAdapter) Shutdown(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	c, r, err := a.resolve(ctx, t)
	if err != nil {
		return adapters.OpRef{}, err
	}
	if r.Status == "stopped" {
		if err := verifyGuest(ctx, c, r); err != nil {
			return adapters.OpRef{}, err
		}
		return adapters.OpRef{Noop: true, Detail: "already stopped"}, nil
	}
	if r.Status != "running" {
		return adapters.OpRef{}, &BlockedError{"guest is not running normally"}
	}
	if op, err := preflightGuest(ctx, c, r, "shutdown"); err != nil || op.Ref != "" {
		return op, err
	}
	timeout := t.System.ShutdownTimeoutSec
	if timeout <= 0 {
		timeout = 180
	}
	upid, err := c.ShutdownGuest(ctx, r.Node, r.Type, r.VMID, timeout)
	if err != nil {
		return adapters.OpRef{}, err
	}
	return adapters.OpRef{Ref: upid, Detail: fmt.Sprintf("graceful shutdown requested on %s (forceStop=0, timeout %ds)", r.Node, timeout)}, nil
}

// Start starts a stopped guest (no-op if running).
func (a GuestAdapter) Start(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	c, r, err := a.resolve(ctx, t)
	if err != nil {
		return adapters.OpRef{}, err
	}
	if r.Status == "running" {
		if err := verifyGuest(ctx, c, r); err != nil {
			return adapters.OpRef{}, err
		}
		return adapters.OpRef{Noop: true, Detail: "already running: no action sent"}, nil
	}
	if r.Status != "stopped" {
		return adapters.OpRef{}, &BlockedError{"guest is not stopped"}
	}
	if op, err := preflightGuest(ctx, c, r, "start"); err != nil || op.Ref != "" {
		return op, err
	}
	upid, err := c.StartGuest(ctx, r.Node, r.Type, r.VMID)
	if err != nil {
		return adapters.OpRef{}, err
	}
	return adapters.OpRef{Ref: upid, Detail: "start requested on " + r.Node}, nil
}

// Poll checks a UPID.
func (a GuestAdapter) Poll(ctx context.Context, t adapters.Target, op adapters.OpRef) (adapters.OpStatus, error) {
	return pollUPID(ctx, a.Pool, t, op)
}

func pollUPID(ctx context.Context, p *Pool, t adapters.Target, op adapters.OpRef) (adapters.OpStatus, error) {
	if op.Ref == "" {
		return adapters.OpStatus{Done: true, Detail: op.Detail}, nil
	}
	c, err := p.Client(ctx, t.Integration, t.Secret)
	if err != nil {
		return adapters.OpStatus{}, err
	}
	node := upidNode(op.Ref)
	st, err := c.TaskStatus(ctx, node, op.Ref)
	if err != nil {
		return adapters.OpStatus{}, err
	}
	if !strings.EqualFold(st.Status, "stopped") {
		if !strings.EqualFold(st.Status, "running") {
			return adapters.OpStatus{}, errors.New("invalid task status")
		}
		return adapters.OpStatus{Detail: "task running"}, nil
	}
	if st.ExitStatus == "OK" {
		return adapters.OpStatus{Done: true, Detail: "task OK"}, nil
	}
	detail := "task failed: " + c.redact(st.ExitStatus)
	if logs, err := c.TaskLog(ctx, node, op.Ref, 20); err == nil && len(logs) > 0 {
		n := len(logs)
		if n > 3 {
			logs = logs[n-3:]
		}
		detail += " | " + strings.Join(logs, " | ")
	}
	return adapters.OpStatus{Done: true, Failed: true, Detail: detail}, nil
}

// upidNode extracts the node from UPID:node:pid:pstart:starttime:type:id:user:
func upidNode(upid string) string {
	p := strings.Split(upid, ":")
	if len(p) > 2 && p[0] == "UPID" && nodeRE.MatchString(p[1]) {
		return p[1]
	}
	return ""
}

// Test performs a read-only check.
func (a GuestAdapter) Test(ctx context.Context, t adapters.Target) (adapters.TestResult, error) {
	ev, err := a.Observe(ctx, t)
	if err != nil {
		return adapters.TestResult{OK: false, Message: err.Error()}, nil
	}
	return adapters.TestResult{OK: true, Message: ev.Detail, Capabilities: []model.Capability{
		adapters.Cap("observe", true, true, "proxmox api", "hypervisor run state"),
		adapters.Cap("graceful_shutdown", true, true, "proxmox api", "status/shutdown forceStop=0"),
		adapters.Cap("start", true, true, "proxmox api", "status/start"),
		adapters.Cap("force_stop", false, false, "rackpilot policy", "never used"),
	}}, nil
}

// NodeAdapter controls Proxmox VE nodes.
type NodeAdapter struct{ Pool *Pool }

// Type implements adapters.Adapter.
func (NodeAdapter) Type() model.MethodType { return model.MProxmoxNode }

func nodeName(t adapters.Target) string {
	if n := t.Param("node"); n != "" {
		return n
	}
	return t.System.Name
}

// Observe reports a node as on when the API answers. An unreachable API is
// NOT evidence of off: off must come from BMC/UPS/outlet evidence.
func (a NodeAdapter) Observe(ctx context.Context, t adapters.Target) (model.Evidence, error) {
	c, err := a.Pool.Client(ctx, t.Integration, t.Secret)
	if err != nil {
		return adapters.Ev(t, model.StateUnknown, false, err.Error()), err
	}
	st, err := c.NodeStatus(ctx, nodeName(t))
	if err != nil {
		return adapters.Ev(t, netx.APIAvailability(err), false, "API not answering: "+err.Error()), err
	}
	up, ok := st["uptime"].(float64)
	if !ok {
		return adapters.Ev(t, model.StateUnknown, false, "missing node uptime"), errors.New("invalid node status")
	}
	return adapters.Ev(t, model.StateOn, true, fmt.Sprintf("node %s up %s", nodeName(t), (time.Duration(up)*time.Second).String())), nil
}

// Shutdown re-verifies, immediately before the request, that no guest is
// running on the node and that the cluster keeps quorum (unless this is a
// planned full-cluster shutdown), then requests a node shutdown.
func (a NodeAdapter) Shutdown(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	c, err := a.Pool.Client(ctx, t.Integration, t.Secret)
	if err != nil {
		return adapters.OpRef{}, err
	}
	node := nodeName(t)
	if err := PreflightNodeShutdown(ctx, c, node, t.Param("planned_full_cluster") == "true", t.Param("ignore_vmids")); err != nil {
		return adapters.OpRef{}, err
	}
	if err := c.ShutdownNode(ctx, node); err != nil {
		return adapters.OpRef{}, err
	}
	return adapters.OpRef{Detail: "node shutdown requested for " + node + " (verify off via BMC/UPS)"}, nil
}

// Start is not possible through the API of a powered-off node.
func (NodeAdapter) Start(context.Context, adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, fmt.Errorf("%w: a powered-off node is started through its BMC, PiKVM ATX or Wake-on-LAN", adapters.ErrUnsupported)
}

// Poll is unsupported (node shutdown has no UPID); verification is via BMC.
func (NodeAdapter) Poll(context.Context, adapters.Target, adapters.OpRef) (adapters.OpStatus, error) {
	return adapters.OpStatus{}, adapters.ErrUnsupported
}

// RequiredPrivs lists privileges RackPilot needs (PVE 9 names).
var RequiredPrivs = []string{"Sys.Audit", "VM.Audit", "Datastore.Audit", "VM.PowerMgmt", "Sys.PowerMgmt", "VM.GuestAgent.Audit"}

// Test checks version, cluster status and token privileges, read-only.
func (a NodeAdapter) Test(ctx context.Context, t adapters.Target) (adapters.TestResult, error) {
	return TestIntegration(ctx, a.Pool, t.Integration, t.Secret)
}

// TestIntegration is shared by node and integration tests.
func TestIntegration(ctx context.Context, p *Pool, in *model.Integration, secret func(context.Context) (string, error)) (adapters.TestResult, error) {
	c, err := p.Client(ctx, in, secret)
	if err != nil {
		return adapters.TestResult{OK: false, Message: err.Error()}, nil
	}
	v, err := c.Version(ctx)
	if err != nil {
		return adapters.TestResult{OK: false, Message: "API not reachable: " + err.Error()}, nil
	}
	res := adapters.TestResult{OK: true, Version: v.Version, Message: "Proxmox VE " + v.Version}
	cs, err := c.ClusterStatus(ctx)
	if err == nil {
		for _, e := range cs {
			if e.Type == "cluster" {
				res.Identity = fmt.Sprintf("cluster %s (%d nodes, quorate=%d)", e.Name, e.Nodes, e.Quorate)
			}
		}
		if res.Identity == "" {
			for _, e := range cs {
				if e.Type == "node" {
					res.Identity = "standalone node " + e.Name
				}
			}
		}
	}
	if res.Identity == "" || v.Version == "" {
		return adapters.TestResult{Message: "missing cluster identity or version"}, nil
	}
	perms, err := c.Permissions(ctx, "/")
	if err != nil {
		res.Warnings = append(res.Warnings, "Cannot read token permissions")
	}
	privs := RequiredPrivs
	if strings.HasPrefix(v.Version, "8.") || strings.HasPrefix(v.Version, "7.") {
		privs = []string{"Sys.Audit", "VM.Audit", "Datastore.Audit", "VM.PowerMgmt", "Sys.PowerMgmt", "VM.Monitor"}
	}
	if err == nil {
		for _, pv := range privs {
			has := perms[pv] == 1 || perms[pv] == 0 && hasKey(perms, pv)
			res.Capabilities = append(res.Capabilities, adapters.Cap(pv, has, true, "/access/permissions", ""))
			if !has {
				res.Warnings = append(res.Warnings, "token lacks "+pv+" on /")
			}
		}
		if perms["Sys.Modify"] == 1 || perms["Permissions.Modify"] == 1 {
			res.Warnings = append(res.Warnings, "token has broad privileges (Sys.Modify/Permissions.Modify); use the least-privilege role RackPilot generates")
		}
	}
	return res, nil
}

func hasKey(m map[string]int, k string) bool { _, ok := m[k]; return ok }

// IsBlocked reports whether err is a policy block (not a transport failure).
func IsBlocked(err error) bool {
	var b *BlockedError
	return errors.As(err, &b)
}
