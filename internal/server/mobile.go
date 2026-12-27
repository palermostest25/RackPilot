// SPDX-License-Identifier: Apache-2.0
package server

// Phone app API. A phone pairs once with a short one-time code that an admin
// creates in the web UI (shown as a QR code). The phone then holds a random
// bearer token; only its SHA-256 is stored. Phones can read the routine and
// move tonight's shutdown (earlier, later, skip), nothing else.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/palermostest25/RackPilot/internal/climate"
	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/nut"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/store"
)

const (
	pairAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	pairTTL      = 10 * time.Minute
	phoneToken   = "rpm_"
)

type phone struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Platform  string `json:"platform"`
	CreatedBy string `json:"created_by"`
	CreatedAt int64  `json:"created_at"`
	LastSeen  int64  `json:"last_seen"`
}

// pairLimit throttles unauthenticated pairing attempts across all clients.
type pairLimit struct {
	mu    sync.Mutex
	reset time.Time
	n     int
}

func (l *pairLimit) allow() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now := time.Now(); now.After(l.reset) {
		l.reset, l.n = now.Add(time.Minute), 0
	}
	l.n++
	return l.n <= 20
}

func pairCode() string {
	b := make([]byte, 8)
	for i := range b {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(pairAlphabet))))
		b[i] = pairAlphabet[n.Int64()]
	}
	return string(b[:4]) + "-" + string(b[4:])
}

func normalizeCode(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		return r
	}, s)
}

// certPin is the SHA-256 of the controller's own TLS leaf certificate, so a
// phone can trust a self-signed controller without a CA.
func (a *App) certPin() string {
	if len(a.directCert) == 0 {
		return ""
	}
	h := sha256.Sum256(a.directCert)
	return hex.EncodeToString(h[:])
}

func (a *App) registerMobile() {
	a.mux.HandleFunc("POST /api/v1/mobile/pair", a.mobilePair)
	a.mux.HandleFunc("GET /api/v1/mobile/status", a.phoneAuth(func(w http.ResponseWriter, r *http.Request, p phone) {
		st, err := a.mobileStatus(r.Context())
		if err != nil {
			fail(w, 500, "status unavailable")
			return
		}
		respond(w, 200, st)
	}))
	a.mux.HandleFunc("POST /api/v1/mobile/routine", a.phoneAuth(a.mobileRoutine))
	a.mux.HandleFunc("POST /api/v1/mobile/schedule", a.phoneAuth(a.mobileSchedule))
	a.mux.HandleFunc("POST /api/v1/mobile/outage", a.phoneAuth(a.mobileOutage))
	a.mux.HandleFunc("POST /api/v1/mobile/climate", a.phoneAuth(a.mobileClimate))
	a.mux.HandleFunc("POST /api/v1/mobile/climate/rule", a.phoneAuth(a.mobileClimateRule))
	a.mux.HandleFunc("POST /api/v1/mobile/unpair", a.phoneAuth(func(w http.ResponseWriter, r *http.Request, p phone) {
		_, _ = a.st.DB.ExecContext(r.Context(), "DELETE FROM devices WHERE id=?", p.ID)
		a.bus.Emit(r.Context(), events.Event{Severity: model.SevNotice, Category: "mobile.unpaired", Actor: "phone:" + p.Name, Message: "Phone " + p.Name + " unpaired itself"})
		respond(w, 200, object{"ok": true})
	}))
}

// phones handles the admin side: create a pairing code, revoke a phone.
func (a *App) phones(r *http.Request, u user) (any, error) {
	var q struct{ Action, ID, Code string }
	if err := decode(r, &q); err != nil {
		return nil, err
	}
	ctx := r.Context()
	switch q.Action {
	case "pair":
		if a.demo {
			return nil, errors.New("phone pairing is unavailable in the demo")
		}
		base := strings.TrimRight(a.enrollmentURL(), "/")
		if v, err := url.Parse(base); err != nil || base == "" || (v.Scheme != "https" && v.Scheme != "http") || v.Host == "" {
			return nil, errors.New("set Controller URL in Settings first, so the phone knows where to connect")
		}
		code := pairCode()
		now := time.Now()
		if _, err := a.st.DB.ExecContext(ctx, "DELETE FROM pair_codes WHERE expires_at<? OR used_at>0", now.UnixMilli()); err != nil {
			return nil, err
		}
		if _, err := a.st.DB.ExecContext(ctx, "INSERT INTO pair_codes(hash,created_by,created_at,expires_at) VALUES(?,?,?,?)", hash(normalizeCode(code)), u.Username, now.UnixMilli(), now.Add(pairTTL).UnixMilli()); err != nil {
			return nil, err
		}
		pin := a.certPin()
		v := url.Values{"u": {base}, "c": {code}}
		if pin != "" {
			v.Set("p", pin)
		}
		link := "rackpilot://pair?" + v.Encode()
		png, err := qrcode.Encode(link, qrcode.Medium, 480)
		if err != nil {
			return nil, err
		}
		return object{"code": code, "link": link, "url": base, "pin": pin, "expires": now.Add(pairTTL), "qr": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)}, nil
	case "cancel":
		_, err := a.st.DB.ExecContext(ctx, "DELETE FROM pair_codes WHERE hash=? AND created_by=? AND used_at=0", hash(normalizeCode(q.Code)), u.Username)
		return nil, err
	case "revoke":
		res, err := a.st.DB.ExecContext(ctx, "DELETE FROM devices WHERE id=?", q.ID)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, errors.New("unknown phone")
		}
		return nil, nil
	}
	return nil, errors.New("choose pair or revoke")
}

