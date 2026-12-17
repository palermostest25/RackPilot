// SPDX-License-Identifier: Apache-2.0

// Package insights handles energy reports and asynchronous notifications.
package insights

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/settings"
	"github.com/palermostest25/RackPilot/internal/store"
)

type Service struct {
	st       *store.Store
	vault    *secrets.Vault
	bus      *events.Bus
	cfg      *settings.Service
	sc       *engine.Scheduler
	demo     bool
	queue    chan events.Event
	reports  chan struct{}
	mu       sync.Mutex
	attempts int
	reset    time.Time
	edit     sync.Mutex
}

func New(st *store.Store, v *secrets.Vault, b *events.Bus, cfg *settings.Service, sc *engine.Scheduler, demo bool) *Service {
	s := &Service{st: st, vault: v, bus: b, cfg: cfg, sc: sc, demo: demo, queue: make(chan events.Event, 256), reports: make(chan struct{}, 2)}
	b.Hook(func(e events.Event) {
		if e.Category == "notification.sent" || e.Category == "notification.failed" || e.Category == "notification.test" {
			return
		}
		select {
		case s.queue <- e:
		default:
		}
	})
	return s
}

func (s *Service) Run(ctx context.Context) {
	deliveries := make(chan task, 128)
	for range 3 {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case t := <-deliveries:
					s.send(ctx, t)
				}
			}
		}()
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case e := <-s.queue:
				s.route(ctx, e, deliveries)
			}
		}
	}()
	last := time.Now()
	lastPrune := time.Time{}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if now.Sub(last) >= s.cfg.Duration("telemetry.flush_sec", time.Second) {
				if err := s.sample(ctx, last, now); err != nil {
					s.bus.Emit(ctx, events.Event{Category: "energy.error", Severity: model.SevWarning, Message: "Energy samples could not be saved"})
				}
				last = now
			}
			if now.Sub(lastPrune) >= 24*time.Hour {
				s.prune(ctx, now)
				lastPrune = now
			}
			local := now.In(s.cfg.Location())
			if local.Hour() == 8 && local.Minute() == 0 && s.cfg.Bool("notify.daily_summary") {
				var warnings int
				if s.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit WHERE ts>=? AND severity IN ('warning','critical')`, now.Add(-24*time.Hour).UnixMilli()).Scan(&warnings) == nil {
					s.bus.Emit(ctx, events.Event{Category: "summary.daily", Severity: model.SevNotice, Message: fmt.Sprintf("%d warnings or critical events in the last 24 hours", warnings)})
				}
			}
		}
	}
}
func (s *Service) prune(ctx context.Context, now time.Time) {
	_, _ = s.st.DB.ExecContext(ctx, "DELETE FROM energy_daily WHERE day<?", now.AddDate(0, 0, -s.cfg.Int("retention.hour_days")).Format(time.DateOnly))
	_, _ = s.st.DB.ExecContext(ctx, "DELETE FROM action_tokens WHERE expires_at<?", now.Add(-24*time.Hour).UnixMilli())
	_, _ = s.st.DB.ExecContext(ctx, "DELETE FROM deliveries WHERE ts<? OR id <= (SELECT max(id)-20000 FROM deliveries)", now.AddDate(0, 0, -s.cfg.Int("retention.audit_days")).UnixMilli())
}

func (s *Service) Snapshot() any {
	ctx := context.Background()
	tariffs, _ := store.List[model.Tariff](ctx, s.st, store.KindTariff)
	prof, _ := store.Get[profile](ctx, s.st, "energy", "profile")
	return map[string]any{"tariffs": tariffs, "profile": prof}
}

func respond(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, code int, message string) {
	respond(w, code, map[string]string{"error": message})
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		fail(w, 400, "Invalid request")
		return false
	}
	return true
}
func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/mobile/action", s.mobile)
	mux.HandleFunc("GET /api/v1/insights/report", func(w http.ResponseWriter, r *http.Request) {
		select {
		case s.reports <- struct{}{}:
			defer func() { <-s.reports }()
		default:
			fail(w, 429, "Report busy, retry shortly")
			return
		}
		q := r.URL.Query()
		out, err := s.forecast(r.Context(), q.Get("site"), q.Get("group"), q.Get("span"), q.Get("date"), q.Get("scenario"))
		if err != nil {
			fail(w, 400, "Check dates, site, tariff and reporting period")
			return
		}
		respond(w, 200, out)
	})
	mux.HandleFunc("POST /api/v1/insights/tariff", func(w http.ResponseWriter, r *http.Request) {
		var t model.Tariff
		if !decode(w, r, &t) {
			return
		}
		if _, err := prices(t); err != nil || t.Name == "" || len(t.Name) > 100 || !currency.MatchString(t.Currency) {
			fail(w, 400, "Check name, ISO currency, rates, days and times")
			return
		}
		if t.ID == "" {
			t.ID = store.NewID("tariff")
		} else if _, err := store.Get[model.Tariff](r.Context(), s.st, store.KindTariff, t.ID); err != nil {
			fail(w, 400, "Unknown tariff")
			return
		}
		s.saved(w, r, s.st.Put(r.Context(), store.KindTariff, t.ID, t), t.ID)
	})
	mux.HandleFunc("POST /api/v1/insights/profile", func(w http.ResponseWriter, r *http.Request) {
		var p profile
		if !decode(w, r, &p) {
			return
		}
		for _, n := range p.Overhead {
			if n < 0 || n > 20000 {
				fail(w, 400, "Overhead must be 0–20000 W")
				return
			}
		}
		s.saved(w, r, s.st.Put(r.Context(), "energy", "profile", p), "profile")
	})
	// Endpoint metadata and delivery history are restricted to administrators.
	mux.HandleFunc("POST /api/v1/insights/channels", s.channels)
	mux.HandleFunc("POST /api/v1/insights/channel", s.channel)
}

func (s *Service) saved(w http.ResponseWriter, r *http.Request, err error, id string) {
	if err != nil {
		fail(w, 500, "Could not save changes")
		return
	}
	s.bus.Emit(r.Context(), events.Event{Category: "config.insights", Target: id, Message: "Insights configuration changed", Severity: model.SevNotice})
	respond(w, 200, map[string]string{"id": id})
}

type delivery struct {
	TS       int64  `json:"ts"`
	ID       string `json:"id"`
	Event    string `json:"event"`
	State    string `json:"state"`
	Attempts int    `json:"attempts"`
	Error    string `json:"error"`
}

func (s *Service) channels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	channels, err := store.List[model.Notifier](ctx, s.st, store.KindNotifier)
	if err != nil {
		fail(w, 500, "Cannot read channels")
		return
	}
	rows, err := s.st.DB.QueryContext(ctx, "SELECT ts,notifier_id,event,state,attempts,error FROM deliveries ORDER BY id DESC LIMIT 75")
	if err != nil {
		fail(w, 500, "Cannot read deliveries")
		return
	}
	defer rows.Close()
	var history []delivery
	for rows.Next() {
		var d delivery
		if rows.Scan(&d.TS, &d.ID, &d.Event, &d.State, &d.Attempts, &d.Error) != nil {
			fail(w, 500, "Cannot read delivery")
			return
		}
		history = append(history, d)
	}
	respond(w, 200, map[string]any{"channels": channels, "history": history})
}
func (s *Service) channel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Channel model.Notifier `json:"channel"`
		Secret  string         `json:"secret"`
		Action  string         `json:"action"`
		Clear   bool           `json:"clear"`
	}
	if !decode(w, r, &req) {
		return
	}
	ctx := r.Context()
	n := req.Channel
	s.edit.Lock()
	var old model.Notifier
	var err error
	if n.ID != "" {
		old, err = store.Get[model.Notifier](ctx, s.st, store.KindNotifier, n.ID)
		if err != nil {
			s.edit.Unlock()
			fail(w, 400, "Unknown channel")
			return
		}
	} else {
		n.ID = store.NewID("notify")
	}
	if req.Action == "test" {
		s.edit.Unlock()
		if old.ID == "" {
			fail(w, 400, "Save the channel before testing")
			return
		}
		state := s.send(ctx, task{old, events.Event{Category: "notification.test", Severity: model.SevNotice, TS: time.Now()}, true})
		if state == "failed" {
			fail(w, 502, "Test failed. Check delivery history, TLS and credentials.")
			return
		}
		respond(w, 200, map[string]string{"state": state})
		return
	}
	defer s.edit.Unlock()
	if req.Action != "save" && req.Action != "delete" {
		fail(w, 400, "Unknown operation")
		return
	}
	n.HasSecret = req.Secret != "" || old.HasSecret && !req.Clear
	if req.Action == "save" {
		if err := validate(n); err != nil {
			fail(w, 400, err.Error())
			return
		}
		if old.HasSecret && req.Secret == "" && !req.Clear && (old.URL != n.URL || old.Username != n.Username || old.TLS != n.TLS || old.Type != n.Type) {
			fail(w, 400, "Replace or clear credentials when changing the destination, identity or TLS trust")
			return
		}
	}
	err = s.st.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM action_tokens WHERE recipient=?", n.ID); err != nil {
			return err
		}
		if !n.HasSecret || req.Action == "delete" {
			if _, err := tx.ExecContext(ctx, "DELETE FROM secrets WHERE id=?", n.SecretID()); err != nil {
				return err
			}
		} else if req.Secret != "" {
			nonce, ciphertext := s.vault.Seal([]byte(req.Secret), "secret:"+n.SecretID())
			now := time.Now().UnixMilli()
			if _, err := tx.ExecContext(ctx, `INSERT INTO secrets(id,nonce,ciphertext,label,created_at,rotated_at) VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET nonce=excluded.nonce,ciphertext=excluded.ciphertext,rotated_at=excluded.rotated_at`, n.SecretID(), nonce, ciphertext, "Notification credential", now, now); err != nil {
				return err
			}
		}
		if req.Action == "delete" {
			if old.ID == "" {
				return errors.New("unknown channel")
			}
			_, err := tx.ExecContext(ctx, "DELETE FROM docs WHERE kind=? AND id=?", store.KindNotifier, n.ID)
			return err
		}
		return store.PutTx(ctx, tx, store.KindNotifier, n.ID, n)
	})
	s.saved(w, r, err, n.ID)
}
