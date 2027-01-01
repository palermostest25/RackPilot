// SPDX-License-Identifier: Apache-2.0
package insights

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

func TestBlockerAlertsNameTheProblem(t *testing.T) {
	s := newService(t)
	var c capture
	srv := c.server(t)
	n := saveChannel(t, s, model.Notifier{ID: "p", Name: "phone", Type: "ntfy", Enabled: true, URL: srv.URL, Topic: "rack", MinSeverity: "notice", TLS: model.TLSConfig{PinSHA256: netx.Fingerprint(srv.Certificate().Raw)}}, "tk_example")
	send := func(e events.Event) string {
		t.Helper()
		e.TS = time.Now()
		if !s.routeNtfy(t.Context(), e) {
			t.Fatal(e.Category, "not sent to ntfy")
		}
		if err := s.publish(t.Context(), n, e); err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.Unmarshal(c.body, &body)
		return body["message"].(string)
	}
	b := engine.Blocker{SystemID: "a", Name: "deploy", VMID: 203, Reason: "is locked by Proxmox (backup)", Action: "let the backup finish", Hosts: []string{"alpha", "nas"}}
	for _, cat := range []string{"schedule.blocker", "schedule.unresolved", "schedule.error", "schedule.missed", "job.waiting"} {
		if got := send(events.Event{Category: cat, Severity: model.SevWarning, Message: b.Text()}); got != b.Text() || !strings.Contains(got, "deploy (ID 203)") || !strings.Contains(got, "alpha and nas") {
			t.Fatal(cat, got)
		}
	}
	got := send(events.Event{Category: "schedule.error", Severity: model.SevWarning, Message: `Get "https://192.0.2.9:8006/api2/json/version": dial tcp 192.0.2.9:8006: refused, PVEAPIToken=a@pve!x=123e4567, 02:00:5e:00:00:01`})
	for _, private := range []string{"192.0.2.9", "123e4567", "02:00:5e"} {
		if strings.Contains(got, private) {
			t.Fatal("leaked", got)
		}
	}
	// Two problems in one night are two alerts. The same one is not.
	a1 := events.Event{Category: "schedule.blocker", Target: "x", Message: "one"}
	a2 := events.Event{Category: "schedule.blocker", Target: "x", Message: "two"}
	if key(a1) == key(a2) || key(a1) != key(a1) {
		t.Fatal("dedupe key")
	}
	for _, cat := range []string{"schedule.checked", "job.closed", "job.replanned", "inventory.synced"} {
		if s.routeNtfy(t.Context(), events.Event{Category: cat, Severity: model.SevNotice}) {
			t.Fatal(cat, "is routine and must stay quiet")
		}
	}
}

func TestBlockedAndRecoveredNightMessages(t *testing.T) {
	s := newService(t)
	var c capture
	srv := c.server(t)
	n := saveChannel(t, s, model.Notifier{ID: "p", Name: "phone", Type: "ntfy", Enabled: true, URL: srv.URL, Topic: "rack", MinSeverity: "notice", TLS: model.TLSConfig{PinSHA256: netx.Fingerprint(srv.Certificate().Raw)}}, "tk_example")
	now := time.Now()
	down := &engine.Job{ID: "down", Kind: "shutdown", OccurrenceKey: "sched:n:2027-01-01:shutdown", State: engine.JobBlocked, CreatedAt: now, Meta: engine.JobMeta{ScheduleID: "n"}, Steps: []engine.Step{
		{JobID: "down", Idx: 0, SystemID: "g", Name: "Kemp", Action: engine.ActShutdown, State: engine.StepBlocked, LastError: "still on after 180s"},
		{JobID: "down", Idx: 1, SystemID: "h", Name: "alpha", Action: engine.ActShutdown, State: engine.StepBlocked, BlockedBy: "waiting on Kemp (blocked)"},
	}}
	up := &engine.Job{ID: "up", Kind: "startup", OccurrenceKey: "sched:n:2027-01-01:startup", State: engine.JobCompleted, CreatedAt: now, Meta: engine.JobMeta{ScheduleID: "n", ParentJobID: "down"}}
	for _, j := range []*engine.Job{down, up} {
		if err := engine.InsertJob(t.Context(), s.st, j); err != nil {
			t.Fatal(err)
		}
	}
	// A paired phone takes routine results, but not the outcome of a bad night.
	if _, err := s.st.DB.Exec(`INSERT INTO devices(id,name,platform,token_hash,created_at,created_by,last_seen) VALUES('d','Phone','ios','h',1,'owner',1)`); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ cat, job, want string }{
		{"job.blocked", "down", "Kemp: still on after 180s"},
		{"job.completed", "up", "recovered after last night's incomplete shutdown"},
	} {
		e := events.Event{TS: now, Category: x.cat, JobID: x.job, Severity: model.SevWarning}
		if !s.routeNtfy(t.Context(), e) {
			t.Fatal(x.cat, "not sent")
		}
		if err := s.publish(t.Context(), n, e); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(c.body), x.want) {
			t.Fatal(string(c.body))
		}
	}
}
