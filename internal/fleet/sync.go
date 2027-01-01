// SPDX-License-Identifier: Apache-2.0

package fleet

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/proxmox"
	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// SyncGuests keeps the registered guests of every Proxmox host that RackPilot
// shuts down equal to what Proxmox has. New guests join the shutdown, deleted
// ones leave it, and a reused ID becomes a new entry. Owner settings such as
// "always on" or "leave out of schedules" are never changed. It reports what
// would hold a host up. Proxmox itself is only read.
func (f *Service) SyncGuests(ctx context.Context, guard func(func() error) error) (engine.GuestReport, error) {
	var rep engine.GuestReport
	if f.demo || !f.settings.Bool("automation.sync_guests") {
		return rep, nil
	}
	systems, err := store.List[model.System](ctx, f.st, store.KindSystem)
	if err != nil {
		return rep, err
	}
	integrations, err := store.List[model.Integration](ctx, f.st, store.KindIntegration)
	if err != nil {
		return rep, err
	}
	var errs []error
	for _, in := range integrations {
		if len(managedNodes(in.ID, systems)) == 0 {
			continue
		}
		inv, err := f.completeInventory(ctx, in)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var changes []string
		err = guard(func() error {
			changes, err = f.applySync(ctx, in, inv)
			return err
		})
		rep.Changes = append(rep.Changes, changes...)
		if err != nil {
			errs = append(errs, err)
		}
		// Read again: new guests have an ID to report problems against now.
		if systems, err = store.List[model.System](ctx, f.st, store.KindSystem); err != nil {
			return rep, err
		}
		rep.Blockers = append(rep.Blockers, guestBlockers(in.ID, systems, inv)...)
	}
	return rep, errors.Join(errs...)
}

func (f *Service) completeInventory(ctx context.Context, in model.Integration) (*proxmox.Inventory, error) {
	secret, err := f.v.Get(ctx, in.SecretID())
	if err != nil {
		return nil, errors.New("the Proxmox API token is missing")
	}
	c, err := proxmox.NewClient(in.Endpoint, in.Username, secret, in.TLS, 12*time.Second)
	if err != nil {
		return nil, err
	}
	return proxmox.CompleteInventory(ctx, c)
}

