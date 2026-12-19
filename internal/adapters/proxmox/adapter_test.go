// SPDX-License-Identifier: Apache-2.0
package proxmox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

const (
	upid    = "UPID:beta:pid:time:start:qmshutdown:101:api@pve:"
	status  = `[{"type":"node","name":"beta","online":1}]`
	stopped = `[{"type":"node","node":"beta","status":"online"},{"node":"beta","type":"qemu","vmid":101,"status":"stopped"}]`
	running = `[{"type":"node","node":"beta","status":"online"},{"node":"beta","type":"qemu","vmid":101,"status":"running"}]`
)

type api struct {
	mu    sync.Mutex
	data  map[string]string
	posts []string
}

func (a *api) set(path, body string) { a.mu.Lock(); defer a.mu.Unlock(); a.data[path] = body }
func (a *api) count() int            { a.mu.Lock(); defer a.mu.Unlock(); return len(a.posts) }
func fixture(t *testing.T) (*api, *Pool, adapters.Target) {
	t.Helper()
	netx.BlockLoopback.Store(false)
	t.Cleanup(func() { netx.BlockLoopback.Store(true) })
	a := &api{data: map[string]string{
		"/version":                              `{"version":"9.1"}`,
		"/cluster/resources":                    running,
		"/cluster/status":                       status,
		"/cluster/ha/resources":                 "[]",
		"/access/permissions":                   `{"/":{"VM.Audit":1,"Sys.Audit":1,"Datastore.Audit":1},"/nodes/beta":{"Sys.Audit":0}}`,
		"/nodes/beta/tasks":                     "[]",
		"/nodes/beta/qemu":                      "[]",
		"/nodes/beta/lxc":                       "[]",
		"/nodes/beta/qemu/101/config":           `{"ostype":"win11","agent":"enabled=1","onboot":1,"acpi":0,"scsi0":"local:disk","hostpci0":"device"}`,
		"/nodes/beta/qemu/101/status/current":   `{"status":"running"}`,
		"/nodes/beta/qemu/101/status/shutdown":  fmt.Sprintf("%q", upid),
		"/nodes/beta/tasks/" + upid + "/status": `{"status":"stopped","exitstatus":"OK"}`,
		"/nodes/beta/tasks/" + upid + "/log":    `[{"n":1,"t":"timeout fixture-secret"}]`,
		"/nodes/beta/status":                    "null",
	}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if r.Header.Get("Authorization") != "PVEAPIToken=api@pve!ctl=fixture-secret" {
			t.Error("token header")
		}
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if r.Method != "GET" {
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			a.posts = append(a.posts, path)
			switch path {
			case "/nodes/beta/status":
				if r.PostForm.Encode() != "command=shutdown" {
					t.Error("unexpected host operation")
				}
			case "/nodes/beta/qemu/101/status/shutdown", "/nodes/beta/lxc/101/status/shutdown":
				if r.PostForm.Encode() != "forceStop=0&timeout=180" {
					t.Error("unsafe shutdown parameters")
				}
			case "/nodes/beta/qemu/101/agent/ping", "/nodes/beta/qemu/101/status/start":
			default:
				t.Errorf("unexpected mutation %s", path)
			}
		}
		v, ok := a.data[path]
		if !ok || v == "denied" {
			http.Error(w, "fixture-secret", 403)
			return
		}
		fmt.Fprintf(w, `{"data":%s}`, v)
	}))
	t.Cleanup(srv.Close)
	return a, NewPool(), adapters.Target{System: model.System{Name: "beta", GuestType: "qemu", VMID: 101}, Parent: &model.System{Name: "alpha"}, Integration: &model.Integration{Username: "api@pve!ctl", Endpoint: srv.URL, TLS: model.TLSConfig{PinSHA256: netx.Fingerprint(srv.Certificate().Raw)}}, Secret: func(context.Context) (string, error) { return "fixture-secret", nil }}
}

