// SPDX-License-Identifier: Apache-2.0

// Package events records the append-only audit log and fans events out to
// bounded subscribers (SSE clients, notification router, webhooks).
// Subscribers that fall behind lose events rather than growing memory.
package events

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/store"
)

// Event is one audit record.
type Event struct {
	Seq      int64          `json:"seq"`
	TS       time.Time      `json:"ts"`
	Severity model.Severity `json:"severity"`
	Category string         `json:"category"` // e.g. job.blocked, ups.on_battery, auth.login
	Actor    string         `json:"actor"`
	Target   string         `json:"target"`
	JobID    string         `json:"job_id,omitempty"`
	Message  string         `json:"message"`
	Detail   map[string]any `json:"detail,omitempty"`
	// Ephemeral events (live telemetry ticks) are broadcast but not stored.
	Ephemeral bool `json:"-"`
}

// Bus stores and publishes events.
type Bus struct {
	st   *store.Store
	mu   sync.Mutex
	subs map[int]chan Event
	next int
	// Hooks are synchronous observers (notification router); they must not block.
	hooks []func(Event)
}

// New creates a bus.
func New(st *store.Store) *Bus { return &Bus{st: st, subs: map[int]chan Event{}} }

// Hook registers a synchronous observer.
func (b *Bus) Hook(fn func(Event)) {
	b.mu.Lock()
	b.hooks = append(b.hooks, fn)
	b.mu.Unlock()
}

// Subscribe returns a channel of events and a cancel function.
func (b *Bus) Subscribe(buf int) (<-chan Event, func()) {
	if buf <= 0 {
		buf = 64
	}
	ch := make(chan Event, buf)
	b.mu.Lock()
	id := b.next
	b.next++
	b.subs[id] = ch
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if c, ok := b.subs[id]; ok {
			delete(b.subs, id)
			close(c)
		}
		b.mu.Unlock()
	}
}

// Emit records (unless ephemeral) and broadcasts an event.
func (b *Bus) Emit(ctx context.Context, e Event) Event {
	if e.TS.IsZero() {
		e.TS = time.Now().UTC()
	}
	if e.Severity == "" {
		e.Severity = model.SevInfo
	}
	e.Message = secrets.RedactString(e.Message)
	if e.Detail != nil {
		e.Detail = secrets.RedactMap(e.Detail)
	}
	if !e.Ephemeral && b.st != nil {
		d, _ := json.Marshal(e.Detail)
		if e.Detail == nil {
			d = []byte("{}")
		}
		_ = b.st.Tx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `INSERT INTO audit(ts,severity,category,actor,target,job_id,message,detail) VALUES(?,?,?,?,?,?,?,?)`,
				e.TS.UnixMilli(), string(e.Severity), e.Category, e.Actor, e.Target, e.JobID, e.Message, string(d))
			if err != nil {
				return err
			}
			e.Seq, _ = res.LastInsertId()
			return nil
		})
	}
	b.mu.Lock()
	hooks := append([]func(Event){}, b.hooks...)
	for _, ch := range b.subs {
		select {
		case ch <- e:
		default: // slow subscriber: drop
		}
	}
	b.mu.Unlock()
	if !e.Ephemeral {
		for _, h := range hooks {
			h(e)
		}
	}
	return e
}

// Query filters the audit log.
type Query struct {
	Since     time.Time
	Until     time.Time
	Category  string // prefix match
	MinSev    model.Severity
	JobID     string
	Target    string
	Search    string
	Limit     int
	BeforeSeq int64
}

// List returns matching events newest first.
func List(ctx context.Context, st *store.Store, q Query) ([]Event, error) {
	var where []string
	var args []any
	if !q.Since.IsZero() {
		where = append(where, "ts >= ?")
		args = append(args, q.Since.UnixMilli())
	}
	if !q.Until.IsZero() {
		where = append(where, "ts <= ?")
		args = append(args, q.Until.UnixMilli())
	}
	if q.Category != "" {
		where = append(where, "category LIKE ?")
		args = append(args, strings.ReplaceAll(q.Category, "%", "")+"%")
	}
	if q.JobID != "" {
		where = append(where, "job_id = ?")
		args = append(args, q.JobID)
	}
	if q.Target != "" {
		where = append(where, "target = ?")
		args = append(args, q.Target)
	}
	if q.BeforeSeq > 0 {
		where = append(where, "seq < ?")
		args = append(args, q.BeforeSeq)
	}
	if q.Search != "" {
		where = append(where, "(message LIKE ? OR target LIKE ?)")
		s := "%" + strings.ReplaceAll(q.Search, "%", "") + "%"
		args = append(args, s, s)
	}
	if q.MinSev != "" {
		var sevs []string
		for _, s := range []model.Severity{model.SevInfo, model.SevNotice, model.SevWarning, model.SevCritical} {
			if model.SeverityRank(s) >= model.SeverityRank(q.MinSev) {
				sevs = append(sevs, "'"+string(s)+"'")
			}
		}
		where = append(where, "severity IN ("+strings.Join(sevs, ",")+")")
	}
	if q.Limit <= 0 || q.Limit > 5000 {
		q.Limit = 200
	}
	sqlq := "SELECT seq,ts,severity,category,actor,target,job_id,message,detail FROM audit"
	if len(where) > 0 {
		sqlq += " WHERE " + strings.Join(where, " AND ")
	}
	sqlq += " ORDER BY seq DESC LIMIT ?"
	args = append(args, q.Limit)
	rows, err := st.DB.QueryContext(ctx, sqlq, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var ts int64
		var sev, detail string
		if err := rows.Scan(&e.Seq, &ts, &sev, &e.Category, &e.Actor, &e.Target, &e.JobID, &e.Message, &detail); err != nil {
			return nil, err
		}
		e.TS = time.UnixMilli(ts).UTC()
		e.Severity = model.Severity(sev)
		_ = json.Unmarshal([]byte(detail), &e.Detail)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Prune deletes events older than the cutoff. History is only deleted by
// retention policy or explicit operator action.
func Prune(ctx context.Context, st *store.Store, before time.Time) (int64, error) {
	var n int64
	err := st.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM audit WHERE ts < ?`, before.UnixMilli())
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n, err
}