func (f *Service) applySync(ctx context.Context, in model.Integration, inv *proxmox.Inventory) ([]string, error) {
	systems, err := store.List[model.System](ctx, f.st, store.KindSystem)
	if err != nil {
		return nil, err
	}
	retired, err := store.List[model.System](ctx, f.st, store.KindRetired)
	if err != nil {
		return nil, err
	}
	p, err := planSync(in, systems, retired, inv)
	if err != nil || len(p.save)+len(p.retire)+len(p.revive) == 0 {
		return nil, err
	}
	now := time.Now().UTC()
	err = f.st.Tx(ctx, func(tx *sql.Tx) error {
		del := func(kind, id string) error {
			_, err := tx.ExecContext(ctx, "DELETE FROM docs WHERE kind=? AND id=?", kind, id)
			return err
		}
		for _, s := range p.retire {
			s.UpdatedAt = now
			if err := store.PutTx(ctx, tx, store.KindRetired, s.ID, s); err != nil {
				return err
			}
			if err := del(store.KindSystem, s.ID); err != nil {
				return err
			}
		}
		for _, id := range p.revive {
			if err := del(store.KindRetired, id); err != nil {
				return err
			}
		}
		for _, s := range p.save {
			s.UpdatedAt = now
			if s.CreatedAt.IsZero() {
				s.CreatedAt = now
			}
			if err := store.PutTx(ctx, tx, store.KindSystem, s.ID, s); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, c := range p.changes {
		f.bus.Emit(ctx, events.Event{Category: "inventory.guest", Target: in.ID, Message: c, Severity: model.SevInfo})
	}
	return p.changes, nil
}

// managedNodes maps node names to the hosts RackPilot may shut down.
func managedNodes(integration string, systems []model.System) map[string]model.System {
	out := map[string]model.System{}
	for _, s := range systems {
		if s.Kind != model.KindProxmoxNode {
			continue
		}
		for _, m := range s.Methods {
			if m.Type == model.MProxmoxNode && m.IntegrationID == integration && m.HasRole(model.RoleShutdown) {
				name := m.Params["node"]
				if name == "" {
					name = s.Name
				}
				out[name] = s
			}
		}
	}
	return out
}

func guestOf(s model.System, integration string) bool {
	return s.Kind == model.KindGuest && slices.ContainsFunc(s.Methods, func(m model.Method) bool {
		return m.Type == model.MProxmoxGuest && m.IntegrationID == integration
	})
}

func guestIdentity(g proxmox.GuestInfo) []string {
	return append(slices.Clone(g.Identity), "name="+g.Name)
}

// sameGuest decides whether an ID still means the same guest. Any shared
// lifelong mark or the same name is enough; entries without marks are adopted.
func sameGuest(s model.System, g proxmox.GuestInfo) bool {
	if s.GuestType != g.Type {
		return false
	}
	return len(s.Identity) == 0 || s.Name == g.Name || slices.ContainsFunc(guestIdentity(g), func(v string) bool { return slices.Contains(s.Identity, v) })
}

type syncPlan struct {
	save, retire []model.System
	revive       []string
	changes      []string
}

func label(typ, name string, id int) string {
	return fmt.Sprintf("%s (%s %d)", name, map[string]string{"qemu": "VM", "lxc": "CT"}[typ], id)
}

func planSync(in model.Integration, systems, retired []model.System, inv *proxmox.Inventory) (syncPlan, error) {
	var p syncPlan
	nodes := managedNodes(in.ID, systems)
	managed := map[string]bool{}
	for _, n := range nodes {
		managed[n.ID] = true
	}
	known := map[int]model.System{}
	for _, s := range systems {
		if guestOf(s, in.ID) {
			if _, twice := known[s.VMID]; twice {
				return p, fmt.Errorf("RackPilot has two entries for guest ID %d; delete one under Systems", s.VMID)
			}
			known[s.VMID] = s
		}
	}
	live := 0
	for _, g := range inv.Guests {
		if !g.Template {
			live++
		}
	}
	if live == 0 && len(known) > 0 {
		return p, errors.New("Proxmox reported no guests at all; nothing was changed")
	}
	gone := map[string]bool{}
	retire := func(s model.System, why string) {
		gone[s.ID] = true
		p.retire = append(p.retire, s)
		p.changes = append(p.changes, "removed "+label(s.GuestType, s.Name, s.VMID)+": "+why)
	}
	for _, g := range inv.Guests {
		node, ok := nodes[g.Node]
		s, have := known[g.VMID]
		if g.Template || !ok && !have {
			continue
		}
		delete(known, g.VMID)
		if have && sameGuest(s, g) {
			next := s
			if ok {
				next.ParentID = node.ID
			}
			// Follow a rename unless the owner gave the entry its own name.
			if slices.Contains(s.Identity, "name="+s.Name) && g.Name != "" {
				next.Name = guestName(g)
			}
			if g.ConfigError == "" {
				next.Identity = guestIdentity(g)
			}
			if next.Name != s.Name {
				p.changes = append(p.changes, "renamed "+label(s.GuestType, s.Name, s.VMID)+" to "+next.Name)
			}
			if next.ParentID != s.ParentID {
				p.changes = append(p.changes, "moved "+label(s.GuestType, s.Name, s.VMID)+" to "+node.Name)
			}
			if next.Name != s.Name || next.ParentID != s.ParentID || !slices.Equal(next.Identity, s.Identity) {
				p.save = append(p.save, next)
			}
			continue
		}
		if have {
			retire(s, "its ID now belongs to another guest")
		}
		if !ok {
			continue
		}
		s = model.System{}
		for _, old := range retired {
			// Only a lifelong mark brings old settings back, not a name.
			if guestOf(old, in.ID) && old.VMID == g.VMID && old.GuestType == g.Type && slices.ContainsFunc(g.Identity, func(v string) bool { return slices.Contains(old.Identity, v) }) {
				s = old
			}
		}
		verb := "added "
		if s.ID != "" {
			verb = "restored "
			p.revive = append(p.revive, s.ID)
			s.DependsOn = slices.DeleteFunc(s.DependsOn, func(id string) bool {
				return !slices.ContainsFunc(systems, func(o model.System) bool { return o.ID == id })
			})
		} else {
			s = model.System{ID: store.NewID("system"), Name: guestName(g), Kind: model.KindGuest, VMID: g.VMID, GuestType: g.Type, OS: g.OSType,
				Notes: "Added automatically from Proxmox.", SiteID: node.SiteID, DomainID: node.DomainID, MaxAttempts: 2, DependsOn: []string{}, Readiness: []model.Probe{},
				Methods: []model.Method{{Type: model.MProxmoxGuest, IntegrationID: in.ID, Roles: []string{model.RoleObserve, model.RoleShutdown, model.RoleStart}}}}
			for _, t := range strings.FieldsFunc(g.Tags, func(r rune) bool { return r == ';' || r == ',' || r == ' ' }) {
				s.Tags = append(s.Tags, t)
			}
		}
		s.ParentID = node.ID
		if g.ConfigError == "" {
			s.Identity = guestIdentity(g)
		}
		s.Defaults()
		if err := s.Validate(); err != nil {
			return p, fmt.Errorf("guest ID %d cannot be added: %w", g.VMID, err)
		}
		p.save = append(p.save, s)
		note := ""
		if !g.OnBoot && g.Status == "running" {
			note = " (start at boot is off in Proxmox, so it stays off after the nightly restart)"
		}
		p.changes = append(p.changes, verb+label(g.Type, s.Name, g.VMID)+note)
	}
	for _, s := range systems {
		// Entries on hosts RackPilot does not manage are left alone.
		if k, ok := known[s.VMID]; ok && k.ID == s.ID && managed[s.ParentID] {
			retire(s, "it no longer exists in Proxmox")
		}
	}
	// Nothing may keep waiting for a guest that is gone.
	for _, s := range systems {
		if gone[s.ID] || !slices.ContainsFunc(s.DependsOn, func(id string) bool { return gone[id] }) {
			continue
		}
		i := slices.IndexFunc(p.save, func(o model.System) bool { return o.ID == s.ID })
		if i < 0 {
			p.save = append(p.save, s)
			i = len(p.save) - 1
		}
		p.save[i].DependsOn = slices.DeleteFunc(slices.Clone(s.DependsOn), func(id string) bool { return gone[id] })
	}
	return p, nil
}

func guestName(g proxmox.GuestInfo) string {
	name := strings.TrimSpace(g.Name)
	if name == "" {
		name = fmt.Sprintf("%s %d", g.Type, g.VMID)
	}
	if r := []rune(name); len(name) > 80 {
		name = string(r[:min(len(r), 20)])
	}
	return name
}

// guestBlockers reports guests that Proxmox would not shut down, or that would
// hold their host up, with what to do about each.
func guestBlockers(integration string, systems []model.System, inv *proxmox.Inventory) []engine.Blocker {
	var out []engine.Blocker
	byID := map[int]model.System{}
	for _, s := range systems {
		if guestOf(s, integration) {
			byID[s.VMID] = s
		}
	}
	ha := map[string]string{}
	for _, r := range inv.HA {
		ha[r.SID] = r.State
	}
	nodes := managedNodes(integration, systems)
	for _, g := range inv.Guests {
		s, ok := byID[g.VMID]
		if _, managed := nodes[g.Node]; !ok || !managed || g.Template {
			continue
		}
		add := func(transient bool, reason, action string) {
			out = append(out, engine.Blocker{SystemID: s.ID, Name: s.Name, VMID: s.VMID, Reason: reason, Action: action, Transient: transient})
		}
		state := g.HAState
		for _, kind := range []string{"vm", "ct"} {
			if v := ha[fmt.Sprintf("%s:%d", kind, g.VMID)]; v != "" {
				state = v
			}
		}
		running := g.Status != "stopped"
		switch {
		case g.Lock != "":
			add(true, "is locked by Proxmox ("+g.Lock+")", "let the "+g.Lock+" finish. If nothing is running, unlock the guest in Proxmox")
		case state != "" && state != "ignored":
			add(false, "is managed by Proxmox HA, which would start it again", "set its HA state to ignored, or leave its host out of the schedule")
		case running && len(g.ActiveTasks) > 0:
			add(true, "is busy with a Proxmox task ("+strings.Join(g.ActiveTasks, ", ")+")", "let the task finish")
		case running && g.Status != "running":
			add(false, "is "+g.Status+" and cannot shut down", "resume it or shut it down in Proxmox")
		case running && g.ACPI != nil && !*g.ACPI && !g.AgentEnabled:
			add(false, "cannot hear a shutdown request because ACPI is off and it has no guest agent", "turn on ACPI under Options in Proxmox, then shut the VM down and start it once")
		}
	}
	return out
}
