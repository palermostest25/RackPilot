// SPDX-License-Identifier: Apache-2.0
package server

// Scoped, revocable service tokens for peer integrations (such as RackLume and
// Home Assistant). Only the SHA-256 hash of each token is stored in SQLite.
//
//	climate         reads GET /api/v1/climate, sends cooler commands and rules
//	home-assistant  the same, and reads GET /api/v1/status
//
// No scope can shut down, start or schedule anything in the rack.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

const (
	serviceTokenPrefix = "rps_"
	scopeClimate       = "climate"
	scopeHome          = "home-assistant"
)

type serviceToken struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	CreatedBy string `json:"created_by"`
	CreatedAt int64  `json:"created_at"`
	LastSeen  int64  `json:"last_seen"`
}

func listTokens(ctx context.Context, st *store.Store) ([]serviceToken, error) {
	rows, err := st.DB.QueryContext(ctx, "SELECT id,name,scope,created_by,created_at,last_seen FROM service_tokens ORDER BY created_at")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []serviceToken{}
	for rows.Next() {
		var t serviceToken
		if err := rows.Scan(&t.ID, &t.Name, &t.Scope, &t.CreatedBy, &t.CreatedAt, &t.LastSeen); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// lookupServiceToken returns the token this request carries, if its scope is
// one of those given.
func (a *App) lookupServiceToken(r *http.Request, scopes ...string) (serviceToken, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(tok, serviceTokenPrefix) || len(tok) > 128 {
		return serviceToken{}, false
	}
	ctx := r.Context()
	var t serviceToken
	err := a.st.DB.QueryRowContext(ctx, "SELECT id,name,scope,created_by,created_at,last_seen FROM service_tokens WHERE token_hash=?", hash(tok)).
		Scan(&t.ID, &t.Name, &t.Scope, &t.CreatedBy, &t.CreatedAt, &t.LastSeen)
	if err != nil || !slices.Contains(scopes, t.Scope) {
		return serviceToken{}, false
	}
	if now := time.Now().UnixMilli(); now-t.LastSeen > 60_000 {
		_, _ = a.st.DB.ExecContext(ctx, "UPDATE service_tokens SET last_seen=? WHERE id=?", now, t.ID)
	}
	return t, true
}

func (a *App) lookupPhoneToken(r *http.Request) (phone, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(tok, phoneToken) || len(tok) > 100 {
		return phone{}, false
	}
	ctx := r.Context()
	var p phone
	err := a.st.DB.QueryRowContext(ctx, "SELECT id,name,platform,created_by,created_at,last_seen FROM devices WHERE token_hash=?", hash(tok)).
		Scan(&p.ID, &p.Name, &p.Platform, &p.CreatedBy, &p.CreatedAt, &p.LastSeen)
	if err != nil {
		return phone{}, false
	}
	if now := time.Now().UnixMilli(); now-p.LastSeen > 60_000 {
		_, _ = a.st.DB.ExecContext(ctx, "UPDATE devices SET last_seen=? WHERE id=?", now, p.ID)
	}
	return p, true
}

// tokens handles admin creation and revocation of scoped service tokens.
func (a *App) tokens(r *http.Request, u user) (any, error) {
	if a.demo {
		return nil, errors.New("service tokens are unavailable in the demo")
	}
	var q struct{ Action, ID, Name, Scope string }
	if err := decode(r, &q); err != nil {
		return nil, err
	}
	ctx := r.Context()
	switch q.Action {
	case "create":
		q.Name = strings.TrimSpace(q.Name)
		if q.Name == "" || len([]rune(q.Name)) > 60 {
			return nil, errors.New("enter a token name (1–60 characters)")
		}
		if q.Scope == "" {
			q.Scope = scopeClimate
		}
		if q.Scope != scopeClimate && q.Scope != scopeHome {
			return nil, errors.New("unsupported token scope")
		}
		raw := serviceTokenPrefix + token()
		id := store.NewID("tok")
		now := time.Now().UnixMilli()
		if _, err := a.st.DB.ExecContext(ctx,
			"INSERT INTO service_tokens(id,name,scope,token_hash,created_by,created_at,last_seen) VALUES(?,?,?,?,?,?,0)",
			id, q.Name, q.Scope, hash(raw), u.Username, now); err != nil {
			return nil, err
		}
		item := serviceToken{ID: id, Name: q.Name, Scope: q.Scope, CreatedBy: u.Username, CreatedAt: now}
		a.bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "token.created", Actor: u.Username, Target: id, Message: "Created " + q.Scope + " service token " + q.Name})
		return object{"token": raw, "item": item}, nil
	case "revoke":
		res, err := a.st.DB.ExecContext(ctx, "DELETE FROM service_tokens WHERE id=?", q.ID)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, errors.New("unknown service token")
		}
		a.bus.Emit(ctx, events.Event{Severity: model.SevNotice, Category: "token.revoked", Actor: u.Username, Target: q.ID, Message: "Revoked service token " + q.ID})
		return object{"ok": true}, nil
	default:
		return nil, errors.New("choose create or revoke")
	}
}
