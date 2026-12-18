// SPDX-License-Identifier: Apache-2.0

package fleet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/proxmox"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/store"
)

type pveRequest struct {
	Action, ID, Revision, Appliance, DomainID string
	Major, VMID                               int
}

func (f *Service) pve(ctx context.Context, q pveRequest) (any, error) {
	if q.Action == "setup" {
		return proxmox.GenerateSetup(q.Major), nil
	}
	if f.demo {
		return nil, errors.New("external API access is disabled in demo mode")
	}
	in, err := store.Get[model.Integration](ctx, f.st, store.KindIntegration, q.ID)
	if err != nil || in.Type != model.MProxmoxNode && in.Type != model.MProxmoxGuest {
		return nil, errors.New("choose a Proxmox connection")
	}
	secret, err := f.v.Get(ctx, in.SecretID())
	if err != nil {
		return nil, errors.New("save the Proxmox API token secret first")
	}
	c, err := proxmox.NewClient(in.Endpoint, in.Username, secret, in.TLS, 12*time.Second)
	if err != nil {
		return nil, err
	}
	if q.Action == "diagnose" && q.VMID > 0 {
		return diagnose(ctx, c, q)
	}
	if q.Action != "preview" && q.Action != "import" {
		return nil, errors.New("invalid operation")
	}
	inv, err := proxmox.FetchInventory(ctx, c)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return f.importInventory(ctx, in, inv, q)
}

func diagnose(ctx context.Context, c *proxmox.Client, q pveRequest) (any, error) {
	d, err := proxmox.Diagnose(ctx, c, q.VMID, q.Appliance)
	if err != nil {
		return nil, err
	}
	for i, l := range d.LastShutdown {
		d.LastShutdown[i] = secrets.RedactString(l)
	}
	g := d.Guest
	host := map[string]any{}
	if st, err := c.NodeStatus(ctx, g.Node); err == nil {
		for _, k := range []string{"cpu", "loadavg", "memory", "uptime"} {
			host[k] = st[k]
		}
	} else {
		d.Findings = append(d.Findings, "Node resource status unavailable")
	}
	acpi := "unknown"
	if g.Type == "lxc" {
		acpi = "n/a"
	} else if g.ACPI != nil {
		acpi = strconv.FormatBool(*g.ACPI)
	}
	storage := g.Storage
	if storage == nil {
		storage = []string{}
	}
	for _, k := range g.Passthrough {
		d.Findings = append(d.Findings, "Review hardware or bind mapping "+k+" before moving or stopping this guest.")
	}
	return map[string]any{"diagnostics": d, "acpi": acpi, "storage": storage, "host": host}, nil
}

type preview struct {
	Inventory *proxmox.Inventory
	New       []model.System
	Existing  []string
	Revision  string
}

func (f *Service) importInventory(ctx context.Context, in model.Integration, inv *proxmox.Inventory, q pveRequest) (any, error) {
	if q.DomainID != "" {
		d, err := store.Get[model.Domain](ctx, f.st, store.KindDomain, q.DomainID)
		if err != nil || d.SiteID != in.SiteID {
			return nil, errors.New("choose a UPS group at the same site")
		}
	}
	p := preview{Inventory: inv, New: []model.System{}, Existing: []string{}}
	existing, err := store.List[model.System](ctx, f.st, store.KindSystem)
	if err != nil {
		return nil, err
	}
	nodes := map[string]string{}
	guests := map[int]string{}
	for _, s := range existing {
		for _, m := range s.Methods {
			if m.IntegrationID != in.ID {
				continue
			}
			if m.Type == model.MProxmoxNode {
				n := m.Params["node"]
				if n == "" {
					n = s.Host
				}
				nodes[n] = s.ID
			}
			if m.Type == model.MProxmoxGuest {
				guests[s.VMID] = s.ID
			}
		}
	}
	key := in.ID + "|" + inv.ClusterName + "|"
	add := func(s model.System, m model.Method) error {
		m.IntegrationID = in.ID
		m.Roles = []string{model.RoleObserve}
		s.Methods = []model.Method{m}
		s.SiteID = in.SiteID
		s.DomainID = q.DomainID
		s.ScheduleExcluded = true
		s.Defaults()
		if err := s.Validate(); err != nil {
			return err
		}
		p.New = append(p.New, s)
		return nil
	}
	sort.Slice(inv.Nodes, func(i, j int) bool { return inv.Nodes[i].Name < inv.Nodes[j].Name })
	for _, n := range inv.Nodes {
		if nodes[n.Name] != "" {
			p.Existing = append(p.Existing, n.Name)
			continue
		}
		id := "sys_" + digest(key + "node:" + n.Name)[:24]
		nodes[n.Name] = id
		if err := add(model.System{ID: id, Name: n.Name, Kind: model.KindProxmoxNode, Host: n.Name}, model.Method{Type: model.MProxmoxNode, Params: map[string]string{"node": n.Name}}); err != nil {
			return nil, err
		}
	}
	for _, g := range inv.Guests {
		if g.Template {
			continue
		}
		num := strconv.Itoa(g.VMID)
		if guests[g.VMID] != "" {
			p.Existing = append(p.Existing, num+" "+g.Name)
			continue
		}
		name := g.Name
		if name == "" {
			name = g.Type + " " + num
		}
		s := model.System{ID: "sys_" + digest(key + "guest:" + num)[:24], Name: name, Kind: model.KindGuest, VMID: g.VMID, GuestType: g.Type, ParentID: nodes[g.Node], OS: g.OSType, Notes: "Proxmox startup: " + g.Startup}
		if g.Tags != "" {
			s.Tags = strings.Split(g.Tags, ";")
		}
		if err := add(s, model.Method{Type: model.MProxmoxGuest}); err != nil {
			return nil, err
		}
	}
	b, _ := json.Marshal([]any{in.ID, in.Endpoint, inv.ClusterName, p.New, p.Existing})
	p.Revision = digest(string(b))
	if q.Action == "preview" {
		return p, nil
	}
	if q.Revision != p.Revision || len(p.New) == 0 {
		return nil, errors.New("inventory changed or nothing to add; refresh preview")
	}
	now := time.Now().UTC()
	err = f.st.Tx(ctx, func(tx *sql.Tx) error {
		for _, s := range p.New {
			s.CreatedAt, s.UpdatedAt = now, now
			raw, err := json.Marshal(s)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO docs(kind,id,data,updated_at) VALUES(?,?,?,?)", store.KindSystem, s.ID, string(raw), now.UnixMilli()); err != nil {
				return errors.New("inventory conflict; no systems imported")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	f.audit(ctx, "import", in.ID, fmt.Sprintf("Imported %d observe-only Proxmox systems", len(p.New)))
	return p, nil
}
