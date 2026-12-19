// SPDX-License-Identifier: Apache-2.0
package power

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/shelly/shellyfake"
	"github.com/palermostest25/RackPilot/internal/adapters/tapo/tapofake"
	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
	"github.com/palermostest25/RackPilot/internal/store"
)

func plugRig(t *testing.T, source, host string) (*rig, model.Outlet) {
	t.Helper()
	netx.BlockLoopback.Store(false)
	t.Cleanup(func() { netx.BlockLoopback.Store(true) })
	r := newRig(t, false)
	ctx := context.Background()
	o := model.Outlet{ID: "strip", Name: "Strip", DomainID: "rack", Source: source, Host: host}
	if err := r.st.Put(ctx, store.KindOutlet, o.ID, o); err != nil {
		t.Fatal(err)
	}
	srv := model.System{ID: "srv", Name: "srv", Kind: model.KindServer, DomainID: "rack", OutletIDs: []string{"strip"}}
	srv.Defaults()
	if err := r.st.Put(ctx, store.KindSystem, srv.ID, srv); err != nil {
		t.Fatal(err)
	}
	return r, o
}

func commission(t *testing.T, r *rig, id string) model.Outlet {
	t.Helper()
	ctx := context.Background()
	o, err := store.Get[model.Outlet](ctx, r.st, store.KindOutlet, id)
	if err != nil {
		t.Fatal(err)
	}
	o.Commissioned, o.CutEnabled = true, true
	if err := r.st.Put(ctx, store.KindOutlet, id, o); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestTapoPlugConnectBindSwitch(t *testing.T) {
	f := tapofake.New("me@example.invalid", "pw", true)
	defer f.Close()
	r, _ := plugRig(t, "tapo", f.Addr())
	ctx := context.Background()
	if _, err := r.s.connectPlug(ctx, PlugRequest{ID: "strip", Source: "tapo", Host: f.Addr(), Username: "me@example.invalid", Password: "bad"}); err == nil {
		t.Fatal("wrong password accepted")
	}
	out, err := r.s.connectPlug(ctx, PlugRequest{ID: "strip", Source: "tapo", Host: f.Addr(), Username: "me@example.invalid", Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	if o := out.(map[string]any)["outlet"].(model.Outlet); o.DeviceID != f.DeviceID || o.Model != "P110M" || o.Commissioned {
		t.Fatalf("bound outlet %+v", o)
	}
	o := commission(t, r, "strip")
	if err := r.s.Off(ctx, o); err == nil || !strings.Contains(err.Error(), "not armed") {
		t.Fatalf("disarmed switch: %v", err)
	}
	r.armed = true
	if err := r.s.Off(ctx, o); err != nil || f.On() {
		t.Fatalf("off: %v on=%v", err, f.On())
	}
	if st, _ := r.s.State(ctx, o); st != "off" {
		t.Fatalf("state %s", st)
	}
	if w, err := r.s.PowerW(ctx, o); err != nil || w != 0 {
		t.Fatalf("power %v %v", w, err)
	}
	// Restoring needs fresh UPS data on mains.
	if err := r.s.On(ctx, o); err == nil || f.On() {
		t.Fatal("restored power without UPS data")
	}
	for _, tc := range []struct {
		status string
		offset time.Duration
	}{{"OB", 0}, {"OFF", 0}, {"OL OFF", 0}, {"", 0}, {"OL", -31 * time.Second}, {"OL", time.Minute}} {
		r.feed(tc.status, 80, time.Now().Add(tc.offset))
		if err := r.s.On(ctx, o); err == nil || f.On() {
			t.Fatalf("restored power with invalid mains evidence %+v", tc)
		}
	}
	r.feed("OL", 100, time.Now())
	if err := r.s.On(ctx, o); err != nil || !f.On() {
		t.Fatalf("on: %v", err)
	}
	// Credentials live in the vault, never in the outlet record.
	saved, _ := store.Get[model.Outlet](ctx, r.st, store.KindOutlet, "strip")
	if !r.s.vault.Has(ctx, saved.SecretID()) {
		t.Fatal("credentials not stored")
	}
}

func TestPlugIdentityMismatchRefused(t *testing.T) {
	f := tapofake.New("me@example.invalid", "pw", true)
	defer f.Close()
	r, _ := plugRig(t, "tapo", f.Addr())
	ctx := context.Background()
	if _, err := r.s.connectPlug(ctx, PlugRequest{ID: "strip", Source: "tapo", Host: f.Addr(), Username: "me@example.invalid", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	o := commission(t, r, "strip")
	r.armed = true
	// A different plug now answers at the same address.
	o2 := tapofake.New("me@example.invalid", "pw", true)
	defer o2.Close()
	f.DeviceID = o2.DeviceID
	r.s.dropPlug("strip")
	if err := r.s.Off(ctx, o); err == nil || !f.On() {
		t.Fatalf("switched an unknown device: %v", err)
	}
	for _, m := range f.Methods() {
		if m == "set_device_info" {
			t.Fatal("switch command sent to a mismatched device")
		}
	}
}

func TestPlugRequiresMappedLoadAndConnection(t *testing.T) {
	f := tapofake.New("me@example.invalid", "pw", true)
	defer f.Close()
	r, _ := plugRig(t, "tapo", f.Addr())
	ctx := context.Background()
	r.armed = true
	o := commission(t, r, "strip")
	if err := r.s.Off(ctx, o); err == nil || !strings.Contains(err.Error(), "connect the smart plug") {
		t.Fatalf("unconnected plug switched: %v", err)
	}
	if len(f.Methods()) != 0 {
		t.Fatal("contacted an unconnected plug")
	}
}

func TestShellyPlugConnectAndSwitch(t *testing.T) {
	d := shellyfake.New("devpass", true)
	defer d.Close()
	r, _ := plugRig(t, "shelly", d.Addr())
	ctx := context.Background()
	if _, err := r.s.connectPlug(ctx, PlugRequest{ID: "strip", Source: "shelly", Host: d.Addr(), Index: "0", Password: "devpass"}); err != nil {
		t.Fatal(err)
	}
	o := commission(t, r, "strip")
	r.armed = true
	if err := r.s.Off(ctx, o); err != nil || d.On() {
		t.Fatalf("off: %v", err)
	}
	r.s.pollPlugs(ctx)
	if rd := r.s.plugReadings()["strip"]; rd.Error != "" || rd.On || !rd.Metered {
		t.Fatalf("reading %+v", rd)
	}
}

func TestOutagePolicyCutsAndRestoresOutlets(t *testing.T) {
	r := newRig(t, true)
	ctx := context.Background()
	d, _ := store.Get[model.Domain](ctx, r.st, store.KindDomain, "rack")
	d.Policy.OutletCut = true
	_ = r.st.Put(ctx, store.KindDomain, "rack", d)
	_ = r.st.Put(ctx, store.KindOutlet, "strip", model.Outlet{ID: "strip", Name: "Strip", DomainID: "rack", Source: "tapo", Host: "192.0.2.50", DeviceID: "D1", Commissioned: true, CutEnabled: true, UnverifiedGraceMin: 10})
	vm, _ := store.Get[model.System](ctx, r.st, store.KindSystem, "vm")
	vm.OutletIDs = []string{"strip"}
	_ = r.st.Put(ctx, store.KindSystem, "vm", vm)
	j := &journal{DomainID: "rack", OBSince: time.Now()}
	job, err := r.s.issue(ctx, d, j, engineEffect("start_shutdown"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range job.Plan.Steps {
		found = found || s.SystemID == "strip"
	}
	if !found || !job.Meta.OutletCut {
		t.Fatalf("outage shutdown has no outlet cut: %+v", job.Plan.Steps)
	}
	inv := mustInv(t, r)
	job.DryRun, job.State = false, engine.JobCompleted
	targets := []string{"vm"}
	if got := recoveryOutlets(inv, "rack", job, targets); len(got) != 0 {
		t.Fatalf("unexecuted cut restored %v", got)
	}
	for i := range job.Steps {
		if job.Steps[i].Action == engine.ActOutletOff {
			job.Steps[i].State = engine.StepDone
		}
	}
	if got := recoveryOutlets(inv, "rack", job, nil); len(got) != 0 {
		t.Fatalf("restored an outlet with no selected loads %v", got)
	}
	if got := recoveryOutlets(inv, "rack", job, targets); len(got) != 1 || got[0] != "strip" {
		t.Fatalf("recovery outlets %v", got)
	}
	d.Policy.OutletCut = false
	_ = r.st.Put(ctx, store.KindDomain, "rack", d)
	_ = r.s.ex.Cancel(ctx, job.ID, "t", "t")
	j2 := &journal{DomainID: "rack", OBSince: time.Now().Add(time.Second)}
	job2, err := r.s.issue(ctx, d, j2, engineEffect("start_shutdown"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range job2.Plan.Steps {
		if s.SystemID == "strip" {
			t.Fatal("outlet cut without the policy option")
		}
	}
}

func engineEffect(kind string) engine.Effect {
	switch kind {
	case "start_shutdown":
		return engine.Effect{Kind: engine.EffStartShutdown, Message: "test outage"}
	}
	return engine.Effect{Kind: engine.EffStartRecovery, Message: "test recovery"}
}

func mustInv(t *testing.T, r *rig) *engine.Inventory {
	inv, err := engine.LoadInventory(context.Background(), r.st)
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func TestShellyMissingPowerCannotSatisfyStandbyLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var rpc struct {
			ID     int
			Method string
		}
		if err := json.NewDecoder(req.Body).Decode(&rpc); err != nil {
			t.Error(err)
			return
		}
		result := map[string]any{"id": "demo", "gen": 2}
		if rpc.Method == "Switch.GetStatus" {
			result = map[string]any{"id": 0, "output": true}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": rpc.ID, "result": result})
	}))
	defer server.Close()
	r, o := plugRig(t, "shelly", server.Listener.Addr().String())
	o.DeviceID = "demo"
	p, err := dial(t.Context(), o, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	r.s.plugs.clients[r.s.plugKey(o)] = p
	if _, err := r.s.PowerW(t.Context(), o); err == nil || !strings.Contains(err.Error(), "does not meter") {
		t.Fatalf("missing meter was treated as standby power: %v", err)
	}
}
