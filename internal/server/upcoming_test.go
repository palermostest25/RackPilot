// SPDX-License-Identifier: Apache-2.0
package server

import (
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
)

func TestUpcomingEffectiveSchedule(t *testing.T) {
	a := rig(t, true).a
	now := time.Date(2030, 1, 1, 19, 0, 0, 0, time.UTC)
	night := model.Schedule{ID: "weekly", Enabled: true, ShutdownAt: "23:00", StartAt: "06:00", StartEnabled: true, WarningMin: 30, Days: [7]bool{true, true, true, true, true, true, true}}
	key := engine.OccKey(night.ID, "2030-01-01", "shutdown")
	override := func(kind, value string) {
		t.Helper()
		if err := engine.SetOverride(t.Context(), a.st, kind, key, value, "test"); err != nil {
			t.Fatal(err)
		}
	}
	check := func(at time.Time, kind string, hours float64) engine.Occurrence {
		t.Helper()
		up, err := a.upcoming(t.Context(), []model.Schedule{night}, at)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range up {
			if o.Skipped != "" {
				continue
			}
			want := now.Add(time.Duration(hours*60) * time.Minute)
			if o.Kind != kind || !o.At.Equal(want) {
				t.Fatalf("next = %+v, want %s %v", o, kind, want)
			}
			return o
		}
		t.Fatal("no upcoming action")
		return engine.Occurrence{}
	}
	check(now, "shutdown", 4)
	override(engine.OvDelay, "420") // old overrides may reach the paired wake
	check(now, "shutdown", 28)
	override(engine.OvDelay, "120")
	check(now.Add(5*time.Hour), "shutdown", 6)
	override(engine.OvEarly, now.Add(time.Hour).Format(time.RFC3339))
	o := check(now, "shutdown", 1)
	if !o.Early || !o.WarnAt.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("wrong warning %+v", o)
	}
	// The pending job's current due time supersedes any pre-job override.
	_, err := a.st.DB.Exec(`INSERT INTO jobs(id,kind,occurrence_key,state,dry_run,reason,priority,requested_by,policy_version,created_at,updated_at,not_before)
	VALUES ('sample','shutdown',?,'pending',1,'sample',0,'test',1,0,0,?)`, key, now.Add(2*time.Hour).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	check(now, "shutdown", 2)
	for _, state := range []string{engine.JobCompleted, engine.JobCancelled} {
		if _, err := a.st.DB.Exec("UPDATE jobs SET state=? WHERE id='sample'", state); err != nil {
			t.Fatal(err)
		}
		if state == engine.JobCompleted {
			check(now.Add(3*time.Hour), "startup", 11)
			if _, err := a.st.DB.Exec(`UPDATE jobs SET snapshot=json_object('wake_at',?) WHERE id='sample'`, now.Add(10*time.Hour).Format(time.RFC3339)); err != nil {
				t.Fatal(err)
			}
			check(now.Add(3*time.Hour), "startup", 10)
			night.Days[now.Weekday()] = false
			check(now.Add(3*time.Hour), "startup", 10)
			// Wake override replaces the pinned wake time in upcoming.
			wakeKey := engine.OccKey(night.ID, "2030-01-01", "startup")
			if err := engine.SetOverride(t.Context(), a.st, engine.OvWake, wakeKey, now.Add(9*time.Hour).Format(time.RFC3339), "phone"); err != nil {
				t.Fatal(err)
			}
			wo := check(now.Add(3*time.Hour), "startup", 9)
			if !wo.Early || wo.Planned == nil || !wo.Planned.Equal(now.Add(10*time.Hour)) {
				t.Fatalf("wake override metadata missing: %+v", wo)
			}
			_ = engine.ClearOverride(t.Context(), a.st, engine.OvWake, wakeKey)
			night.Days[now.Weekday()] = true
		} else {
			check(now, "shutdown", 28)
		}
	}
	if _, err := a.st.DB.Exec("DELETE FROM jobs WHERE id='sample'"); err != nil {
		t.Fatal(err)
	}
	check(now.Add(8*time.Hour), "shutdown", 28) // no previous shutdown to restore
	override(engine.OvSkip, "skipped by test")
	check(now, "shutdown", 28)
}
