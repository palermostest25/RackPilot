// SPDX-License-Identifier: Apache-2.0
package insights

import (
	"context"
	"regexp"
	"strings"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/store"
)

// Only scheduled runs appear in mobile status. Manual, test and emergency
// failures must never disappear because the phone handles nightly results.
func (s *Service) routeNtfy(ctx context.Context, e events.Event) bool {
	var kind string
	switch e.Category {
	case "schedule.warning", "job.completed", "job.failed", "job.aborted", "job.blocked":
		var key, action string
		var dry bool
		if err := s.st.DB.QueryRowContext(ctx, "SELECT occurrence_key,kind,dry_run FROM jobs WHERE id=?", e.JobID).Scan(&key, &action, &dry); err != nil || dry || !strings.HasPrefix(key, "sched:") {
			return true
		}
		parts := strings.Split(key, ":")
		if len(parts) != 4 {
			return true
		}
		kind = "failure"
		required := false
		switch e.Category {
		case "schedule.warning":
			kind = "warning"
			sc, err := store.Get[model.Schedule](ctx, s.st, store.KindSchedule, parts[1])
			if err != nil {
				return true
			}
			required = sc.BlockIfWarningUndelivered
		case "job.completed":
			kind = action
			// A start after a night that went wrong is its outcome: it goes
			// where the failure went.
			if action == "startup" && s.afterFailure(ctx, e.JobID) {
				kind = "failure"
			}
		}
		var paired bool
		if err := s.st.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM devices)").Scan(&paired); err != nil {
			return true
		}
		return s.cfg.AlertDestination(kind, paired, required) == "ntfy"
	case "schedule.skipped", "schedule.unskipped", "schedule.delayed", "schedule.early", "schedule.early_reset", "schedule.wake_changed", "schedule.wake_reset", "schedule.updated", "domain.updated", "job.delayed", "job.advanced", "job.restored", "mobile.applied", "climate.manual_on", "climate.manual_off", "climate.manual_auto", "climate.rule_updated":
		kind = "changes"
	case "job.closed", "job.replanned", "schedule.checked", "inventory.synced", "inventory.guest":
		kind = "progress"
	case "climate.auto_on", "climate.auto_off", "climate.fault":
		kind = "climate"
	case "job.created", "job.started", "job.cancelled":
		kind = "progress"
	default:
		switch {
		case strings.HasPrefix(e.Category, "ups."), strings.HasPrefix(e.Category, "outlet."):
			kind = "ups"
		case e.Severity == model.SevCritical:
			return true
		case strings.HasPrefix(e.Category, "step."):
			kind = "progress"
		case model.SeverityRank(e.Severity) >= model.SeverityRank(model.SevWarning):
			return true
		case strings.HasPrefix(e.Category, "auth."), strings.HasPrefix(e.Category, "api."), strings.HasPrefix(e.Category, "controller."), strings.HasPrefix(e.Category, "update."), e.Category == "mobile.paired", e.Category == "mobile.unpaired", e.Category == "mobile.rejected":
			kind = "activity"
		default:
			return true
		}
	}
	return s.cfg.AlertDestination(kind, false, false) == "ntfy"
}

// afterFailure reports whether a startup follows a shutdown that did not finish.
func (s *Service) afterFailure(ctx context.Context, jobID string) bool {
	j, err := engine.LoadJob(ctx, s.st, jobID)
	if err != nil || j.Meta.ParentJobID == "" {
		return false
	}
	down, err := engine.LoadJob(ctx, s.st, j.Meta.ParentJobID)
	return err == nil && (down.State == engine.JobBlocked || down.State == engine.JobFailed)
}

var (
	urls      = regexp.MustCompile(`(?i)\b(?:https?|tcp|udp)://[^\s"]+`)
	addresses = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b|\[[0-9a-fA-F:]+\](?::\d+)?|\b(?:[0-9a-fA-F]{2}[:-]){5}[0-9a-fA-F]{2}\b`)
)

// public prepares an engine message for an external service: names and reasons
// stay, secrets and network addresses do not.
func public(msg string) string {
	msg = secrets.RedactString(msg)
	msg = addresses.ReplaceAllString(urls.ReplaceAllString(msg, "(address)"), "(address)")
	if r := []rune(msg); len(r) > 900 {
		msg = string(r[:900]) + "…"
	}
	return msg
}