func listPhones(ctx context.Context, st *store.Store) ([]phone, error) {
	rows, err := st.DB.QueryContext(ctx, "SELECT id,name,platform,created_by,created_at,last_seen FROM devices ORDER BY created_at")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []phone{}
	for rows.Next() {
		var p phone
		if err := rows.Scan(&p.ID, &p.Name, &p.Platform, &p.CreatedBy, &p.CreatedAt, &p.LastSeen); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (a *App) mobilePair(w http.ResponseWriter, r *http.Request) {
	if !a.pairs.allow() {
		fail(w, 429, "Too many attempts. Wait a minute and try again")
		return
	}
	// Phones never send cookies or an Origin; browsers always do.
	if r.Header.Get("Origin") != "" || r.Header.Get("Cookie") != "" {
		fail(w, 403, "pair from the RackPilot app")
		return
	}
	var q struct{ Code, Name, Platform string }
	if err := decode(r, &q); err != nil {
		fail(w, 400, err.Error())
		return
	}
	q.Name = strings.TrimSpace(q.Name)
	if q.Name == "" {
		q.Name = "Phone"
	}
	if len([]rune(q.Name)) > 60 || (q.Platform != "ios" && q.Platform != "android") {
		fail(w, 400, "invalid phone name or platform")
		return
	}
	ctx := r.Context()
	now := time.Now().UnixMilli()
	tok := phoneToken + token()
	id := store.NewID("phone")
	var by string
	err := a.st.Tx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "UPDATE pair_codes SET used_at=? WHERE hash=? AND used_at=0 AND expires_at>? RETURNING created_by", now, hash(normalizeCode(q.Code)), now).Scan(&by); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO devices(id,name,platform,token_hash,created_by,created_at,last_seen) VALUES(?,?,?,?,?,?,?)", id, q.Name, q.Platform, hash(tok), by, now, now)
		return err
	})
	if err != nil {
		a.bus.Emit(ctx, events.Event{Severity: model.SevWarning, Category: "mobile.denied", Actor: "phone", Message: "Phone pairing with an invalid or expired code rejected"})
		fail(w, 403, "That code is wrong or expired. Create a new one in RackPilot")
		return
	}
	a.bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "mobile.paired", Actor: by, Message: "Phone " + q.Name + " paired"})
	respond(w, 200, object{"token": tok, "id": id, "name": q.Name})
}

func (a *App) phoneAuth(next func(http.ResponseWriter, *http.Request, phone)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !strings.HasPrefix(tok, phoneToken) || len(tok) > 100 {
			fail(w, 401, "This phone is not paired")
			return
		}
		ctx := r.Context()
		var p phone
		err := a.st.DB.QueryRowContext(ctx, "SELECT id,name,platform,created_by,created_at,last_seen FROM devices WHERE token_hash=?", hash(tok)).
			Scan(&p.ID, &p.Name, &p.Platform, &p.CreatedBy, &p.CreatedAt, &p.LastSeen)
		if err != nil {
			fail(w, 401, "This phone is no longer paired. Pair it again from RackPilot")
			return
		}
		if now := time.Now().UnixMilli(); now-p.LastSeen > 60_000 {
			_, _ = a.st.DB.ExecContext(ctx, "UPDATE devices SET last_seen=? WHERE id=?", now, p.ID)
		}
		next(w, r, p)
	}
}

