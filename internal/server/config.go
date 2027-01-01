// SPDX-License-Identifier: Apache-2.0
package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/store"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

var kinds = []string{"site", "group", "integration", "domain", "outlet", "system", "schedule"}
var validID = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)

type record struct {
	Kind  string          `json:"kind"`
	Value json.RawMessage `json:"value"`
}
type config struct {
	Schema  int      `json:"schema"`
	Records []record `json:"records"`
}

func safeParams(m map[string]string) error {
	for k, v := range m {
		if secrets.IsSecretKey(k) || len(v) > 2048 || strings.ContainsAny(v, "\r\n\x00") {
			return errors.New("invalid parameter, use the separate secret field for credentials")
		}
	}
	return nil
}
func (a *App) prepare(ctx context.Context, inv *engine.Inventory, x record, confirm string, importing bool) (string, any, error) {
	var header struct{ ID, Name string }
	if json.Unmarshal(x.Value, &header) != nil || strings.TrimSpace(header.Name) == "" || len(header.Name) > 128 {
		return "", nil, errors.New("name required, maximum 128 characters")
	}
	id := header.ID
	if id == "" && !importing {
		id = store.NewID(x.Kind)
	}
	if !validID.MatchString(id) {
		return "", nil, errors.New("invalid identifier")
	}
	var v any
	var err error
	var danger bool
	switch x.Kind {
	case "site":
		s := model.Site{}
		err = json.Unmarshal(x.Value, &s)
		s.ID = id
		if s.Timezone != "" && err == nil {
			_, err = time.LoadLocation(s.Timezone)
		}
		inv.Sites[id] = s
		v = s
	case "group":
		s := model.Group{}
		err = json.Unmarshal(x.Value, &s)
		s.ID = id
		inv.Groups[id] = s
		v = s
	case "integration":
		s := model.Integration{}
		if err = json.Unmarshal(x.Value, &s); err != nil {
			break
		}
		s.ID = id
		if strings.Contains(s.Endpoint, "://") {
			u, e := url.Parse(s.Endpoint)
			if e != nil || u.User != nil || u.Scheme != "https" || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
				return "", nil, errors.New("use HTTPS without credentials, query or fragment")
			}
		} else if !model.ValidHost(s.Endpoint) {
			return "", nil, errors.New("invalid endpoint")
		}
		err = safeParams(s.Params)
		s.HasSecret = a.vault.Has(ctx, s.SecretID())
		s.Status = "untested"
		s.LastChecked = time.Time{}
		s.Capabilities = nil
		s.LastError = ""
		s.Version = ""
		if old, ok := inv.Integrations[id]; ok && old.HasSecret && (s.Endpoint != old.Endpoint || s.Type != old.Type || s.TLS != old.TLS) {
			return "", nil, errors.New("create a separate integration for a different endpoint or trust policy")
		}
		inv.Integrations[id] = s
		v = s
	case "domain":
		s := model.Domain{Policy: model.DefaultOutagePolicy()}
		if err = json.Unmarshal(x.Value, &s); err != nil {
			break
		}
		s.ID = id
		if importing {
			s.OutageArmed = false
		}
		danger = s.OutageArmed
		err = s.Policy.Validate()
		if danger && (len(s.UPS) == 0 || s.AlwaysOn || s.PolicyOwner == "native") {
			err = errors.New("select an orchestrated domain with a UPS first")
		}
		inv.Domains[id] = s
		v = s
	case "outlet":
		s := model.Outlet{}
		err = json.Unmarshal(x.Value, &s)
		s.ID = id
		if importing {
			s.CutEnabled = false
			s.Commissioned = false
			s.ReportedSwitchable = false
		}
		// Plug identity is bound by the server (power/plug), never by the client.
		old, hadOld := inv.Outlets[id]
		if importing || !hadOld {
			s.DeviceID, s.Model = "", ""
		} else {
			s.DeviceID, s.Model = old.DeviceID, old.Model
			if old.Source != s.Source || old.Host != s.Host || old.Index != s.Index {
				s.DeviceID, s.Model, s.Commissioned, s.CutEnabled = "", "", false, false
			}
		}
		switch s.Source {
		case "", "manual", "nut":
			s.Host = ""
		case "tapo", "shelly":
			s.NUTSourceID, s.UPS = "", ""
			if len(s.Host) > 253 || strings.ContainsAny(s.Host, " /@?#\\\r\n\x00") {
				err = errors.New("invalid plug address")
			}
		default:
			err = errors.New("unknown outlet type")
		}
		if s.UnverifiedGraceMin < 0 || s.UnverifiedGraceMin > 120 || s.StandbyMaxW < 0 || s.StandbyMaxW > 5000 {
			err = errors.New("grace 0–120 minutes, standby limit 0–5000 W")
		}
		danger = s.CutEnabled
		nutOK := s.Source == "nut" && s.UPS != "" && s.Index != ""
		plugOK := s.SmartPlug() && s.DeviceID != "" && s.Host != ""
		if danger && (!s.Commissioned || s.AlwaysOn || !nutOK && !plugOK) {
			err = errors.New("only commissioned NUT outlets or connected smart plugs can switch")
		}
		inv.Outlets[id] = s
		v = s
	case "system":
		s := model.System{}
		if err = json.Unmarshal(x.Value, &s); err != nil {
			break
		}
		s.ID = id
		s.Defaults()
		s.UpdatedAt = time.Now().UTC()
		s.CreatedAt = inv.Systems[id].CreatedAt
		s.Identity = nil
		if old := inv.Systems[id]; old.VMID == s.VMID && old.GuestType == s.GuestType {
			s.Identity = old.Identity
		}
		if s.CreatedAt.IsZero() {
			s.CreatedAt = s.UpdatedAt
		}
		if importing {
			s.Maintenance = true
		}
		for i, m := range s.Methods {
			if importing {
				s.Methods[i].Commissioned = false
			}
			if e := safeParams(m.Params); e != nil {
				return "", nil, e
			}
		}
		err = s.Validate()
		inv.Systems[id] = s
		v = s
	case "schedule":
		s := model.Schedule{}
		if err = json.Unmarshal(x.Value, &s); err != nil {
			break
		}
		s.ID = id
		if importing {
			s.Armed = false
			s.Enabled = false
		}
		danger = s.Armed
		err = s.Validate()
		old, oerr := store.Get[model.Schedule](ctx, a.st, "schedule", id)
		switch {
		case oerr != nil && !errors.Is(oerr, store.ErrNotFound):
			return "", nil, oerr
		// A newly armed rule or a changed set of loads must never catch up
		// a shutdown from before the operator approved those changes.
		case old.ActiveSince == nil || !old.Enabled || !old.Armed && s.Armed ||
			!slices.Equal(old.Targets.Systems, s.Targets.Systems) || !slices.Equal(old.Targets.Groups, s.Targets.Groups) ||
			!slices.Equal(old.Targets.Sites, s.Targets.Sites) || !slices.Equal(old.Targets.Domains, s.Targets.Domains) ||
			old.ShutdownAt != s.ShutdownAt || old.StartAt != s.StartAt || old.Days != s.Days || old.Timezone != s.Timezone:
			now := time.Now().UTC()
			s.ActiveSince = &now
		default:
			s.ActiveSince = old.ActiveSince
		}
		v = s
	default:
		return "", nil, errors.New("unsupported object")
	}
	if danger && confirm != "ARM" {
		return "", nil, errors.New("type ARM to enable automation")
	}
	if danger && err == nil {
		for _, w := range engine.Validate(inv) {
			if w.Severity == "error" {
				return "", nil, errors.New(w.Message)
			}
		}
	}
	return id, v, err
}
func (a *App) edit(r *http.Request, p string) (any, error) {
	var x struct {
		record
		ID, Secret, Confirm string
	}
	if e := decode(r, &x); e != nil {
		return nil, e
	}
	if !slices.Contains(kinds, x.Kind) {
		return nil, errors.New("invalid resource")
	}
	ctx := r.Context()
	inv, e := engine.LoadInventory(ctx, a.st)
	if e != nil {
		return nil, e
	}
	if p == "delete" {
		if !validID.MatchString(x.ID) {
			return nil, errors.New("missing ID")
		}
		for _, s := range inv.Systems {
			if s.ParentID == x.ID || s.SiteID == x.ID || s.DomainID == x.ID || slices.Contains(s.OutletIDs, x.ID) || slices.Contains(s.DependsOn, x.ID) || slices.Contains(s.GroupIDs, x.ID) {
				return nil, fmt.Errorf("in use by %s", s.Name)
			}
			for _, m := range s.Methods {
				if m.IntegrationID == x.ID {
					return nil, fmt.Errorf("in use by %s", s.Name)
				}
			}
		}
		for _, o := range inv.Outlets {
			if o.DomainID == x.ID {
				return nil, errors.New("domain still has outlets")
			}
		}
		schedules, e := store.List[model.Schedule](ctx, a.st, "schedule")
		if e != nil {
			return nil, e
		}
		for _, s := range schedules {
			for _, ids := range [][]string{s.Targets.Systems, s.Targets.Groups, s.Targets.Domains, s.Targets.Sites} {
				if slices.Contains(ids, x.ID) {
					return nil, fmt.Errorf("used by schedule %s", s.Name)
				}
			}
		}
		return nil, a.st.Tx(ctx, func(tx *sql.Tx) error {
			if x.Kind == "integration" || x.Kind == "outlet" {
				if _, err := tx.ExecContext(ctx, "DELETE FROM secrets WHERE id=?", x.Kind+":"+x.ID); err != nil {
					return err
				}
			}
			_, err := tx.ExecContext(ctx, "DELETE FROM docs WHERE kind=? AND id=?", x.Kind, x.ID)
			return err
		})
	}
	id, v, e := a.prepare(ctx, inv, x.record, x.Confirm, false)
	if e != nil {
		return nil, e
	}
	if x.Kind == "system" && len(engine.BuildGraph(inv).Cycles()) > 0 {
		return nil, errors.New("dependency cycle detected")
	}
	e = a.st.Tx(ctx, func(tx *sql.Tx) error {
		if x.Secret != "" && x.Kind == "integration" {
			i := v.(model.Integration)
			i.HasSecret = true
			v = i
			sid := i.SecretID()
			nonce, ct := a.vault.Seal([]byte(x.Secret), "secret:"+sid)
			if _, err := tx.ExecContext(ctx, `INSERT INTO secrets(id,nonce,ciphertext,label,created_at,rotated_at) VALUES(?,?,?,?,unixepoch()*1000,unixepoch()*1000) ON CONFLICT(id) DO UPDATE SET nonce=excluded.nonce,ciphertext=excluded.ciphertext,label=excluded.label,rotated_at=excluded.rotated_at`, sid, nonce, ct, i.Name); err != nil {
				return err
			}
		}
		return store.PutTx(ctx, tx, x.Kind, id, v)
	})
	if e == nil && x.Kind == "system" {
		a.ex.Obs.Forget(id)
		if a.demo {
			a.world.Add(id, &sim.Device{Parent: v.(model.System).ParentID})
		}
	}
	return v, e
}
func (a *App) export(ctx context.Context) (config, error) {
	out := config{Schema: 1, Records: []record{}}
	for _, k := range kinds {
		rows, e := store.List[json.RawMessage](ctx, a.st, k)
		if e != nil {
			return config{}, e
		}
		for _, b := range rows {
			var m object
			if e = json.Unmarshal(b, &m); e != nil {
				return config{}, e
			}
			for _, key := range []string{"username", "has_secret", "notes", "last_error", "capabilities", "status", "last_checked"} {
				delete(m, key)
			}
			b, _ = json.Marshal(m)
			out.Records = append(out.Records, record{k, b})
		}
	}
	return out, nil
}
func (a *App) importConfig(r *http.Request) (any, error) {
	var x struct {
		Config config
		Apply  bool
	}
	if e := decode(r, &x); e != nil {
		return nil, e
	}
	if x.Config.Schema != 1 || len(x.Config.Records) == 0 {
		return nil, errors.New("expected a version 1 inventory export")
	}
	ctx := r.Context()
	inv, e := engine.LoadInventory(ctx, a.st)
	if e != nil {
		return nil, e
	}
	type entry struct {
		k, id string
		value any
	}
	var entries []entry
	var changes []string
	for _, rec := range x.Config.Records {
		id, v, e := a.prepare(ctx, inv, rec, "", true)
		if e != nil {
			return nil, e
		}
		entries = append(entries, entry{rec.Kind, id, v})
		changes = append(changes, rec.Kind+" "+id+" (new, automation disabled)")
	}
	if len(engine.BuildGraph(inv).Cycles()) > 0 {
		return nil, errors.New("dependency cycle")
	}
	e = a.st.Tx(ctx, func(tx *sql.Tx) error {
		for _, v := range entries {
			var exists bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM docs WHERE kind=? AND id=?)", v.k, v.id).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return fmt.Errorf("%s already exists, import only adds new records", v.id)
			}
			if x.Apply {
				if err := store.PutTx(ctx, tx, v.k, v.id, v.value); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return object{"changes": changes}, e
}
