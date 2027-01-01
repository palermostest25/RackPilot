// SPDX-License-Identifier: Apache-2.0
package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
	"github.com/palermostest25/RackPilot/internal/store"
)

type pveGuest struct {
	VMID     int    `json:"vmid"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Node     string `json:"node"`
	Status   string `json:"status"`
	Lock     string `json:"lock,omitempty"`
	HAState  string `json:"hastate,omitempty"`
	Template int    `json:"template,omitempty"`
	config   map[string]any
}

// pve is a read-only fake Proxmox: any request that is not a GET fails.
type pve struct {
	mu     sync.Mutex
	guests []pveGuest
	perms  string
	hidden int // missing from the node's own list
	online int
}

func syncRig(t *testing.T) (*Service, *pve) {
	t.Helper()
	netx.BlockLoopback.Store(false)
	t.Cleanup(func() { netx.BlockLoopback.Store(true) })
	p := &pve{online: 1, perms: `{"/":{"VM.Audit":1,"Sys.Audit":1,"Datastore.Audit":1}}`}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if r.Method != http.MethodGet {
			t.Errorf("sync sent %s %s", r.Method, r.URL.Path)
		}
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		var v any
		switch path {
		case "/version":
			v = map[string]any{"version": "9.1"}
		case "/access/permissions":
			v = json.RawMessage(p.perms)
		case "/cluster/status":
			v = []any{map[string]any{"type": "node", "name": "alpha", "online": p.online}}
		case "/cluster/resources":
			v = p.guests
		case "/cluster/ha/resources", "/nodes/alpha/tasks":
			v = []any{}
		case "/nodes/alpha/qemu", "/nodes/alpha/lxc":
			rows := []pveGuest{}
			for _, g := range p.guests {
				if strings.HasSuffix(path, g.Type) && g.VMID != p.hidden {
					rows = append(rows, g)
				}
			}
			v = rows
		default:
			for _, g := range p.guests {
				if path == fmt.Sprintf("/nodes/alpha/%s/%d/config", g.Type, g.VMID) {
					v = g.config
				}
			}
		}
		if v == nil {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": v})
	}))
	t.Cleanup(srv.Close)
	f, _ := newFleet(t)
	ctx := t.Context()
	in := model.Integration{ID: "pve", Name: "Proxmox", Type: model.MProxmoxNode, SiteID: "site", Username: "api@pve!ctl", Endpoint: srv.URL, TLS: model.TLSConfig{PinSHA256: netx.Fingerprint(srv.Certificate().Raw)}}
	if err := f.st.Put(ctx, store.KindIntegration, in.ID, in); err != nil {
		t.Fatal(err)
	}
	if err := f.v.Put(ctx, in.SecretID(), "fixture", "test"); err != nil {
		t.Fatal(err)
	}
	putSystem(t, f, model.System{ID: "host", Name: "alpha", Kind: model.KindProxmoxNode, SiteID: "site", DomainID: "ups", Methods: []model.Method{{Type: model.MProxmoxNode, IntegrationID: "pve", Roles: []string{"observe", "shutdown"}, Params: map[string]string{"node": "alpha"}}}})
	return f, p
}

func putSystem(t *testing.T, f *Service, s model.System) {
	t.Helper()
	s.Defaults()
	if err := f.st.Put(t.Context(), store.KindSystem, s.ID, s); err != nil {
		t.Fatal(err)
	}
}

func (p *pve) set(g ...pveGuest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.guests = g
}

func lxc(id int, name string, config map[string]any) pveGuest {
	return pveGuest{VMID: id, Name: name, Type: "lxc", Node: "alpha", Status: "running", config: config}
}

func qemu(id int, name string, config map[string]any) pveGuest {
	g := lxc(id, name, config)
	g.Type = "qemu"
	return g
}

func meta(ctime string) map[string]any { return map[string]any{"meta": "ctime=" + ctime, "onboot": 1} }

func open(fn func() error) error { return fn() }

func guestsByID(t *testing.T, f *Service) map[int]model.System {
	t.Helper()
	all, err := store.List[model.System](context.Background(), f.st, store.KindSystem)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int]model.System{}
	for _, s := range all {
		if s.Kind == model.KindGuest {
			if _, twice := out[s.VMID]; twice {
				t.Fatalf("two entries for %d", s.VMID)
			}
			out[s.VMID] = s
		}
	}
	return out
}

func mustSync(t *testing.T, f *Service) []string {
	t.Helper()
	rep, err := f.SyncGuests(t.Context(), open)
	if err != nil {
		t.Fatal(err)
	}
	return rep.Changes
}

func TestNewGuestsJoinTheShutdown(t *testing.T) {
	f, p := syncRig(t)
	tpl := qemu(900, "golden", meta("9"))
	tpl.Template = 1
	p.set(lxc(203, "deploy", meta("1")), lxc(204, "wiki", meta("2")), qemu(268, "zfs-lab", map[string]any{"meta": "creation-qemu=10.1,ctime=3", "smbios1": "uuid=aa-bb"}), tpl)
	if got := mustSync(t, f); len(got) != 3 || !strings.Contains(got[2], "start at boot is off") {
		t.Fatal(got)
	}
	got := guestsByID(t, f)
	if len(got) != 3 {
		t.Fatal(got)
	}
	for id, s := range got {
		if s.ScheduleExcluded || s.ParentID != "host" || s.DomainID != "ups" || s.SiteID != "site" || s.MaxAttempts < 2 || len(s.MethodsFor(model.RoleShutdown)) != 1 || s.Validate() != nil {
			t.Fatalf("%d: %+v", id, s)
		}
	}
	if got := mustSync(t, f); len(got) != 0 {
		t.Fatal("not stable", got)
	}
}

func TestDeletedAndReusedIDs(t *testing.T) {
	f, p := syncRig(t)
	p.set(lxc(101, "old", meta("1")), lxc(102, "kept", meta("2")), qemu(103, "gone", meta("3")))
	mustSync(t, f)
	before := guestsByID(t, f)
	kept := before[102]
	kept.ScheduleExcluded = true
	kept.DependsOn = []string{before[101].ID, before[103].ID}
	putSystem(t, f, kept)
	old := before[101]
	old.AlwaysOn = true
	putSystem(t, f, old)

	// 101 is another container now, 102 was renamed, 103 was deleted.
	p.set(lxc(101, "fresh", meta("11")), lxc(102, "renamed", meta("2")))
	mustSync(t, f)
	after := guestsByID(t, f)
	if len(after) != 2 || after[101].ID == old.ID || after[101].AlwaysOn || after[101].Name != "fresh" {
		t.Fatalf("%+v", after[101])
	}
	if s := after[102]; s.ID != kept.ID || s.Name != "renamed" || !s.ScheduleExcluded || len(s.DependsOn) != 0 {
		t.Fatalf("owner settings changed: %+v", s)
	}
	// Restoring the old container brings its settings back.
	p.set(lxc(101, "old", meta("1")), lxc(102, "renamed", meta("2")))
	mustSync(t, f)
	if s := guestsByID(t, f)[101]; s.ID != old.ID || !s.AlwaysOn {
		t.Fatalf("%+v", s)
	}
	// The same ID as another guest type is never the same guest.
	p.set(qemu(101, "old", meta("1")), lxc(102, "renamed", meta("2")))
	mustSync(t, f)
	if s := guestsByID(t, f)[101]; s.ID == old.ID || s.GuestType != "qemu" {
		t.Fatalf("%+v", s)
	}
}

// Entries from before the sync have no identity yet and may carry a name the
// owner chose. They are adopted, not replaced.
func TestExistingEntriesAreAdopted(t *testing.T) {
	f, p := syncRig(t)
	guest := model.System{ID: "mine", Name: "My web server", Kind: model.KindGuest, ParentID: "host", VMID: 110, GuestType: "lxc", MaxAttempts: 1, ScheduleExcluded: true, Methods: []model.Method{{Type: model.MProxmoxGuest, IntegrationID: "pve", Roles: []string{"observe"}}}}
	putSystem(t, f, guest)
	p.set(lxc(110, "web", map[string]any{}))
	if got := mustSync(t, f); len(got) != 0 {
		t.Fatal(got)
	}
	s := guestsByID(t, f)[110]
	if s.ID != "mine" || s.Name != "My web server" || !s.ScheduleExcluded || len(s.Methods[0].Roles) != 1 || len(s.Identity) == 0 {
		t.Fatalf("%+v", s)
	}
}

func TestSyncFailsClosed(t *testing.T) {
	f, p := syncRig(t)
	p.set(lxc(101, "a", meta("1")), lxc(102, "b", meta("2")))
	mustSync(t, f)
	check := func(name string) {
		t.Helper()
		rep, err := f.SyncGuests(t.Context(), open)
		if err == nil || len(rep.Changes) != 0 || len(guestsByID(t, f)) != 2 {
			t.Fatal(name, rep, err)
		}
	}
	p.set()
	check("no guests at all")
	p.set(lxc(101, "a", meta("1")), lxc(103, "c", meta("3")))
	p.hidden = 103
	check("views disagree")
	p.hidden, p.online = 0, 0
	check("node offline")
	p.online, p.perms = 1, `{"/":{"Sys.Audit":1}}`
	check("partial permissions")
	p.perms = `{"/":{"VM.Audit":1,"Sys.Audit":1}}`
	busy := errors.New("busy")
	if _, err := f.SyncGuests(t.Context(), func(func() error) error { return busy }); !errors.Is(err, busy) || len(guestsByID(t, f)) != 2 {
		t.Fatal(err)
	}
	if _, err := f.settings.Update(t.Context(), map[string]any{"automation.sync_guests": false}); err != nil {
		t.Fatal(err)
	}
	if got := mustSync(t, f); len(got) != 0 || guestsByID(t, f)[103].ID != "" {
		t.Fatal("synced while turned off")
	}
}

// A host RackPilot only watches must not gain guests it may shut down.
func TestSyncNeedsAManagedHost(t *testing.T) {
	f, p := syncRig(t)
	host, _ := store.Get[model.System](t.Context(), f.st, store.KindSystem, "host")
	host.Methods[0].Roles = []string{"observe"}
	putSystem(t, f, host)
	p.set(lxc(101, "a", meta("1")))
	if got := mustSync(t, f); len(got) != 0 || len(guestsByID(t, f)) != 0 {
		t.Fatal(got)
	}
}

func TestGuestProblemsAreExplained(t *testing.T) {
	f, p := syncRig(t)
	locked, ha, paused := lxc(101, "backup-me", meta("1")), lxc(102, "ha", meta("2")), qemu(105, "paused", meta("5"))
	locked.Lock, ha.HAState, paused.Status = "backup", "started", "paused"
	off := qemu(106, "off-no-acpi", map[string]any{"acpi": 0})
	off.Status = "stopped"
	p.set(locked, ha, qemu(103, "no-acpi", map[string]any{"acpi": 0}), qemu(104, "agent", map[string]any{"acpi": 0, "agent": "1"}), paused, off, qemu(107, "fine", meta("7")))
	rep, err := f.SyncGuests(t.Context(), open)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int
	for _, b := range rep.Blockers {
		ids = append(ids, b.VMID)
		if b.Action == "" || b.SystemID == "" || b.Transient != (b.VMID == 101) {
			t.Fatalf("%+v", b)
		}
	}
	if !slices.Equal(ids, []int{101, 102, 103, 105}) {
		t.Fatal(ids, rep.Blockers)
	}
}