type mobileJob struct {
	ID        string    `json:"id"`
	Key       string    `json:"key"`
	Kind      string    `json:"kind"`
	State     string    `json:"state"`
	DryRun    bool      `json:"dry_run"`
	NotBefore time.Time `json:"not_before"`
	Finished  time.Time `json:"finished_at"`
	Total     int       `json:"total"`
	Done      int       `json:"done"`
	Failed    int       `json:"failed"`
	Summary   string    `json:"summary"`
	// Dismissible: nothing is left to run or restore, so the phone may close it.
	Dismissible bool `json:"dismissible"`
}

// jobSettled reports whether a blocked job can be closed without losing work:
// no step is still running and the paired morning start no longer needs it.
func (a *App) jobSettled(ctx context.Context, j *engine.Job) bool {
	if j.State != engine.JobBlocked || j.Priority >= engine.PrioOutage {
		return false
	}
	for _, s := range j.Steps {
		if !s.Terminal() {
			return false
		}
	}
	date, isDown := strings.CutSuffix(j.OccurrenceKey, ":shutdown")
	if !isDown {
		return true
	}
	wakeKey := date + ":startup"
	if up, err := engine.JobByOccurrence(ctx, a.st, wakeKey); err != nil {
		return false
	} else if up != nil {
		return up.State != engine.JobPending && up.State != engine.JobRunning && up.State != engine.JobBlocked
	}
	if _, skipped := engine.GetOverride(ctx, a.st, engine.OvSkip, wakeKey); skipped {
		return true
	}
	return time.Since(j.NotBefore) > 36*time.Hour // no start will come any more
}

// dismissJob closes a settled blocked job. It sends no power command.
func (a *App) dismissJob(ctx context.Context, key, actor string) error {
	j, err := engine.JobByOccurrence(ctx, a.st, key)
	if err != nil {
		return err
	}
	if j == nil {
		return errors.New("nothing to dismiss")
	}
	if j, err = engine.LoadJob(ctx, a.st, j.ID); err != nil {
		return err
	}
	if !a.jobSettled(ctx, j) {
		return errors.New("this can be dismissed after the next start has finished")
	}
	return a.ex.Abort(ctx, j.ID, actor)
}

func summarizeJob(j engine.Job) *mobileJob {
	m := &mobileJob{ID: j.ID, Key: j.OccurrenceKey, Kind: j.Kind, State: j.State, DryRun: j.DryRun, NotBefore: j.NotBefore, Finished: j.FinishedAt, Total: len(j.Steps), Summary: j.Summary}
	for _, s := range j.Steps {
		if s.Terminal() {
			m.Done++
			if !s.Succeeded() {
				m.Failed++
			}
		}
	}
	if j.State == engine.JobBlocked || j.State == engine.JobFailed {
		if headline, reasons := j.Problem(); headline != "" {
			m.Summary = secrets.RedactString(strings.Join(append([]string{headline}, reasons...), "\n\n"))
		}
	}
	return m
}

type mobileOcc struct {
	Key         string     `json:"key"`
	At          time.Time  `json:"at"`
	Planned     *time.Time `json:"planned,omitempty"`
	WakeKey     string     `json:"wake_key,omitempty"`
	WakeAt      *time.Time `json:"wake_at,omitempty"`
	WakePlanned *time.Time `json:"wake_planned,omitempty"`
}

func activeMobileSchedule(schedules []model.Schedule) *model.Schedule {
	var sc *model.Schedule
	for i := range schedules {
		s := &schedules[i]
		if s.Enabled && s.Validate() == nil && (sc == nil || s.Armed && !sc.Armed) {
			sc = s
		}
	}
	return sc
}

