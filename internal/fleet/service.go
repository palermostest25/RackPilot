// SPDX-License-Identifier: Apache-2.0

package fleet

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/fleet/wire"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/settings"
	"github.com/palermostest25/RackPilot/internal/store"
)

type Service struct {
	directOrigin, directCert string
	st                       *store.Store
	v                        *secrets.Vault
	bus                      *events.Bus
	settings                 *settings.Service
	demo                     bool
	dir                      string

	mu       sync.Mutex
	sessions map[string]*session
	slots    chan struct{}
}
type session struct {
	nonce                    string
	expires, seen, persisted time.Time
	info                     wire.Info
	pending                  *command
	wake                     *wakeCommand
}
type wakeCommand struct {
	req       wire.Wake
	ctx       context.Context
	delivered chan struct{}
}
type command struct {
	id        string
	ctx       context.Context
	delivered chan struct{}
}

func New(st *store.Store, v *secrets.Vault, b *events.Bus, s *settings.Service, registry *adapters.Registry, demo bool, artifactDir string) *Service {
	f := &Service{st: st, v: v, bus: b, settings: s, demo: demo, dir: artifactDir, sessions: map[string]*session{}, slots: make(chan struct{}, 32)}
	if !demo {
		registry.Register(f)
	}
	return f
}

var denied = errors.New("invalid, expired or revoked enrollment")

func random() string         { return rand.Text() + rand.Text() }
func digest(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }
func (f *Service) audit(ctx context.Context, category, id, msg string) {
	f.bus.Emit(ctx, events.Event{Category: "fleet." + category, Target: id, Message: msg, Severity: model.SevInfo})
}
func endpoint[T any](fn func(context.Context, T) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		var q T
		if r.Method == "POST" {
			d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
			d.DisallowUnknownFields()
			if d.Decode(&q) != nil {
				w.WriteHeader(400)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid request"})
				return
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		result, err := fn(ctx, q)
		if err != nil {
			code := 400
			if errors.Is(err, denied) {
				code = 403
			}
			w.WriteHeader(code)
			result = map[string]string{"error": err.Error()}
		}
		json.NewEncoder(w).Encode(result)
	}
}
func (f *Service) Register(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/fleet/agents", endpoint(f.list))
	m.HandleFunc("POST /api/v1/fleet/token", endpoint(f.issue))
	m.HandleFunc("POST /api/v1/fleet/identity", endpoint(f.change))
	m.HandleFunc("POST /api/v1/fleet/proxmox", endpoint(f.pve))
	if f.demo {
		return
	}
	for path, h := range map[string]http.HandlerFunc{
		"POST /api/v1/enroll/claim":          endpoint(f.claim),
		"POST /api/v1/enroll/challenge":      endpoint(f.challenge),
		"POST /api/v1/enroll/report":         endpoint(f.report),
		"GET /api/v1/enroll/download/{name}": f.download,
	} {
		m.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			select {
			case f.slots <- struct{}{}:
				defer func() { <-f.slots }()
				h(w, r)
			default:
				http.Error(w, "busy", 429)
			}
		})
	}
}

func (f *Service) claim(ctx context.Context, q wire.Claim) (any, error) {
	i := q.Info
	if !f.settings.Bool("auth.enrollment_enabled") || len(q.Key) != ed25519.PublicKeySize || len(q.Token) != 52 || i.Hostname == "" || len(i.Hostname) > 255 {
		return nil, denied
	}
	id := store.NewID("agent")
	now := time.Now().Unix()
	b, _ := json.Marshal(i)
	err := f.st.Tx(ctx, func(tx *sql.Tx) error {
		var sys string
		if err := tx.QueryRowContext(ctx, "UPDATE enroll_tokens SET used_at=? WHERE hash=? AND os=? AND label=? AND expires_at>? AND used_at=0 RETURNING system_id", now, digest(q.Token), i.OS, i.Arch, now).Scan(&sys); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO agents(id,pubkey,fingerprint,hostname,os,arch,version,info,status,system_id,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)", id, base64.StdEncoding.EncodeToString(q.Key), wire.Fingerprint(q.Key), i.Hostname, i.OS, i.Arch, i.Version, string(b), "pending", sys, now)
		return err
	})
	if err != nil {
		return nil, denied
	}
	f.audit(ctx, "claim", id, "Agent awaiting fingerprint approval")
	return wire.Identity{ID: id}, nil
}
func (f *Service) challenge(ctx context.Context, q wire.Identity) (any, error) {
	var id string
	if f.st.DB.QueryRowContext(ctx, "SELECT id FROM agents WHERE id=? AND status!='revoked'", q.ID).Scan(&id) != nil {
		return nil, denied
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.sessions[id]
	if s == nil {
		s = &session{}
		f.sessions[id] = s
	}
	if time.Now().After(s.expires) || s.nonce == "" {
		s.nonce = random()
		s.expires = time.Now().Add(30 * time.Second)
	}
	return wire.Challenge{Nonce: s.nonce}, nil
}
func (f *Service) report(ctx context.Context, q wire.Heartbeat) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	s := f.sessions[q.ID]
	if s == nil || s.nonce == "" || s.nonce != q.Nonce || now.After(s.expires) {
		return nil, denied
	}
	var pub, status string
	if f.st.DB.QueryRowContext(ctx, "SELECT pubkey,status FROM agents WHERE id=? AND status!='revoked' AND os=? AND arch=?", q.ID, q.Info.OS, q.Info.Arch).Scan(&pub, &status) != nil {
		return nil, denied
	}
	key, err := base64.StdEncoding.DecodeString(pub)
	if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, q.Report.Bytes(), q.Signature) {
		return nil, denied
	}
	s.nonce = ""
	if now.Sub(s.persisted) > 5*time.Minute || s.info.LastOperation != q.Info.LastOperation {
		b, _ := json.Marshal(q.Info)
		if _, err = f.st.DB.ExecContext(ctx, "UPDATE agents SET last_seen=?,info=?,version=?,hostname=? WHERE id=?", now.Unix(), string(b), q.Info.Version, q.Info.Hostname, q.ID); err != nil {
			return nil, denied
		}
		s.persisted = now
	}
	s.seen, s.info = now, q.Info
	reply := wire.Reply{Nonce: q.Nonce, Status: status}
	if c := s.pending; c != nil && status == "approved" && c.ctx.Err() == nil {
		if q.Accept == "" {
			reply.Action, reply.Operation = "prepare", c.id
		} else {
			if q.Accept != c.id {
				return nil, denied
			}
			reply.Action, reply.Operation = "shutdown", c.id
			s.pending = nil
			close(c.delivered)
		}
	}
	// A rejected shutdown acceptance discards the entire reply. Only mark
	// the relay collected once we know this heartbeat will receive it.
	if w := s.wake; w != nil && status == "approved" && w.ctx.Err() == nil {
		req := w.req
		reply.Wake = &req
		s.wake = nil
		close(w.delivered)
	}
	return reply, nil
}