func TestGuestLifecycle(t *testing.T) {
	a, p, target := fixture(t)
	g := GuestAdapter{p}
	ctx := t.Context()
	op, err := g.Shutdown(ctx, target)
	if err != nil || op.Ref != upid {
		t.Fatal(op, err)
	}
	poll, err := g.Poll(ctx, target, op)
	if err != nil || !poll.Done || poll.Failed {
		t.Fatal(poll, err)
	}
	ev, err := g.Observe(ctx, target)
	if err != nil || ev.State != model.StateOn {
		t.Fatal("task success is not off", ev, err)
	}
	a.set("/nodes/beta/tasks/"+upid+"/status", `{"status":"stopped","exitstatus":"ERROR"}`)
	poll, err = g.Poll(ctx, target, op)
	if err != nil || !poll.Failed || !strings.Contains(poll.Detail, "timeout") || strings.Contains(poll.Detail, "fixture-secret") {
		t.Fatal(poll, err)
	}
	a.set("/cluster/resources", stopped)
	ev, err = g.Observe(ctx, target)
	if err == nil || ev.Trusted || ev.State == model.StateOff {
		t.Fatal("stale stopped evidence")
	}
	a.set("/nodes/beta/qemu/101/status/current", `{"status":"stopped"}`)
	ev, err = g.Observe(ctx, target)
	if err != nil || !ev.Trusted || ev.State != model.StateOff {
		t.Fatal(ev, err)
	}
	if op, err = g.Shutdown(ctx, target); err != nil || !op.Noop || a.count() != 1 {
		t.Fatal(op, err)
	}
	a.set("/nodes/beta/qemu/101/status/start", fmt.Sprintf("%q", strings.Replace(upid, "qmshutdown", "qmstart", 1)))
	if _, err = g.Start(ctx, target); err != nil || a.count() != 2 {
		t.Fatal(err)
	}
	a.set("/cluster/resources", strings.ReplaceAll(running, "qemu", "lxc"))
	target.System.GuestType = "lxc"
	for _, path := range []string{"config", "status/current", "status/shutdown"} {
		a.set("/nodes/beta/lxc/101/"+path, a.data["/nodes/beta/qemu/101/"+path])
	}
	a.set("/nodes/beta/lxc/101/status/shutdown", fmt.Sprintf("%q", strings.Replace(upid, "qmshutdown", "vzshutdown", 1)))
	a.set("/nodes/beta/lxc/101/status/current", `{"status":"running"}`)
	if _, err = g.Shutdown(ctx, target); err != nil || a.count() != 3 {
		t.Fatal(err)
	}
}

func TestGuestBlockers(t *testing.T) {
	a, p, target := fixture(t)
	g := GuestAdapter{p}
	for _, tc := range [][2]string{
		{"/cluster/resources", strings.Replace(running, `"vmid"`, `"hastate":"started","vmid"`, 1)},
		{"/cluster/resources", strings.Replace(running, "qemu", "lxc", 1)},
		{"/cluster/resources", strings.Replace(running, "running", "paused", 1)},
		{"/cluster/status", `[{"type":"cluster","quorate":0,"nodes":1}]`},
		{"/nodes/beta/qemu/101/config", `{"lock":"backup"}`},
		{"/nodes/beta/tasks", "denied"}, {"/nodes/beta/tasks", "null"}, {"/nodes/beta/tasks", `[{"type":"migrate","status":"RUNNING"}]`},
		{"/nodes/beta/qemu/101/status/current", "denied"},
	} {
		old := a.data[tc[0]]
		a.set(tc[0], tc[1])
		if _, err := g.Shutdown(t.Context(), target); err == nil || strings.Contains(err.Error(), "fixture-secret") {
			t.Fatal(tc, err)
		}
		a.set(tc[0], old)
	}
	a.set("/nodes/beta/tasks", fmt.Sprintf(`[{"id":"101","type":"qmshutdown","status":"RUNNING","upid":%q}]`, upid))
	op, err := g.Shutdown(t.Context(), target)
	if err != nil || op.Ref != upid || a.count() != 0 {
		t.Fatal(op, err)
	}
	a.set("/nodes/beta/tasks", "[]")
	a.set("/nodes/beta/qemu/101/status/shutdown", "null")
	if _, err = g.Shutdown(t.Context(), target); !errors.Is(err, adapters.ErrAmbiguous) {
		t.Fatal(err)
	}
}

func TestNodeVetoes(t *testing.T) {
	a, p, target := fixture(t)
	n := NodeAdapter{p}
	target.Method.Params = map[string]string{"ignore_vmids": "101"}
	a.set("/cluster/resources", stopped)
	for _, tc := range [][2]string{
		{"/cluster/resources", running}, {"/cluster/resources", "[]"},
		{"/cluster/resources", `[{"node":"beta","type":"node","status":"online"},{"type":"storage","node":"beta","plugintype":"rbd"}]`},
		{"/access/permissions", `{"/":{"Sys.Audit":1}}`},
		{"/nodes/beta/tasks", "denied"}, {"/nodes/beta/tasks", `[{"type":"vncshell"},{"status":"RUNNING","type":"vzdump"}]`},
		{"/nodes/beta/qemu", `[{"vmid":101,"status":"running"}]`},
		{"/nodes/beta/lxc", "null"},
		{"/cluster/ha/resources", `[{"sid":"vm:101","state":"started"}]`},
		{"/cluster/status", `[{"type":"node","name":"beta","online":0}]`},
	} {
		old := a.data[tc[0]]
		a.set(tc[0], tc[1])
		if _, err := n.Shutdown(t.Context(), target); err == nil {
			t.Fatal(tc)
		}
		a.set(tc[0], old)
	}
	a.set("/cluster/status", `[{"type":"cluster","nodes":3,"quorate":1},{"type":"node","name":"beta","online":1},{"type":"node","name":"a","online":1},{"type":"node","name":"c","online":1}]`)
	a.set("/cluster/config/nodes", `[{"node":"beta","quorum_votes":2},{"node":"a"},{"node":"c"}]`)
	a.set("/cluster/config/qdevice", "{}")
	if _, err := n.Shutdown(t.Context(), target); !IsBlocked(err) || a.count() != 0 {
		t.Fatal(err)
	}
	a.set("/cluster/config/nodes", `[{"node":"beta"},{"node":"a"},{"node":"c"}]`)
	if _, err := n.Shutdown(t.Context(), target); err != nil || a.count() != 1 {
		t.Fatal(err)
	}
}