func activeMobileDomain(inv *engine.Inventory, hostIDs []string) *model.Domain {
	ids := make([]string, 0, len(inv.Domains))
	for id := range inv.Domains {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	want := map[string]bool{}
	for _, hid := range hostIDs {
		if s, ok := inv.Systems[hid]; ok && s.DomainID != "" {
			want[s.DomainID] = true
		}
	}
	var best *model.Domain
	pick := func(matchHost bool) {
		for _, id := range ids {
			d := inv.Domains[id]
			if d.AlwaysOn || (matchHost && !want[id]) {
				continue
			}
			if best == nil || d.OutageArmed && !best.OutageArmed {
				cp := d
				best = &cp
			}
		}
	}
	pick(true)
	if best == nil {
		pick(false)
	}
	return best
}

// mobileStatus is everything the phone shows on one screen.
func (a *App) mobileStatus(ctx context.Context) (object, error) {
	loc := a.cfg.Location()
	now := time.Now()
	inv, err := engine.LoadInventory(ctx, a.st)
	if err != nil {
		return nil, err
	}
	schedules, err := store.List[model.Schedule](ctx, a.st, store.KindSchedule)
	if err != nil {
		return nil, err
	}
	out := object{"server_time": now, "timezone": loc.String(), "version": a.version, "armed": a.ex.Armed(), "max_delay_min": int(a.cfg.Duration("scheduler.max_delay_min", time.Minute) / time.Minute)}

	// The routine: the armed schedule, else the first enabled one.
	sc := activeMobileSchedule(schedules)
	wakes := map[string]time.Time{}
	routine := object{}
	hostIDs := []string{}
	if sc != nil {
		routine = object{"id": sc.ID, "name": sc.Name, "armed": sc.Armed, "shutdown_at": sc.ShutdownAt, "start_at": sc.StartAt, "start_enabled": sc.StartEnabled, "warning_min": sc.WarningMin, "days": sc.Days}
		skipped := []mobileOcc{}
		for _, o := range engine.Occurrences(*sc, loc, now.Add(-36*time.Hour), now.Add(8*24*time.Hour)) {
			if o.Kind == "startup" {
				wakes[o.Date] = o.At
				continue
			}
			if o.At.After(now) && o.At.Before(now.Add(36*time.Hour)) && o.Skipped == "" {
				if v, ok := engine.GetOverride(ctx, a.st, engine.OvSkip, o.Key); ok && strings.HasPrefix(v, "skipped by ") {
					at := o.At
					skipped = append(skipped, mobileOcc{Key: o.Key, At: o.At, Planned: &at})
				}
			}
		}
		routine["skipped"] = skipped
		if o, s := engine.NextForSchedules(ctx, a.st, loc, now, []model.Schedule{*sc}); o != nil && s.ID == sc.ID {
			n := mobileOcc{Key: o.Key, At: o.At, Planned: o.Planned}
			if w, ok := wakes[o.Date]; ok && sc.StartEnabled {
				wakeKey := engine.OccKey(sc.ID, o.Date, "startup")
				planned := w
				eff := w
				if ov, ok := engine.WakeOverride(ctx, a.st, wakeKey); ok {
					eff = ov
				}
				n.WakeKey = wakeKey
				n.WakeAt = &eff
				n.WakePlanned = &planned
			}
			routine["next"] = n
		}
		hostIDs = inv.Expand(sc.Targets)
	}
	out["routine"] = routine
	// Keep full job information available even if its notification is muted.
	alerts := map[string]bool{}
	for _, kind := range []string{"warning", "shutdown", "startup", "failure"} {
		alerts[kind] = a.cfg.AlertDestination(kind, true, sc != nil && sc.BlockIfWarningUndelivered) == "app"
	}
	out["alerts"] = alerts

	// Active and last schedule jobs.
	jobs, err := engine.ListJobs(ctx, a.st, false, 30)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		if out["job"] != nil && out["last"] != nil {
			break
		}
		active := j.State == engine.JobPending || j.State == engine.JobRunning || j.State == engine.JobBlocked
		if sc == nil || j.DryRun || !strings.HasPrefix(j.OccurrenceKey, "sched:"+sc.ID+":") || (active && out["job"] != nil) || (!active && out["last"] != nil) {
			continue
		}
		full, err := engine.LoadJob(ctx, a.st, j.ID)
		if err != nil {
			continue
		}
		switch j.State {
		case engine.JobPending, engine.JobRunning, engine.JobBlocked:
			if out["job"] == nil {
				m := summarizeJob(*full)
				m.Dismissible = a.jobSettled(ctx, full)
				out["job"] = m
			}
			continue
		}
		if out["last"] == nil {
			out["last"] = summarizeJob(*full)
			// Asleep: tonight's shutdown finished and the morning start is still ahead.
			parts := strings.Split(j.OccurrenceKey, ":")
			if j.Kind == "shutdown" && j.State == engine.JobCompleted && !j.DryRun && len(parts) == 4 && now.Sub(j.FinishedAt) < 20*time.Hour {
				wakeKey := engine.OccKey(sc.ID, parts[2], "startup")
				sleep := object{"since": j.FinishedAt, "wake_key": wakeKey}
				var planned *time.Time
				if full.Meta.WakeAt != nil {
					t := *full.Meta.WakeAt
					planned = &t
				} else if w, ok := wakes[parts[2]]; ok && sc.StartEnabled {
					t := w
					planned = &t
				}
				if planned != nil {
					eff := *planned
					if ov, ok := engine.WakeOverride(ctx, a.st, wakeKey); ok {
						eff = ov
					}
					if eff.After(now.Add(-12 * time.Hour)) {
						sleep["wake_at"] = eff
						sleep["wake_planned"] = *planned
					}
				}
				out["asleep"] = sleep
			}
		}
	}

	// Hosts in the routine and guest totals.
	hosts := []object{}
	sort.Strings(hostIDs)
	fresh := max(time.Minute, 2*a.cfg.Duration("telemetry.inventory_poll_sec", time.Second))
	running, total := 0, 0
	for _, id := range inv.SortedIDs() {
		s := inv.Systems[id]
		state := model.StateUnknown
		if o, ok := a.ex.Obs.Cached(id); ok && !o.At.After(now.Add(5*time.Second)) && now.Sub(o.At) <= fresh {
			state = o.State
		}
		if (s.ParentID != "" || s.Kind == model.KindGuest) && (slices.Contains(hostIDs, s.ParentID) || slices.Contains(hostIDs, id)) {
			total++
			if state == model.StateOn || state == model.StateReady {
				running++
			}
		}
	}
	for _, id := range hostIDs {
		if s, ok := inv.Systems[id]; ok {
			state := model.StateUnknown
			if o, ok := a.ex.Obs.Cached(id); ok && !o.At.After(now.Add(5*time.Second)) && now.Sub(o.At) <= fresh {
				state = o.State
			}
			hosts = append(hosts, object{"id": id, "name": s.Name, "state": state})
		}
	}
	out["hosts"] = hosts
	out["guests"] = object{"running": running, "total": total}

	if snap, ok := a.power.Snapshot().(map[string]any); ok {
		if ups, ok := snap["ups"].([]nut.Snapshot); ok && len(ups) > 0 {
			u := ups[0]
			v := object{"name": u.UPS, "stale": u.Stale, "online": u.Status.Online, "on_battery": u.Status.OnBattery, "low_battery": u.Status.LowBattery}
			for k, n := range map[string]nut.Num{"charge": u.Charge, "runtime_s": u.Runtime, "load_pct": u.Load, "load_w": u.RealPower} {
				if n.Valid {
					v[k] = n.V
				}
			}
			out["ups"] = v
		}
	}
	if d := activeMobileDomain(inv, hostIDs); d != nil {
		out["outage"] = object{
			"id":                      d.ID,
			"name":                    d.Name,
			"armed":                   d.OutageArmed,
			"grace_min":               (d.Policy.GraceSec + 30) / 60,
			"min_charge_pct":          int(math.Round(d.Policy.MinChargePct)),
			"min_runtime_min":         (d.Policy.MinRuntimeSec + 30) / 60,
			"max_outage_min":          (d.Policy.MaxOutageSec + 30) / 60,
			"cancel_if_mains_returns": d.Policy.CancelIfMainsReturns,
			"recovery_mode":           d.Policy.RecoveryMode,
			"recovery_stable_min":     (d.Policy.RecoveryStableSec + 30) / 60,
			"min_recharge_pct":        int(math.Round(d.Policy.MinRechargePct)),
		}
	}
	out["climate"] = a.climate.Snapshots(ctx)
	return out, nil
}

