// SPDX-License-Identifier: Apache-2.0

package insights

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
)

type action struct {
	Action  string            `json:"action"`
	Label   string            `json:"label"`
	URL     string            `json:"url"`
	Method  string            `json:"method,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

func hash(raw string) string { sum := sha256.Sum256([]byte(raw)); return hex.EncodeToString(sum[:]) }
func tag(j *engine.Job) string {
	return hash(fmt.Sprintf("%s/%s/%s/%d/%d/%d", j.ID, j.OccurrenceKey, j.State, j.PolicyVersion, j.NotBefore.UnixMilli(), j.UpdatedAt.UnixMilli()))
}
func eligible(j *engine.Job, now time.Time) bool {
	return j != nil && j.State == engine.JobPending && j.Kind == "shutdown" && j.Priority == engine.PrioScheduled && j.Meta.ScheduleID != "" && j.Meta.DomainID == "" && strings.HasPrefix(j.OccurrenceKey, "sched:"+j.Meta.ScheduleID+":") && strings.HasSuffix(j.OccurrenceKey, ":shutdown") && now.Before(j.NotBefore)
}

// Called under edit lock. The provider receives a short-lived capability only
// if the administrator explicitly trusts this recipient and HTTPS endpoint.
func (s *Service) actions(ctx context.Context, n model.Notifier, e events.Event, base string) []action {
	if base == "" {
		return nil
	}
	open := action{Action: "view", Label: "Open plan", URL: base + "/#notifications"}
	if e.Category == "step.blocked" || e.Category == "job.blocked" {
		open.Label = "Review & retry graceful"
	}
	out := []action{open}
	if !n.Actions || !n.Enabled || e.Category != "schedule.warning" || s.demo {
		return out
	}
	j, err := engine.LoadJob(ctx, s.st, e.JobID)
	now := time.Now()
	if err != nil || !eligible(j, now) || j.Meta.ScheduleID != e.Target {
		return out
	}
	exp := now.Add(s.cfg.Duration("notify.action_token_min", time.Minute))
	if j.NotBefore.Before(exp) {
		exp = j.NotBefore
	}
	for _, a := range []struct{ id, label string }{{"skip", "Skip tonight"}, {"delay", "Delay 2 hours"}} {
		if a.id == "delay" && j.Meta.DelayedMin+120 > s.cfg.Int("scheduler.max_delay_min") {
			continue
		}
		var raw [32]byte
		_, _ = rand.Read(raw[:])
		token := base64.RawURLEncoding.EncodeToString(raw[:])
		_, err := s.st.DB.ExecContext(ctx, `INSERT INTO action_tokens(hash,action,scope,recipient,state_tag,created_at,expires_at) VALUES(?,?,?,?,?,?,?)`, hash(token), a.id, j.ID, n.ID, tag(j), now.UnixMilli(), exp.UnixMilli())
		if err == nil {
			out = append(out, action{Action: "http", Label: a.label, URL: base + "/api/v1/mobile/action", Method: "POST", Headers: map[string]string{"X-Plan-Action": token}})
		}
	}
	return out
}
func (s *Service) mobile(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	s.mu.Lock()
	if now.After(s.reset) {
		s.attempts = 0
		s.reset = now.Add(time.Minute)
	}
	s.attempts++
	allow := s.attempts <= 40
	s.mu.Unlock()
	if !allow {
		fail(w, 429, "Too many attempts")
		return
	}
	token := r.Header.Get("X-Plan-Action")
	if len(token) != 43 || r.Header.Get("Origin") != "" || r.Header.Get("Cookie") != "" || s.demo {
		fail(w, 403, "Invalid action")
		return
	}
	// Serialize sibling buttons. Consume before dispatch and recheck the durable
	// job, so concurrent clients and retries cannot repeat an override.
	s.edit.Lock()
	defer s.edit.Unlock()
	ctx := r.Context()
	var op, id, recipient, state string
	key := hash(token)
	err := s.st.DB.QueryRowContext(ctx, `UPDATE action_tokens SET used_at=?,outcome='claimed' WHERE hash=? AND used_at=0 AND created_at<=? AND expires_at>? AND dangerous=0 RETURNING action,scope,recipient,state_tag`, now.UnixMilli(), key, now.UnixMilli(), now.UnixMilli()).Scan(&op, &id, &recipient, &state)
	if err != nil {
		s.bus.Emit(ctx, events.Event{Category: "mobile.denied", Actor: "mobile", Message: "Expired, invalid or previously used action rejected"})
		fail(w, 403, "Expired or already used")
		return
	}
	actor := "mobile:" + recipient
	outcome := "rejected"
	j, err := engine.LoadJob(ctx, s.st, id)
	if err == nil && eligible(j, time.Now()) && tag(j) == state {
		switch op {
		case "skip":
			err = s.sc.Skip(ctx, j.OccurrenceKey, actor)
		case "delay":
			_, err = s.sc.Delay(ctx, j.OccurrenceKey, 2*time.Hour, s.cfg.Duration("scheduler.max_delay_min", time.Minute), actor)
		default:
			err = engine.ErrStepState
		}
		if err == nil {
			outcome = "applied"
		}
	}
	_, _ = s.st.DB.ExecContext(ctx, "UPDATE action_tokens SET outcome=? WHERE hash=?", outcome, key)
	s.bus.Emit(ctx, events.Event{Category: "mobile." + outcome, Actor: actor, JobID: id, Severity: model.SevNotice, Message: "Phone override " + op + " " + outcome})
	if outcome != "applied" {
		fail(w, 409, "The plan has changed or the override is unavailable")
		return
	}
	respond(w, 200, map[string]bool{"ok": true})
}
