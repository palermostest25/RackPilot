// SPDX-License-Identifier: Apache-2.0
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/backup"
	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/settings"
	"github.com/palermostest25/RackPilot/internal/store"
	"github.com/palermostest25/RackPilot/web"
)

var assets, _ = fs.Sub(web.Assets, "dist")
var static = http.FileServerFS(assets)

func decode(r *http.Request, dest any) error {
	d := json.NewDecoder(r.Body)
	if d.Decode(dest) != nil || d.Decode(new(any)) != io.EOF {
		return errors.New("invalid JSON request or body too large")
	}
	return nil
}
func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, msg string) { respond(w, status, object{"error": msg}) }
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; style-src 'self' 'unsafe-inline'; img-src 'self' data:")
	p := r.URL.Path
	if p == "/readyz" {
		if a.st.DB.PingContext(r.Context()) != nil {
			fail(w, 503, "storage unavailable")
			return
		}
		respond(w, 200, object{"ready": true})
		return
	}
	if !strings.HasPrefix(p, "/api/v1/") {
		if p != "/" && !strings.HasPrefix(p, "/assets/") && p != "/favicon.svg" {
			http.NotFound(w, r)
			return
		}
		static.ServeHTTP(w, r)
		return
	}
	if path.Clean(p) != p || r.URL.RawPath != "" {
		fail(w, 400, "invalid path")
		return
	}
	p = strings.TrimPrefix(p, "/api/v1/")
	limit := int64(2 << 20)
	if p == "restore" {
		limit = 256 << 20
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if strings.HasPrefix(p, "enroll/") || strings.HasPrefix(p, "mobile/") {
		if a.demo {
			fail(w, 403, "demo isolation")
			return
		}
		a.mux.ServeHTTP(w, r)
		return
	}
	if (p == "climate" || strings.HasPrefix(p, "climate/")) && a.serveClimateBearer(w, r, p) {
		return
	}
	if p == "status" && a.serveStatusBearer(w, r) {
		return
	}
	_, isClimateRule := climateRuleID(p)
	write := r.Method == "POST" || (r.Method == "PUT" && isClimateRule)
	if !write && r.Method != "GET" {
		fail(w, 405, "GET or POST required")
		return
	}
	if write && !a.originOK(r) {
		fail(w, 403, "origin rejected, check the configured controller origin")
		return
	}
	u := a.session(r)
	if p == "session" && !write {
		respond(w, 200, a.sessionInfo(u))
		return
	}
	login := write && (p == "login" || p == "setup")
	if !login {
		if u.Role == "" {
			fail(w, 401, "sign in required")
			return
		}
		if write && !equal(u.csrf, r.Header.Get("X-CSRF-Token")) {
			fail(w, 403, "invalid CSRF token")
			return
		}
		_, isClimateCmd := climateCommandID(p)
		operator := (slices.Contains([]string{"job", "plan", "execute", "test", "emergency"}, p) || isClimateCmd) && u.Role == "operator"
		if (write && !operator && p != "logout" && p != "reauth" || strings.HasPrefix(p, "fleet/") || strings.HasPrefix(p, "power/") || p == "export" || p == "diagnostics") && !u.admin() || slices.Contains([]string{"user", "backup", "restore", "import"}, p) && u.Role != "owner" {
			fail(w, 403, "insufficient permissions")
			return
		}
		if write && !a.demo && time.Now().Unix()-u.reauth > int64(a.cfg.Int("auth.reauth_min"))*60 && (slices.Contains([]string{"user", "backup", "restore", "import", "settings", "save", "delete", "routine", "test-run", "phones", "tokens"}, p) || strings.HasPrefix(p, "power/") || strings.HasPrefix(p, "fleet/") || strings.HasPrefix(p, "thermal/") || (strings.HasPrefix(p, "climate/") && !isClimateCmd && !isClimateRule)) {
			fail(w, 428, "confirm your password")
			return
		}
	}
	if p == "climate" && !write {
		a.handleClimateList(w, r)
		return
	}
	if cmdID, ok := climateCommandID(p); ok && r.Method == http.MethodPost {
		a.handleClimateCommand(w, r, cmdID, u.Username)
		return
	}
	if ruleID, ok := climateRuleID(p); ok && r.Method == http.MethodPut {
		a.handleClimateRule(w, r, ruleID, u.Username)
		return
	}
	if strings.HasPrefix(p, "climate/") && write {
		a.handleClimateAdmin(w, r, p, u)
		return
	}
	if strings.HasPrefix(p, "fleet/") || strings.HasPrefix(p, "power/") || strings.HasPrefix(p, "insights/") || strings.HasPrefix(p, "thermal/") {
		a.mux.ServeHTTP(w, r)
		return
	}
	if p == "stream" && !write {
		a.stream(w, r, u)
		return
	}
	var result any
	var err error
	switch {
	case login || write && p == "reauth":
		result, err = a.auth(w, r, p, u)
	case write && p == "logout":
		_, err = a.st.DB.ExecContext(r.Context(), "DELETE FROM sessions WHERE id_hash=?", u.hash)
		http.SetCookie(w, &http.Cookie{Name: "rackpilot", Path: "/", MaxAge: -1, HttpOnly: true})
	case write:
		result, err = a.mutate(r, p, u)
		if err == nil {
			a.audit("api."+p, u.Username, "Completed "+p)
		}
	case p == "state":
		result, err = a.state(r.Context(), u)
	case p == "export":
		result, err = a.export(r.Context())
	case p == "diagnostics":
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		result = object{"version": a.version, "latest": a.latest.Load(), "architecture": runtime.GOARCH, "go": runtime.Version(), "heap_bytes": m.HeapAlloc, "goroutines": runtime.NumGoroutine(), "schema": store.SchemaVersion(), "demo": a.demo, "armed": a.ex.Armed(), "origin": a.origin}
	default:
		fail(w, 404, "unknown endpoint")
		return
	}
	if err != nil {
		fail(w, 400, secrets.RedactString(err.Error()))
		return
	}
	if result == nil {
		result = object{"ok": true}
	}
	respond(w, 200, result)
}
func (a *App) stream(w http.ResponseWriter, r *http.Request, u user) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	rc.SetWriteDeadline(time.Time{})
	ch, done := a.bus.Subscribe(8)
	defer done()
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		if _, e := fmt.Fprint(w, ": connected\n\n"); e != nil || rc.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
			if a.session(r).Role != u.Role {
				return
			}
		case _, ok := <-ch:
			if !ok {
				return
			}
			fmt.Fprint(w, "data: refresh\n\n")
		}
	}
}
func (a *App) state(ctx context.Context, u user) (object, error) {
	o := a.sessionInfo(u)
	delete(o, "csrf")
	inv, e := engine.LoadInventory(ctx, a.st)
	if e != nil {
		return nil, e
	}
	o["schema"] = settings.Defs
	o["enrollment_url"] = a.enrollmentURL()
	o["settings"] = a.cfg.All()
	o["latest"] = a.latest.Load()
	o["update"] = a.updateInfo()
	for _, k := range []string{"site", "system", "integration", "domain", "outlet", "group"} {
		rows, e := store.List[json.RawMessage](ctx, a.st, k)
		if e != nil {
			return nil, e
		}
		o[k+"s"] = rows
	}
	sc, e := store.List[model.Schedule](ctx, a.st, "schedule")
	if e != nil {
		return nil, e
	}
	o["schedules"] = sc
	now := time.Now().In(a.cfg.Location())
	up, e := a.upcoming(ctx, sc, now)
	if e != nil {
		return nil, e
	}
	o["upcoming"] = up
	checks := map[string]engine.Check{}
	for _, s := range sc {
		if c, ok := a.sc.LastCheck(s.ID); ok {
			checks[s.ID] = c
		}
	}
	o["checks"] = checks
	obs := object{}
	for id := range inv.Systems {
		if v, ok := a.ex.Obs.Cached(id); ok {
			obs[id] = v
		}
	}
	o["observations"] = obs
	o["warnings"] = append([]engine.Warning{}, engine.Validate(inv)...)
	jobs, e := engine.ListJobs(ctx, a.st, false, 40)
	if e != nil {
		return nil, e
	}
	for i, j := range jobs {
		if full, e := engine.LoadJob(ctx, a.st, j.ID); e == nil {
			jobs[i] = *full
		}
	}
	o["jobs"] = append([]engine.Job{}, jobs...)
	ev, e := events.List(ctx, a.st, events.Query{Limit: 200})
	if e != nil {
		return nil, e
	}
	o["events"] = append([]events.Event{}, ev...)
	o["power"] = a.power.Snapshot()
	o["insights"] = a.insights.Snapshot()
	o["climate"] = a.climate.Snapshots(ctx)
	users := []user{}
	if u.Role == "owner" {
		rows, e := a.st.DB.QueryContext(ctx, "SELECT username,role FROM users ORDER BY username")
		if e != nil {
			return nil, e
		}
		defer rows.Close()
		for rows.Next() {
			var x user
			if e = rows.Scan(&x.Username, &x.Role); e != nil {
				return nil, e
			}
			users = append(users, x)
		}
	}
	o["users"] = users
	if u.admin() {
		if o["phones"], e = listPhones(ctx, a.st); e != nil {
			return nil, e
		}
		if o["tokens"], e = listTokens(ctx, a.st); e != nil {
			return nil, e
		}
		o["climate_configs"] = a.climate.Configs(ctx)
	}
	return o, nil
}
func (a *App) mutate(r *http.Request, p string, u user) (any, error) {
	ctx := r.Context()
	if p == "backup" || p == "restore" {
		select {
		case a.backupSlot <- struct{}{}:
			defer func() { <-a.backupSlot }()
		default:
			return nil, errors.New("backup busy")
		}
		var req struct {
			Passphrase string
			File       []byte
		}
		if e := decode(r, &req); e != nil {
			return nil, e
		}
		if p == "restore" {
			return nil, backup.ValidateInDir(ctx, a.st.Dir, req.File, req.Passphrase)
		}
		b, e := backup.Create(ctx, a.st, req.Passphrase)
		return object{"file": b}, e
	}
	if p == "test" {
		return a.test(r)
	}
	a.changes.Lock()
	defer a.changes.Unlock()
	switch p {
	case "update":
		return a.update(r, u)
	case "user":
		return nil, a.account(r, u)
	case "test-run":
		var q struct{ Schedule, Mode, Confirm string }
		if err := decode(r, &q); err != nil {
			return nil, err
		}
		if q.Mode != "preview" && (q.Mode != "start" || q.Confirm != "TEST") {
			return nil, errors.New("type TEST to confirm the live shutdown")
		}
		return a.sc.TestRun(ctx, q.Schedule, u.Username, q.Mode == "start")
	case "check":
		var q struct{ Schedule string }
		if err := decode(r, &q); err != nil {
			return nil, err
		}
		return a.sc.CheckNow(ctx, q.Schedule)
	case "routine":
		return a.routine(r)
	case "phones":
		return a.phones(r, u)
	case "tokens":
		return a.tokens(r, u)
	case "import":
		return a.importConfig(r)
	case "save", "delete":
		return a.edit(r, p)
	case "emergency":
		a.stopped.Store(true)
		_, e := a.cfg.Update(ctx, object{"automation.armed": false})
		jobs, je := engine.ListJobs(ctx, a.st, true, 500)
		for _, j := range jobs {
			if !j.DryRun {
				je = errors.Join(je, a.ex.Abort(ctx, j.ID, u.Username))
			}
		}
		return nil, errors.Join(e, je)
	case "settings":
		var x struct {
			Values  object
			Confirm string
		}
		if e := decode(r, &x); e != nil {
			return nil, e
		}
		for k, v := range x.Values {
			if def, ok := settings.Lookup(k); ok && def.Dangerous && v == true && x.Confirm != "ARM" {
				return nil, errors.New("type ARM to confirm")
			}
		}
		_, e := a.cfg.Update(ctx, x.Values)
		if e == nil && x.Values["automation.armed"] == true {
			a.stopped.Store(false)
		}
		return nil, e
	case "plan", "execute", "job":
		return a.action(r, p, u)
	}
	return nil, errors.New("unknown operation")
}
