// SPDX-License-Identifier: Apache-2.0
package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/palermostest25/RackPilot/internal/climate"
	"github.com/palermostest25/RackPilot/internal/secrets"
)

// climateCommandID extracts {id} from "climate/{id}/command".
func climateCommandID(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, "climate/")
	if !ok {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, "/command")
	if !ok || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

// climateRuleID extracts {id} from "climate/{id}/rule".
func climateRuleID(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, "climate/")
	if !ok {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, "/rule")
	if !ok || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

// serveClimateBearer handles GET /api/v1/climate,
// POST /api/v1/climate/{id}/command, and PUT /api/v1/climate/{id}/rule
// authenticated by a scoped service token (scope="climate") or a paired phone
// token. Returns true if handled.
func (a *App) serveClimateBearer(w http.ResponseWriter, r *http.Request, p string) bool {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return false
	}
	isList := r.Method == http.MethodGet && p == "climate"
	cmdID, isCmd := climateCommandID(p)
	isCmd = isCmd && r.Method == http.MethodPost
	ruleID, isRule := climateRuleID(p)
	isRule = isRule && r.Method == http.MethodPut
	if !isList && !isCmd && !isRule {
		fail(w, 403, "this token only allows reading climate status, sending on/off/auto commands, and updating climate rule settings")
		return true
	}
	if a.demo {
		fail(w, 403, "demo isolation")
		return true
	}
	actor := ""
	if st, ok := a.lookupServiceToken(r, scopeClimate); ok {
		actor = "service:" + st.Name
	} else if ph, ok := a.lookupPhoneToken(r); ok {
		actor = "phone:" + ph.Name
	} else {
		fail(w, 401, "invalid or revoked token")
		return true
	}
	if isList {
		a.handleClimateList(w, r)
		return true
	}
	if isRule {
		a.handleClimateRule(w, r, ruleID, actor)
		return true
	}
	a.handleClimateCommand(w, r, cmdID, actor)
	return true
}

func (a *App) handleClimateList(w http.ResponseWriter, r *http.Request) {
	respond(w, 200, object{
		"schema":  climate.Schema,
		"devices": a.climate.Snapshots(r.Context()),
	})
}

func (a *App) handleClimateCommand(w http.ResponseWriter, r *http.Request, id, actor string) {
	var q struct {
		Command string `json:"command"`
		RunSec  int    `json:"run_sec"`
	}
	if err := decode(r, &q); err != nil {
		fail(w, 400, err.Error())
		return
	}
	cmd := strings.ToLower(strings.TrimSpace(q.Command))
	if cmd != "on" && cmd != "off" && cmd != "auto" {
		fail(w, 400, "command must be on, off, or auto")
		return
	}
	if q.RunSec != 0 {
		if cmd != "on" {
			fail(w, 400, "run_sec is only valid with command on")
			return
		}
		if q.RunSec < climate.MinRunSec || q.RunSec > climate.MaxRunSec {
			fail(w, 400, "run_sec must be between 1800 (30 min) and 86400 (24 hours)")
			return
		}
	}
	snap, err := a.climate.CommandWithDuration(r.Context(), id, cmd, q.RunSec, actor)
	if err != nil {
		msg := secrets.RedactString(err.Error())
		if msg == "unknown climate device" {
			fail(w, 404, msg)
			return
		}
		fail(w, 502, msg)
		return
	}
	respond(w, 200, snap)
}

func (a *App) handleClimateRule(w http.ResponseWriter, r *http.Request, id, actor string) {
	var patch climate.RulePatch
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&patch) != nil || d.Decode(new(any)) != io.EOF {
		fail(w, 400, "only on_above_c, off_at_or_below_c, min_on_sec and auto_armed may be set")
		return
	}
	snap, err := a.climate.UpdateRule(r.Context(), id, patch, actor)
	if err != nil {
		msg := secrets.RedactString(err.Error())
		if msg == "unknown climate device" {
			fail(w, 404, msg)
			return
		}
		fail(w, 400, msg)
		return
	}
	respond(w, 200, snap)
}

func (a *App) handleClimateAdmin(w http.ResponseWriter, r *http.Request, p string, u user) {
	ctx := r.Context()
	switch p {
	case "climate/connect":
		var q struct {
			ID       string `json:"id"`
			Host     string `json:"host"`
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := decode(r, &q); err != nil {
			fail(w, 400, err.Error())
			return
		}
		res, err := a.climate.Connect(ctx, q.ID, q.Host, q.Username, q.Password)
		if err != nil {
			fail(w, 400, secrets.RedactString(err.Error()))
			return
		}
		respond(w, 200, res)
	case "climate/test-temp":
		var q struct {
			TempURL string `json:"temp_url"`
		}
		if err := decode(r, &q); err != nil {
			fail(w, 400, err.Error())
			return
		}
		res, err := a.climate.TestTemp(ctx, q.TempURL)
		if err != nil {
			fail(w, 400, secrets.RedactString(err.Error()))
			return
		}
		respond(w, 200, res)
	case "climate/save":
		var q struct {
			Device   climate.Device `json:"device"`
			Username string         `json:"username"`
			Password string         `json:"password"`
			Confirm  string         `json:"confirm"`
		}
		if err := decode(r, &q); err != nil {
			fail(w, 400, err.Error())
			return
		}
		dev, err := a.climate.Save(ctx, q.Device, q.Username, q.Password, q.Confirm, u.Username)
		if err != nil {
			fail(w, 400, secrets.RedactString(err.Error()))
			return
		}
		respond(w, 200, object{"device": dev, "snapshots": a.climate.Snapshots(ctx)})
	case "climate/delete":
		var q struct {
			ID string `json:"id"`
		}
		if err := decode(r, &q); err != nil {
			fail(w, 400, err.Error())
			return
		}
		if err := a.climate.Delete(ctx, q.ID, u.Username); err != nil {
			fail(w, 400, secrets.RedactString(err.Error()))
			return
		}
		respond(w, 200, object{"ok": true})
	default:
		fail(w, 404, "unknown endpoint")
	}
}
