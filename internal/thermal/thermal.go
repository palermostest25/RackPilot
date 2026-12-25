// SPDX-License-Identifier: Apache-2.0

// Package thermal shows the temperatures and fans Rack Fan Control reports
// (https://github.com/palermostest25/rack-fan-control) next to the systems
// they belong to. It is display only: it sends one GET with a read-only token,
// holds the answer in memory, and nothing in the engine, scheduler, outage or
// notification code reads it. No heat or connectivity event can become a power
// command, and an absent Fan Control never delays one.
package thermal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/store"
)

const (
	schema   = "fan-control.thermal/v1"
	secretID = "thermal:token"
	every    = 20 * time.Second
	slowest  = 2 * time.Minute
	maxBody  = 1 << 20
)

// Config is what an administrator sets. The token lives in the vault.
type Config struct {
	URL   string            `json:"url"`
	TLS   model.TLSConfig   `json:"tls"`
	Hosts map[string]string `json:"hosts"` // system ID -> server ID in Fan Control
}

// Server is the part of one machine's snapshot that is shown.
type Server struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Model        string     `json:"model"`
	Control      string     `json:"control"`
	LastSample   *time.Time `json:"last_sample_at"`
	HottestCPU   *float64   `json:"hottest_cpu_celsius"`
	Inlet        *float64   `json:"inlet_celsius"`
	HottestDrive *float64   `json:"hottest_drive_celsius"`
	State        string     `json:"state"`
	StateDetail  string     `json:"state_detail"`
	Reason       string     `json:"reason"`
	Requested    *float64   `json:"requested_minimum_percent"`
	Confirmed    *float64   `json:"confirmed_minimum_percent"`
	Health       string     `json:"health"`
	HealthReason string     `json:"health_reason"`
	Faults       []string   `json:"faults"`
	Path         string     `json:"path"`
	Profile      *struct {
		Name string `json:"name"`
	} `json:"profile"`
	Fans []struct {
		Name    string   `json:"name"`
		Duty    *float64 `json:"duty_percent"`
		RPM     *float64 `json:"rpm"`
		Healthy bool     `json:"healthy"`
	} `json:"fans"`
	Events []struct {
		At      time.Time `json:"at"`
		Level   string    `json:"level"`
		Message string    `json:"message"`
	} `json:"events"`
}

// Service polls one Fan Control.
type Service struct {
	st    *store.Store
	vault *secrets.Vault
	demo  bool
	wake  chan struct{}

	mu      sync.Mutex
	cfg     Config
	servers []Server
	at      time.Time
	problem string
}

func New(ctx context.Context, st *store.Store, v *secrets.Vault, demo bool) *Service {
	s := &Service{st: st, vault: v, demo: demo, wake: make(chan struct{}, 1), servers: []Server{}}
	if c, err := store.Get[Config](ctx, st, "thermal", "config"); err == nil {
		s.cfg = c
	}
	return s
}

// Run polls until ctx ends, more slowly while nothing answers.
func (s *Service) Run(ctx context.Context) {
	wait := every
	for ctx.Err() == nil {
		s.mu.Lock()
		c := s.cfg
		s.mu.Unlock()
		if c.URL != "" && !s.demo {
			token, err := s.vault.Get(ctx, secretID)
			var got []Server
			if err == nil {
				got, err = fetch(ctx, c, token)
			}
			s.mu.Lock()
			if s.cfg.URL == c.URL { // not replaced meanwhile
				if err != nil {
					s.problem = secrets.RedactString(err.Error())
					wait = min(wait*2, slowest)
				} else {
					s.servers, s.at, s.problem = got, time.Now().UTC(), ""
					wait = every
				}
			}
			s.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
			wait = every
		case <-time.After(wait):
		}
	}
}