// mobileRoutine applies one phone override and returns the new status.
func (a *App) mobileRoutine(w http.ResponseWriter, r *http.Request, p phone) {
	var q struct {
		Action, Key string
		At          time.Time
		Minutes     int
	}
	if err := decode(r, &q); err != nil {
		fail(w, 400, err.Error())
		return
	}
	ctx := r.Context()
	actor := "phone:" + p.Name
	if !strings.HasPrefix(q.Key, "sched:") {
		fail(w, 400, "unknown shutdown")
		return
	}
	limit := a.cfg.Duration("scheduler.max_delay_min", time.Minute)
	var err error
	switch q.Action {
	case "now":
		// One minute's notice: the selected channel can warn, and the
		// phone can still change its mind.
		_, err = a.sc.Early(ctx, q.Key, time.Now().Add(time.Minute), actor)
	case "set":
		err = a.setShutdown(ctx, q.Key, q.At, limit, actor)
	case "delay":
		if q.Minutes < 1 || q.Minutes > 1440 {
			err = errors.New("choose a delay between 1 minute and 24 hours")
		} else {
			_, err = a.sc.Delay(ctx, q.Key, time.Duration(q.Minutes)*time.Minute, limit, actor)
		}
	case "reset":
		err = a.sc.ResetEarly(ctx, q.Key, actor)
	case "skip":
		err = a.sc.Skip(ctx, q.Key, actor)
	case "unskip":
		err = a.sc.Unskip(ctx, q.Key, actor)
	case "dismiss":
		err = a.dismissJob(ctx, q.Key, actor)
	case "wake_now":
		_, err = a.sc.WakeNow(ctx, q.Key, actor)
	case "set_wake":
		_, err = a.sc.SetWake(ctx, q.Key, q.At, actor)
	case "reset_wake":
		err = a.sc.ResetWake(ctx, q.Key, actor)
	default:
		err = errors.New("unknown action")
	}
	if err != nil {
		a.bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "mobile.rejected", Actor: actor, Message: "Phone " + q.Action + " rejected: " + secrets.RedactString(err.Error())})
		fail(w, 409, phoneError(err))
		return
	}
	a.bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "mobile.applied", Actor: actor, Message: "Phone " + q.Action + " applied"})
	// Create tonight's job straight away if the new time is inside the warning.
	a.sc.Tick(ctx)
	st, err := a.mobileStatus(ctx)
	if err != nil {
		respond(w, 200, object{"ok": true})
		return
	}
	respond(w, 200, st)
}

