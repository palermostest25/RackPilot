// SPDX-License-Identifier: Apache-2.0
package server

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
)

// upcoming projects the calendar using durable job times and phone overrides.
// Read only the keys in view in one snapshot, without loading job plans on each
// state refresh. The recent activity list may no longer contain last night's job.
func (a *App) upcoming(ctx context.Context, schedules []model.Schedule, now time.Time) ([]engine.Occurrence, error) {
	var calendar []engine.Occurrence
	keys := map[string]bool{}
	var extra []engine.Occurrence
	rules := make(map[string]model.Schedule)
	for _, s := range schedules {
		if s.Enabled {
			rules[s.ID] = s
			calendar = append(calendar, engine.Occurrences(s, now.Location(), now.Add(-36*time.Hour), now.AddDate(0, 0, 8))...)
		}
	}
	wakeTimes := map[string]time.Time{}
	for _, o := range calendar {
		keys[o.Key] = true
		if o.Kind == "startup" {
			wakeTimes[engine.OccKey(o.ScheduleID, o.Date, "shutdown")] = o.At
		}
	}
	// A weekday or timezone edit can remove the original date from the
	// calendar. Include recent keys so we can still find its pinned wake.
	for _, rule := range rules {
		if !rule.StartEnabled {
			continue
		}
		for offset := -3; offset <= 1; offset++ {
			date := now.UTC().AddDate(0, 0, offset).Format(time.DateOnly)
			key := engine.OccKey(rule.ID, date, "startup")
			if !keys[key] {
				keys[key], keys[engine.OccKey(rule.ID, date, "shutdown")] = true, true
				extra = append(extra, engine.Occurrence{ScheduleID: rule.ID, Date: date, Kind: "startup", Key: key})
			}
		}
	}
	calendar = append(calendar, extra...)
	out := []engine.Occurrence{}
	if len(keys) == 0 {
		return out, nil
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	rows, err := a.st.DB.QueryContext(ctx, `
		SELECT k.key, coalesce(j.state,''), coalesce(j.not_before,0), coalesce(json_extract(j.snapshot,'$.wake_at'),''),
		       sk.key IS NOT NULL, m.key IS NOT NULL, coalesce(d.value,''), coalesce(e.value,''), coalesce(w.value,'')
		FROM json_each(?) k
		LEFT JOIN jobs j ON j.occurrence_key=k.key
		LEFT JOIN overrides sk ON sk.key='skip:'||k.key
		LEFT JOIN overrides m ON m.key='missed:'||k.key
		LEFT JOIN overrides d ON d.key='delay:'||k.key
		LEFT JOIN overrides e ON e.key='early:'||k.key
		LEFT JOIN overrides w ON w.key='wake:'||k.key`, string(raw))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type status struct {
		state                     string
		due                       int64
		skip, missed              bool
		delay, early, wake, wakeO string
	}
	states := make(map[string]status, len(keys))
	for rows.Next() {
		var key string
		var s status
		if err := rows.Scan(&key, &s.state, &s.due, &s.wake, &s.skip, &s.missed, &s.delay, &s.early, &s.wakeO); err != nil {
			return nil, err
		}
		states[key] = s
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Occurrences orders each pair by its original time. A moved shutdown
	// keeps its local date key and the original morning wake.
	noWake := map[string]bool{}
	for _, o := range calendar {
		s := states[o.Key]
		rule := rules[o.ScheduleID]
		switch {
		case s.skip || s.state == engine.JobCancelled:
			o.Skipped = "skipped"
		case s.missed:
			o.Skipped = "missed"
		}
		if o.Kind == "shutdown" {
			planned := o.At
			delay, _ := strconv.Atoi(s.delay)
			o.At = planned.Add(time.Duration(delay) * time.Minute)
			if early, err := time.Parse(time.RFC3339, s.early); err == nil && early.Before(o.At) {
				o.At = early
				if warning := early.Add(-time.Duration(rule.WarningMin) * time.Minute); warning.Before(o.WarnAt) {
					o.WarnAt = warning
				}
			}
			if s.state == engine.JobPending {
				o.At = time.UnixMilli(s.due)
			}
			if !o.At.Equal(planned) {
				o.Planned, o.Early = &planned, o.At.Before(planned)
			}
			catch := rule.CatchUpMin
			if catch == 0 {
				catch = a.cfg.Int("scheduler.catch_up_min")
			}
			if wake, ok := wakeTimes[o.Key]; ok && s.state == "" && o.Skipped == "" {
				if ov, err := time.Parse(time.RFC3339, states[engine.OccKey(o.ScheduleID, o.Date, "startup")].wakeO); err == nil {
					wake = ov
				}
				if !o.At.Before(wake) {
					o.Skipped = "no time before startup"
				}
			}
			if s.state == "" && rule.ActiveSince != nil && o.At.Before(*rule.ActiveSince) {
				o.Skipped = "before activation"
			}
			if o.Skipped != "" || s.state == "" && now.Sub(o.At) > time.Duration(catch)*time.Minute {
				noWake[engine.OccKey(o.ScheduleID, o.Date, "startup")] = true
			}
		} else {
			down := states[engine.OccKey(o.ScheduleID, o.Date, "shutdown")]
			wake, err := time.Parse(time.RFC3339, down.wake)
			if err == nil && down.state != engine.JobCancelled && !down.skip && !s.skip && s.state == "" {
				o.At, o.WarnAt, o.Skipped = wake, wake, ""
				if rule.PauseUntil != nil && wake.Before(*rule.PauseUntil) {
					o.Skipped = "schedule paused"
				}
			} else if noWake[o.Key] && o.Skipped == "" {
				continue
			}
			if ov, err := time.Parse(time.RFC3339, s.wakeO); err == nil && s.state == "" && !s.skip {
				planned := o.At
				o.At, o.WarnAt = ov, ov
				if !planned.IsZero() && !o.At.Equal(planned) {
					o.Planned, o.Early = &planned, o.At.Before(planned)
				}
			}
		}
		if s.state != "" && s.state != engine.JobPending && s.state != engine.JobCancelled {
			continue
		}
		if o.At.After(now) {
			out = append(out, o)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, nil
}