func TestInventoryAndDiagnostics(t *testing.T) {
	a, p, target := fixture(t)
	ctx := t.Context()
	c, err := p.Client(ctx, target.Integration, target.Secret)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := FetchInventory(ctx, c)
	if err != nil || len(inv.Guests) != 1 || !inv.Guests[0].AgentEnabled || !inv.Guests[0].OnBoot || len(inv.Guests[0].Storage) != 1 || len(inv.Guests[0].Passthrough) != 1 || a.count() != 0 {
		t.Fatal(inv, err)
	}
	a.set("/nodes/beta/tasks", fmt.Sprintf(`[{"type":"qmshutdown","status":"ERROR","upid":%q}]`, upid))
	for _, kind := range []string{"", "kemp"} {
		d, err := Diagnose(ctx, c, 101, kind)
		if err != nil || !strings.HasPrefix(d.AgentPing, "failed") || len(d.LastShutdown) != 1 || len(d.Remediation) < 2 || len(d.Findings) < 3 {
			t.Fatal(d, err)
		}
		if kind == "kemp" && d.Remediation[0].Command != "" {
			t.Fatal("appliance command")
		}
	}
	if r, err := TestIntegration(ctx, p, target.Integration, target.Secret); err != nil || !r.OK || len(r.Warnings) == 0 {
		t.Fatal(r, err)
	}
	target.Integration.TLS.ServerName = "changed"
	if other, err := p.Client(ctx, target.Integration, target.Secret); err != nil || other == c {
		t.Fatal("TLS configuration reused")
	}
}

func TestSingleNodeInventoryAndConsole(t *testing.T) {
	a, p, target := fixture(t)
	n := NodeAdapter{p}
	a.set("/cluster/resources", stopped)
	a.set("/cluster/status", `[{"type":"cluster","nodes":1,"quorate":1},{"type":"node","name":"beta","online":1}]`)
	a.set("/cluster/config/qdevice", "{}")
	a.set("/nodes/beta/tasks", `[{"type":"vncshell"},{"type":"vzdump"}]`)
	if err := n.CheckNodeTasks(t.Context(), target); err == nil {
		t.Fatal("backup permitted")
	}
	a.set("/nodes/beta/tasks", `[{"type":"vncproxy","status":"RUNNING"},{"type":"vncshell","status":"RUNNING"}]`)
	if err := n.CheckNodeTasks(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	a.set("/cluster/config/nodes", `[{"node":"beta","quorum_votes":"1"},{"node":"peer"}]`)
	if _, err := n.Shutdown(t.Context(), target); err == nil {
		t.Fatal("incomplete membership")
	}
	a.set("/cluster/config/nodes", `[{"node":"beta","quorum_votes":"1"}]`)
	if _, err := n.Shutdown(t.Context(), target); err != nil || a.count() != 1 {
		t.Fatal(err)
	}
}

func TestGuestEvidenceRequiresCurrentUnambiguousIdentity(t *testing.T) {
	a, p, target := fixture(t)
	g := GuestAdapter{p}
	for _, tc := range []struct{ resources, local string }{
		{running, `{"status":"stopped"}`},
		{running, `{"status":"running","vmid":102}`},
		{stopped, `{"status":"stopped","lock":"migrate"}`},
		{strings.TrimSuffix(stopped, "]") + `,{"node":"other","type":"qemu","vmid":101,"status":"running"}]`, `{"status":"stopped"}`},
	} {
		a.set("/cluster/resources", tc.resources)
		a.set("/nodes/beta/qemu/101/status/current", tc.local)
		ev, err := g.Observe(t.Context(), target)
		if err == nil || ev.Trusted || ev.State == model.StateOff || ev.State == model.StateOn {
			t.Fatal(tc, ev, err)
		}
	}
	if a.count() != 0 {
		t.Fatal("observation issued a command")
	}
}

func TestMismatchedTaskCannotBeAdoptedOrRetried(t *testing.T) {
	a, p, target := fixture(t)
	g := GuestAdapter{p}
	other := strings.Replace(upid, ":101:", ":102:", 1)
	a.set("/nodes/beta/tasks", fmt.Sprintf(`[{"id":"101","type":"qmshutdown","upid":%q}]`, other))
	if _, err := g.Shutdown(t.Context(), target); !IsBlocked(err) || a.count() != 0 {
		t.Fatal(err)
	}
	a.set("/nodes/beta/tasks", "[]")
	a.set("/nodes/beta/qemu/101/status/shutdown", fmt.Sprintf("%q", other))
	if _, err := g.Shutdown(t.Context(), target); !errors.Is(err, adapters.ErrAmbiguous) || a.count() != 1 {
		t.Fatal(err)
	}
}