// setShutdown moves an occurrence to any time: earlier or later.
func (a *App) setShutdown(ctx context.Context, key string, at time.Time, limit time.Duration, actor string) error {
	if !at.Truncate(time.Minute).After(time.Now()) {
		return errors.New("choose a future time")
	}
	cur := time.Time{}
	if j, err := engine.JobByOccurrence(ctx, a.st, key); err != nil {
		return err
	} else if j != nil {
		cur = j.NotBefore
	} else {
		parts := strings.Split(key, ":")
		if len(parts) != 4 {
			return errors.New("invalid shutdown")
		}
		sc, err := store.Get[model.Schedule](ctx, a.st, store.KindSchedule, parts[1])
		if err != nil {
			return err
		}
		o, _ := engine.NextForSchedules(ctx, a.st, a.cfg.Location(), time.Now(), []model.Schedule{sc})
		if o == nil || o.Key != key {
			return errors.New("that shutdown is no longer coming up")
		}
		cur = o.At
	}
	at = at.Truncate(time.Minute)
	if at.Before(cur) {
		_, err := a.sc.Early(ctx, key, at, actor)
		return err
	}
	d := at.Sub(cur.Truncate(time.Minute))
	if d < time.Minute {
		return nil
	}
	_, err := a.sc.Delay(ctx, key, d, limit, actor)
	return err
}

// mobileSchedule updates the permanent routine timing (times, wake toggle,
// weekdays and warning lead) without allowing arming or target changes.
func (a *App) mobileSchedule(w http.ResponseWriter, r *http.Request, p phone) {
	var q struct {
		ShutdownAt   string   `json:"shutdown_at"`
		StartAt      string   `json:"start_at"`
		StartEnabled *bool    `json:"start_enabled"`
		Days         *[7]bool `json:"days"`
		WarningMin   *int     `json:"warning_min"`
	}
	if err := decode(r, &q); err != nil {
		fail(w, 400, err.Error())
		return
	}
	ctx := r.Context()
	actor := "phone:" + p.Name
	schedules, err := store.List[model.Schedule](ctx, a.st, store.KindSchedule)
	if err != nil {
		fail(w, 500, "schedule unavailable")
		return
	}
	cur := activeMobileSchedule(schedules)
	if cur == nil {
		fail(w, 404, "no routine configured")
		return
	}
	jobs, err := engine.ListJobs(ctx, a.st, true, 10)
	if err != nil {
		fail(w, 500, "schedule unavailable")
		return
	}
	for _, j := range jobs {
		if j.Meta.ScheduleID == cur.ID || strings.HasPrefix(j.OccurrenceKey, "sched:"+cur.ID+":") {
			if j.State == engine.JobPending {
				fail(w, 409, "Tonight's shutdown is about to start. Skip or change tonight's time first.")
				return
			}
			fail(w, 409, "Wait until the active shutdown or startup finishes.")
			return
		}
	}
	next := *cur
	if q.ShutdownAt != "" {
		next.ShutdownAt = q.ShutdownAt
	}
	if q.StartAt != "" {
		next.StartAt = q.StartAt
	}
	if q.StartEnabled != nil {
		next.StartEnabled = *q.StartEnabled
	}
	if q.Days != nil {
		next.Days = *q.Days
	}
	if q.WarningMin != nil {
		next.WarningMin = *q.WarningMin
	}
	if err := next.Validate(); err != nil {
		a.bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "mobile.rejected", Actor: actor, Message: "Phone schedule update rejected: " + secrets.RedactString(err.Error())})
		fail(w, 400, phoneError(err))
		return
	}
	if next.ShutdownAt != cur.ShutdownAt || next.StartAt != cur.StartAt || next.Days != cur.Days || next.StartEnabled != cur.StartEnabled {
		now := time.Now().UTC()
		next.ActiveSince = &now
	}
	if err := a.st.Put(ctx, store.KindSchedule, next.ID, next); err != nil {
		fail(w, 500, "could not save schedule")
		return
	}
	a.bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "schedule.updated", Actor: actor, Target: next.ID,
		Message: "Schedule " + next.Name + " updated by " + actor + " (" + next.ShutdownAt + "–" + next.StartAt + ")"})
	a.sc.Tick(ctx)
	st, err := a.mobileStatus(ctx)
	if err != nil {
		respond(w, 200, object{"ok": true})
		return
	}
	respond(w, 200, st)
}