func fetch(ctx context.Context, c Config, token string) ([]Server, error) {
	u, err := netx.HTTPSOrigin(c.URL)
	if err != nil {
		return nil, err
	}
	hc, err := netx.DeviceClient(c.TLS, u.Hostname(), 6*time.Second)
	if err != nil {
		return nil, err
	}
	defer hc.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+u.Host+"/api/v1/thermal", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Fan Control does not answer: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errors.New("Fan Control does not accept the token: it was revoked, or is of another kind")
	default:
		return nil, fmt.Errorf("Fan Control answered HTTP %d", resp.StatusCode)
	}
	body, err := netx.ReadBody(resp.Body, maxBody)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Schema  string   `json:"schema"`
		Servers []Server `json:"servers"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.Schema != schema {
		return nil, errors.New("the answer is not a " + schema + " snapshot")
	}
	if doc.Servers == nil {
		doc.Servers = []Server{}
	}
	return doc.Servers, nil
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

// Register adds the routes. The caller has checked the session, and for the
// POST the administrator role and a recent password.
func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/thermal/state", func(w http.ResponseWriter, _ *http.Request) { respond(w, 200, s.State()) })
	mux.HandleFunc("POST /api/v1/thermal/config", s.save)
}

// State is what the pages show.
func (s *Service) State() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	hosts := map[string]string{}
	for k, v := range s.cfg.Hosts {
		hosts[k] = v
	}
	return map[string]any{"url": s.cfg.URL, "tls": s.cfg.TLS, "hosts": hosts, "servers": s.servers, "at": s.at, "error": s.problem,
		"stale": s.cfg.URL != "" && time.Since(s.at) > 90*time.Second, "now": time.Now().UTC()}
}

func (s *Service) save(w http.ResponseWriter, r *http.Request) {
	if s.demo {
		fail(w, 403, "demo isolation")
		return
	}
	var q struct {
		Config
		Token string `json:"token"`
	}
	d := json.NewDecoder(io.LimitReader(r.Body, 65536))
	d.DisallowUnknownFields()
	if d.Decode(&q) != nil || len(q.Hosts) > 500 {
		fail(w, 400, "Invalid request")
		return
	}
	ctx := r.Context()
	q.URL, q.Token = strings.TrimRight(strings.TrimSpace(q.URL), "/"), strings.TrimSpace(q.Token)
	s.mu.Lock()
	old := s.cfg
	s.mu.Unlock()
	if q.URL == "" {
		if old.URL == "" {
			respond(w, 200, map[string]bool{"ok": true})
			return
		}
		if err := errors.Join(s.st.Delete(ctx, "thermal", "config"), s.vault.Delete(ctx, secretID)); err != nil {
			fail(w, 400, "Could not remove the connection")
			return
		}
		s.set(Config{}, []Server{}, time.Time{})
		respond(w, 200, map[string]bool{"ok": true})
		return
	}
	token := q.Token
	if token == "" {
		// a kept token only ever goes back to where it was entered for
		if old.URL != q.URL {
			fail(w, 400, "Enter the token for this address")
			return
		}
		token, _ = s.vault.Get(ctx, secretID)
	}
	if token == "" || strings.ContainsAny(token, "\x00\r\n ") {
		fail(w, 400, "Enter the thermal token made in Fan Control")
		return
	}
	got, err := fetch(ctx, q.Config, token)
	if err != nil {
		fail(w, 400, secrets.RedactString(err.Error()))
		return
	}
	if q.Token != "" {
		if err := s.vault.Put(ctx, secretID, "Fan Control thermal token", token); err != nil {
			fail(w, 400, "Could not store the token")
			return
		}
	}
	if err := s.st.Put(ctx, "thermal", "config", q.Config); err != nil {
		fail(w, 400, "Could not save the connection")
		return
	}
	s.set(q.Config, got, time.Now().UTC())
	respond(w, 200, map[string]bool{"ok": true})
}

func (s *Service) set(c Config, servers []Server, at time.Time) {
	s.mu.Lock()
	s.cfg, s.servers, s.at, s.problem = c, servers, at, ""
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