type agent struct {
	Logs, Uninstall                   string
	ID, Status, SystemID, Fingerprint string
	Info                              wire.Info
	Seen                              int64
	Online                            bool
}

func (f *Service) list(ctx context.Context, _ struct{}) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rows, err := f.st.DB.QueryContext(ctx, "SELECT id,status,system_id,fingerprint,info,last_seen FROM agents ORDER BY created_at DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []agent{}
	for rows.Next() {
		var a agent
		var raw string
		if err = rows.Scan(&a.ID, &a.Status, &a.SystemID, &a.Fingerprint, &raw, &a.Seen); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &a.Info); err != nil {
			return nil, err
		}
		if s := f.sessions[a.ID]; s != nil && !s.seen.IsZero() {
			a.Info = s.info
			a.Seen = s.seen.Unix()
			a.Online = fresh(s)
		}
		a.Logs, a.Uninstall = maintenance(a.Info.OS)
		out = append(out, a)
	}
	return out, rows.Err()
}

type decision struct{ ID, Fingerprint, Action string }

func (f *Service) change(ctx context.Context, q decision) (any, error) {
	if f.demo || q.Action != "approve" && q.Action != "revoke" {
		return nil, denied
	}
	f.mu.Lock()
	err := f.st.Tx(ctx, func(tx *sql.Tx) error {
		var id, status string
		if tx.QueryRowContext(ctx, "SELECT system_id,status FROM agents WHERE id=? AND fingerprint=?", q.ID, q.Fingerprint).Scan(&id, &status) != nil {
			return denied
		}
		if q.Action == "revoke" {
			_, err := tx.ExecContext(ctx, "UPDATE agents SET status='revoked' WHERE id=?", q.ID)
			return err
		}
		if status != "pending" || !fresh(f.sessions[q.ID]) {
			return errors.New("wait for a signed heartbeat from a pending agent")
		}
		var data string
		var sys model.System
		if tx.QueryRowContext(ctx, "SELECT data FROM docs WHERE kind=? AND id=?", store.KindSystem, id).Scan(&data) != nil || json.Unmarshal([]byte(data), &sys) != nil {
			return errors.New("system no longer available")
		}
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM agents WHERE status='approved' AND system_id=?", id).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return errors.New("revoke the previous agent first")
		}
		methods := []model.Method{}
		for _, m := range sys.Methods {
			if m.Type != model.MAgent {
				methods = append(methods, m)
			}
		}
		sys.Methods = append(methods, model.Method{Type: model.MAgent, Roles: []string{model.RoleObserve}, Params: map[string]string{"agent_id": q.ID}})
		sys.UpdatedAt = time.Now().UTC()
		if err := store.PutTx(ctx, tx, store.KindSystem, id, sys); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE agents SET status='approved',approved_at=? WHERE id=?", time.Now().Unix(), q.ID)
		return err
	})
	if err == nil && q.Action == "revoke" {
		delete(f.sessions, q.ID)
	}
	f.mu.Unlock()
	if err == nil {
		f.audit(ctx, q.Action, q.ID, "Agent identity decision: "+q.Action)
	}
	return map[string]bool{"ok": err == nil}, err
}