// mobileOutage updates the active power domain's outage shutdown and recovery
// timings without allowing arming, UPS rewiring, or outlet-cut changes.
func (a *App) mobileOutage(w http.ResponseWriter, r *http.Request, p phone) {
	var q struct {
		GraceMin             *int    `json:"grace_min"`
		MinChargePct         *int    `json:"min_charge_pct"`
		MinRuntimeMin        *int    `json:"min_runtime_min"`
		MaxOutageMin         *int    `json:"max_outage_min"`
		CancelIfMainsReturns *bool   `json:"cancel_if_mains_returns"`
		RecoveryMode         *string `json:"recovery_mode"`
		RecoveryStableMin    *int    `json:"recovery_stable_min"`
		MinRechargePct       *int    `json:"min_recharge_pct"`
	}
	if err := decode(r, &q); err != nil {
		fail(w, 400, err.Error())
		return
	}
	ctx := r.Context()
	actor := "phone:" + p.Name
	inv, err := engine.LoadInventory(ctx, a.st)
	if err != nil {
		fail(w, 500, "outage settings unavailable")
		return
	}
	schedules, err := store.List[model.Schedule](ctx, a.st, store.KindSchedule)
	if err != nil {
		fail(w, 500, "outage settings unavailable")
		return
	}
	var hostIDs []string
	if sc := activeMobileSchedule(schedules); sc != nil {
		hostIDs = inv.Expand(sc.Targets)
	}
	cur := activeMobileDomain(inv, hostIDs)
	if cur == nil {
		fail(w, 404, "no power domain configured")
		return
	}
	jobs, err := engine.ListJobs(ctx, a.st, true, 10)
	if err != nil {
		fail(w, 500, "outage settings unavailable")
		return
	}
	for _, j := range jobs {
		if j.Meta.DomainID == cur.ID && j.Priority >= engine.PrioOutage {
			fail(w, 409, "Wait until the active outage job finishes.")
			return
		}
	}
	next := *cur
	checkRange := func(name string, v, lo, hi int) error {
		if v < lo || v > hi {
			return fmt.Errorf("%s must be between %d and %d", name, lo, hi)
		}
		return nil
	}
	if q.GraceMin != nil {
		if err := checkRange("wait time", *q.GraceMin, 0, 120); err != nil {
			fail(w, 400, phoneError(err))
			return
		}
		next.Policy.GraceSec = *q.GraceMin * 60
		if q.MaxOutageMin == nil && next.Policy.MaxOutageSec > 0 && next.Policy.MaxOutageSec < next.Policy.GraceSec+next.Policy.DebounceSec {
			next.Policy.MaxOutageSec = 0
		}
	}
	if q.MinChargePct != nil {
		if err := checkRange("minimum battery", *q.MinChargePct, 0, 100); err != nil {
			fail(w, 400, phoneError(err))
			return
		}
		next.Policy.MinChargePct = float64(*q.MinChargePct)
		if next.Policy.CriticalChargePct > next.Policy.MinChargePct {
			next.Policy.CriticalChargePct = next.Policy.MinChargePct
		}
	}
	if q.MinRuntimeMin != nil {
		if err := checkRange("minimum runtime", *q.MinRuntimeMin, 0, 1440); err != nil {
			fail(w, 400, phoneError(err))
			return
		}
		next.Policy.MinRuntimeSec = *q.MinRuntimeMin * 60
	}
	if q.MaxOutageMin != nil {
		if err := checkRange("max time on battery", *q.MaxOutageMin, 0, 1440); err != nil {
			fail(w, 400, phoneError(err))
			return
		}
		next.Policy.MaxOutageSec = *q.MaxOutageMin * 60
	}
	if q.CancelIfMainsReturns != nil {
		next.Policy.CancelIfMainsReturns = *q.CancelIfMainsReturns
	}
	if q.RecoveryMode != nil {
		switch *q.RecoveryMode {
		case "previous", "remain_off":
			next.Policy.RecoveryMode = *q.RecoveryMode
		case "list":
			if len(cur.Policy.RecoveryList) == 0 {
				fail(w, 400, "Configure the recovery system list in RackPilot on the web first.")
				return
			}
			next.Policy.RecoveryMode = "list"
		default:
			fail(w, 400, "Unknown recovery mode")
			return
		}
	}
	if q.RecoveryStableMin != nil {
		if err := checkRange("steady mains wait", *q.RecoveryStableMin, 0, 120); err != nil {
			fail(w, 400, phoneError(err))
			return
		}
		next.Policy.RecoveryStableSec = *q.RecoveryStableMin * 60
	}
	if q.MinRechargePct != nil {
		if err := checkRange("recharge target", *q.MinRechargePct, 0, 100); err != nil {
			fail(w, 400, phoneError(err))
			return
		}
		next.Policy.MinRechargePct = float64(*q.MinRechargePct)
	}
	if err := next.Policy.Validate(); err != nil {
		a.bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "mobile.rejected", Actor: actor, Message: "Phone outage update rejected: " + secrets.RedactString(err.Error())})
		fail(w, 400, phoneError(err))
		return
	}
	if err := a.st.Put(ctx, store.KindDomain, next.ID, next); err != nil {
		fail(w, 500, "could not save outage settings")
		return
	}
	a.bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "domain.updated", Actor: actor, Target: next.ID,
		Message: "Power outage settings for " + next.Name + " updated by " + actor})
	st, err := a.mobileStatus(ctx)
	if err != nil {
		respond(w, 200, object{"ok": true})
		return
	}
	respond(w, 200, st)
}

// mobileClimate sends on/off/auto (with optional timed run_sec) to a cooler
// from a paired phone and returns the updated mobile status snapshot.
func (a *App) mobileClimate(w http.ResponseWriter, r *http.Request, p phone) {
	var q struct {
		ID      string `json:"id"`
		Command string `json:"command"`
		RunSec  int    `json:"run_sec"`
	}
	if err := decode(r, &q); err != nil {
		fail(w, 400, err.Error())
		return
	}
	ctx := r.Context()
	actor := "phone:" + p.Name
	cmd := strings.ToLower(strings.TrimSpace(q.Command))
	if cmd != "on" && cmd != "off" && cmd != "auto" {
		fail(w, 400, "Choose on, off, or auto.")
		return
	}
	if q.RunSec != 0 && (cmd != "on" || q.RunSec < climate.MinRunSec || q.RunSec > climate.MaxRunSec) {
		fail(w, 400, "Timed run must be between 30 minutes and 24 hours.")
		return
	}
	if _, err := a.climate.CommandWithDuration(ctx, q.ID, cmd, q.RunSec, actor); err != nil {
		a.bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "mobile.rejected", Actor: actor, Target: q.ID, Message: "Phone cooler command rejected: " + secrets.RedactString(err.Error())})
		fail(w, 409, phoneError(err))
		return
	}
	st, err := a.mobileStatus(ctx)
	if err != nil {
		respond(w, 200, object{"ok": true})
		return
	}
	respond(w, 200, st)
}

// mobileClimateRule updates the four cooling rule settings for a cooler from
// a paired phone and returns the updated mobile status snapshot.
func (a *App) mobileClimateRule(w http.ResponseWriter, r *http.Request, p phone) {
	var q struct {
		ID string `json:"id"`
		climate.RulePatch
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&q) != nil || d.Decode(new(any)) != io.EOF || strings.TrimSpace(q.ID) == "" {
		fail(w, 400, "Invalid cooler rule update.")
		return
	}
	ctx := r.Context()
	actor := "phone:" + p.Name
	if _, err := a.climate.UpdateRule(ctx, q.ID, q.RulePatch, actor); err != nil {
		a.bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "mobile.rejected", Actor: actor, Target: q.ID, Message: "Phone cooler rule rejected: " + secrets.RedactString(err.Error())})
		fail(w, 400, phoneError(err))
		return
	}
	st, err := a.mobileStatus(ctx)
	if err != nil {
		respond(w, 200, object{"ok": true})
		return
	}
	respond(w, 200, st)
}

func phoneError(err error) string {
	msg := secrets.RedactString(err.Error())
	msg = strings.TrimPrefix(msg, engine.ErrStepState.Error()+": ")
	if msg == engine.ErrStepState.Error() {
		return "That change is not possible right now"
	}
	if msg != "" {
		msg = strings.ToUpper(msg[:1]) + msg[1:]
	}
	return msg
}
