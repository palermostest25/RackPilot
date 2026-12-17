// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"fmt"
	"math"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
)

// Outage states.
const (
	OSOnline        = "ONLINE"
	OSDebounce      = "ON_BATTERY_DEBOUNCE"
	OSOnBattery     = "ON_BATTERY"
	OSPrepare       = "PREPARE_SHUTDOWN"
	OSShuttingDown  = "SHUTTING_DOWN"
	OSSafeOff       = "SAFE_OFF"
	OSBlocked       = "BLOCKED"
	OSWaitingMains  = "WAITING_FOR_MAINS"
	OSRecoveryDelay = "RECOVERY_DELAY"
	OSStarting      = "STARTING"
	OSStale         = "STALE"
	OSUnknown       = "UNKNOWN"
)

// DomainState is persisted per power domain.
type DomainState struct {
	DomainID      string      `json:"domain_id"`
	State         string      `json:"state"`
	Since         time.Time   `json:"since"`
	OBSince       time.Time   `json:"ob_since,omitempty"`
	MainsSince    time.Time   `json:"mains_since,omitempty"`
	JobID         string      `json:"job_id,omitempty"`
	RecoveryJobID string      `json:"recovery_job_id,omitempty"`
	Critical      bool        `json:"critical"`
	Flaps         []time.Time `json:"flaps,omitempty"`
	LastReason    string      `json:"last_reason,omitempty"`
	PrevState     string      `json:"prev_state,omitempty"` // before STALE
	Shed          bool        `json:"shed"`
}

// PowerInput is aggregated telemetry for a domain.
type PowerInput struct {
	Fresh        bool
	LastGood     time.Time
	OnBattery    bool // any UPS on battery
	Online       bool // all UPS online
	LowBattery   bool
	FSD          bool
	Charge       float64 // worst
	ChargeValid  bool
	Runtime      float64 // worst, seconds
	RuntimeValid bool
	// JobState of the domain's active shutdown/recovery job, if any.
	JobState         string
	JobIssued        bool
	RecoveryJobState string
}

// EffectKind is a side effect requested by the state machine.
type EffectKind string

const (
	EffNotify            EffectKind = "notify"
	EffStartShutdown     EffectKind = "start_shutdown"
	EffCancelShutdown    EffectKind = "cancel_shutdown"
	EffStartRecovery     EffectKind = "start_recovery"
	EffShed              EffectKind = "shed_low_priority"
	EffSuppressSchedules EffectKind = "suppress_schedules"
)

// Effect is a requested action.
type Effect struct {
	Kind     EffectKind     `json:"kind"`
	Severity model.Severity `json:"severity,omitempty"`
	Event    string         `json:"event,omitempty"`
	Message  string         `json:"message,omitempty"`
	Expedite bool           `json:"expedite,omitempty"`
}

func notify(sev model.Severity, ev, msg string) Effect {
	return Effect{Kind: EffNotify, Severity: sev, Event: ev, Message: msg}
}

// ShutdownTrigger explains why a shutdown must start now ("" = not yet).
func ShutdownTrigger(in PowerInput, p model.OutagePolicy, obFor time.Duration) (reason string, critical bool) {
	if in.FSD {
		return "UPS signalled forced shutdown (FSD)", true
	}
	if in.LowBattery {
		return "UPS reports low battery (LB)", true
	}
	if in.ChargeValid && in.Charge <= p.CriticalChargePct {
		return fmt.Sprintf("battery %.0f%% ≤ critical %.0f%%", in.Charge, p.CriticalChargePct), true
	}
	need := math.Max(float64(p.MinRuntimeSec), float64(p.ExpectedShutdownSec+p.RuntimeReserveSec))
	if in.RuntimeValid && in.Runtime <= need {
		return fmt.Sprintf("runtime %.0fs ≤ needed %.0fs (expected shutdown %ds + reserve %ds)", in.Runtime, need, p.ExpectedShutdownSec, p.RuntimeReserveSec), in.Runtime <= float64(p.ExpectedShutdownSec)
	}
	if in.ChargeValid && in.Charge <= p.MinChargePct {
		return fmt.Sprintf("battery %.0f%% ≤ minimum %.0f%%", in.Charge, p.MinChargePct), false
	}
	if p.MaxOutageSec > 0 && obFor >= time.Duration(p.MaxOutageSec)*time.Second {
		return fmt.Sprintf("on battery for %s (max outage %ds)", obFor.Round(time.Second), p.MaxOutageSec), false
	}
	if obFor >= time.Duration(p.DebounceSec+p.GraceSec)*time.Second {
		return fmt.Sprintf("on battery for %s (grace %ds elapsed)", obFor.Round(time.Second), p.GraceSec), false
	}
	if !in.ChargeValid && !in.RuntimeValid && obFor >= time.Duration(p.DebounceSec)*time.Second {
		// No battery data at all: be conservative.
		return "on battery with no charge/runtime data: starting shutdown conservatively", false
	}
	return "", false
}

// StepOutage advances the domain state machine. It is pure: all effects are
// returned for the caller to apply. Wall-clock times are only used for
// persisted deadlines; callers must sanity-check clock jumps (see
// ClockSane).
func StepOutage(cur DomainState, in PowerInput, p model.OutagePolicy, now time.Time) (DomainState, []Effect) {
	next := cur
	var eff []Effect
	set := func(s string) {
		if next.State != s {
			next.State, next.Since = s, now
		}
	}
	if next.State == "" {
		next.State, next.Since = OSUnknown, now
	}
	// Prune flap history (10 minutes).
	var flaps []time.Time
	for _, f := range next.Flaps {
		if now.Sub(f) < 10*time.Minute && now.Sub(f) >= 0 {
			flaps = append(flaps, f)
		}
	}
	next.Flaps = flaps

	// A fresh response without OL or OB is not confirmation of mains.
	if in.Fresh && in.FSD {
		in.OnBattery = true
	}
	if !in.Fresh || (!in.OnBattery && !in.Online) {
		next.MainsSince = time.Time{}
		if p.StaleIsOutage && (cur.State == OSOnBattery || (cur.State == OSStale && cur.PrevState == OSOnBattery)) {
			next.State = OSOnBattery
			if cur.State == OSStale {
				eff = append(eff, notify(model.SevCritical, "ups.stale", "UPS telemetry lost on battery, continuing the configured outage countdown"))
			}
			// Never use old measurements or interpret disappearance as zero charge.
			elapsed := now.Sub(next.OBSince)
			if elapsed >= time.Duration(p.DebounceSec+p.GraceSec)*time.Second || (p.MaxOutageSec > 0 && elapsed >= time.Duration(p.MaxOutageSec)*time.Second) {
				set(OSPrepare)
				next.LastReason = "on-battery deadline reached while telemetry is stale"
				eff = append(eff, Effect{Kind: EffStartShutdown, Message: next.LastReason})
			}
			return next, eff
		}
		switch cur.State {
		case OSShuttingDown, OSPrepare, OSStarting:
			// Job keeps running on its own evidence; just alert once.
			if cur.State != OSStale && cur.PrevState == "" {
				eff = append(eff, notify(model.SevWarning, "ups.stale", "UPS telemetry is stale while a job is running; the job continues with its own evidence"))
				next.PrevState = cur.State
			}
			return next, eff
		case OSStale:
			return next, eff
		default:
			next.PrevState = cur.State
			set(OSStale)
			last := "no telemetry received yet"
			if !in.LastGood.IsZero() {
				last = "last good " + in.LastGood.Format(time.RFC3339)
			}
			eff = append(eff, notify(model.SevWarning, "ups.stale", fmt.Sprintf("UPS telemetry is stale (%s). This is not treated as a power outage. Native NUT protection, if configured, still applies.", last)))
			return next, eff
		}
	}
	if next.State == OSStale || next.State == OSUnknown {
		prev := cur.PrevState
		next.PrevState = ""
		if cur.State == OSStale {
			eff = append(eff, notify(model.SevNotice, "ups.telemetry_restored", "UPS telemetry restored"))
		}
		switch {
		case prev == OSRecoveryDelay || prev == OSWaitingMains || prev == OSSafeOff || prev == OSBlocked:
			next.State = prev
			if prev == OSRecoveryDelay {
				next.State = OSWaitingMains
			}
		case prev == OSDebounce || prev == OSOnBattery:
			next.State = prev
		case in.OnBattery:
			next.State, next.Since, next.OBSince = OSDebounce, now, now
		default:
			next.State, next.Since = OSOnline, now
		}
		if next.State == OSOnline && !in.OnBattery {
			return next, eff
		}
	}

	next.PrevState = ""
	obFor := time.Duration(0)
	if !next.OBSince.IsZero() {
		obFor = now.Sub(next.OBSince)
	}
	switch next.State {
	case OSOnline:
		if in.OnBattery {
			next.OBSince = now
			next.Flaps = append(next.Flaps, now)
			set(OSDebounce)
			if len(next.Flaps) >= 3 {
				eff = append(eff, notify(model.SevWarning, "ups.flapping", fmt.Sprintf("mains is flapping (%d transitions in 10 minutes)", len(next.Flaps))))
			}
			// LB/FSD skip the debounce.
			if r, crit := ShutdownTrigger(in, p, 0); crit {
				next.State, next.Critical, next.LastReason = OSPrepare, true, r
				eff = append(eff, notify(model.SevCritical, "ups.critical", "UPS critical immediately on battery: "+r),
					Effect{Kind: EffStartShutdown, Expedite: true, Message: r})
			}
		}
	case OSDebounce:
		if !in.OnBattery {
			set(OSOnline)
			next.OBSince = time.Time{}
			eff = append(eff, notify(model.SevInfo, "ups.blip", fmt.Sprintf("short mains interruption (%s), back on mains", obFor.Round(time.Second))))
			break
		}
		if r, crit := ShutdownTrigger(in, p, obFor); crit {
			next.State, next.Since, next.Critical, next.LastReason = OSPrepare, now, true, r
			eff = append(eff, notify(model.SevCritical, "ups.critical", r), Effect{Kind: EffStartShutdown, Expedite: true, Message: r})
			break
		}
		if obFor >= time.Duration(p.DebounceSec)*time.Second {
			set(OSOnBattery)
			eff = append(eff, notify(model.SevWarning, "ups.on_battery", describeBattery("Running on battery", in)))
			if p.SuppressSchedules {
				eff = append(eff, Effect{Kind: EffSuppressSchedules})
			}
			if p.ShedLowPriority && p.ShedPriorityBelow > 0 && !next.Shed {
				next.Shed = true
				eff = append(eff, Effect{Kind: EffShed, Message: "shedding low-priority loads"})
			}
			if r, _ := ShutdownTrigger(in, p, obFor); r != "" {
				next.State, next.LastReason = OSPrepare, r
				eff = append(eff, Effect{Kind: EffStartShutdown, Message: r})
			}
		}
	case OSOnBattery:
		if !in.OnBattery {
			set(OSOnline)
			next.OBSince, next.Shed = time.Time{}, false
			eff = append(eff, notify(model.SevNotice, "ups.mains_restored", fmt.Sprintf("mains restored after %s; no shutdown was started", obFor.Round(time.Second))))
			break
		}
		if r, crit := ShutdownTrigger(in, p, obFor); r != "" {
			next.State, next.Since, next.Critical, next.LastReason = OSPrepare, now, crit, r
			sev := model.SevWarning
			if crit {
				sev = model.SevCritical
			}
			eff = append(eff, notify(sev, "ups.shutdown_starting", "starting graceful shutdown: "+r), Effect{Kind: EffStartShutdown, Expedite: crit, Message: r})
		}
	case OSPrepare, OSShuttingDown:
		if next.State == OSPrepare && next.JobID != "" {
			set(OSShuttingDown)
		}
		if !in.OnBattery && !in.JobIssued && p.CancelIfMainsReturns && next.JobID != "" && (in.JobState == JobPending || in.JobState == JobRunning) {
			eff = append(eff, Effect{Kind: EffCancelShutdown, Message: "mains returned before any shutdown request was sent"},
				notify(model.SevNotice, "ups.mains_restored", "mains restored before shutdown began: outage shutdown cancelled"))
			next.JobID, next.OBSince, next.Critical = "", time.Time{}, false
			set(OSOnline)
			break
		}
		if !in.OnBattery && next.MainsSince.IsZero() {
			next.MainsSince = now
			eff = append(eff, notify(model.SevNotice, "ups.mains_restored", "mains restored during shutdown: finishing the orderly shutdown before any restart"))
		} else if in.OnBattery {
			next.MainsSince = time.Time{}
		}
		if !next.Critical {
			if r, crit := ShutdownTrigger(in, p, obFor); crit {
				next.Critical = true
				eff = append(eff, notify(model.SevCritical, "ups.critical", "battery critical during shutdown: "+r+". If a guest is stuck, power may be lost physically; RackPilot will not force-stop."))
			}
		}
		switch in.JobState {
		case JobCompleted:
			set(OSSafeOff)
			eff = append(eff, notify(model.SevNotice, "ups.safe_off", "outage shutdown completed: protected systems are off"))
		case JobBlocked, JobFailed:
			if next.State != OSBlocked {
				set(OSBlocked)
				eff = append(eff, notify(model.SevCritical, "ups.blocked", "outage shutdown is BLOCKED: some systems did not shut down gracefully and may lose power when the battery runs out. Check Activity."))
			}
		case JobCancelled, JobAborted:
			set(OSSafeOff)
		}
	case OSSafeOff, OSBlocked, OSWaitingMains:
		if in.JobState == JobBlocked && next.State == OSSafeOff {
			set(OSBlocked)
		}
		if in.OnBattery {
			next.MainsSince = time.Time{}
			if next.State != OSBlocked {
				set(OSWaitingMains)
			}
			break
		}
		if in.JobState == JobRunning || in.JobState == JobPending {
			break // let the shutdown finish before any restart
		}
		next.MainsSince = now
		set(OSRecoveryDelay)
		eff = append(eff, notify(model.SevNotice, "ups.recovery_delay", fmt.Sprintf("mains back; waiting %ds of stable power and %.0f%% charge before restarting", p.RecoveryStableSec, p.MinRechargePct)))
	case OSRecoveryDelay:
		if in.OnBattery {
			next.MainsSince = time.Time{}
			next.Flaps = append(next.Flaps, now)
			set(OSWaitingMains)
			eff = append(eff, notify(model.SevWarning, "ups.flapping", "mains dropped again during recovery delay; restart postponed"))
			break
		}
		if next.MainsSince.IsZero() || now.Before(next.MainsSince) {
			next.MainsSince = now
		}
		if in.LowBattery || in.JobState == JobRunning || in.JobState == JobPending || now.Sub(next.MainsSince) < time.Duration(p.RecoveryStableSec)*time.Second {
			break
		}
		if p.MinRechargePct > 0 {
			if !in.ChargeValid || math.IsNaN(in.Charge) || in.Charge > 100 {
				if next.LastReason != "no charge data" {
					next.LastReason = "no charge data"
					eff = append(eff, notify(model.SevWarning, "ups.recovery_waiting", "cannot confirm battery recharge (no charge data): staying off. Start systems manually when safe."))
				}
				break
			}
			if in.Charge < p.MinRechargePct {
				break
			}
		}
		if p.RecoveryMode == "remain_off" {
			set(OSOnline)
			next.JobID, next.OBSince, next.MainsSince, next.Critical, next.Shed = "", time.Time{}, time.Time{}, false, false
			eff = append(eff, notify(model.SevNotice, "ups.recovered", "mains stable; recovery policy is 'remain off': systems stay off until you start them"))
			break
		}
		set(OSStarting)
		eff = append(eff, Effect{Kind: EffStartRecovery, Message: "mains stable and battery recharged"}, notify(model.SevNotice, "ups.recovery_starting", "restoring systems that were running before the outage"))
	case OSStarting:
		if in.OnBattery {
			eff = append(eff, notify(model.SevWarning, "ups.on_battery", "mains lost again during recovery; the startup job finishes its current steps, outage handling resumes"))
		}
		switch in.RecoveryJobState {
		case JobCompleted, JobFailed, JobBlocked, JobCancelled, JobAborted, "":
			if in.RecoveryJobState != "" || next.RecoveryJobID == "" {
				set(OSOnline)
				sev := model.SevNotice
				msg := "outage recovery finished"
				if in.RecoveryJobState == JobFailed || in.RecoveryJobState == JobBlocked {
					sev, msg = model.SevWarning, "outage recovery finished with failures: check Activity"
				}
				eff = append(eff, notify(sev, "ups.recovered", msg))
				next.JobID, next.RecoveryJobID, next.OBSince, next.MainsSince, next.Critical, next.Shed = "", "", time.Time{}, time.Time{}, false, false
			}
		}
	}
	return next, eff
}

func describeBattery(prefix string, in PowerInput) string {
	s := prefix
	if in.ChargeValid {
		s += fmt.Sprintf(", charge %.0f%%", in.Charge)
	} else {
		s += ", charge not reported"
	}
	if in.RuntimeValid {
		s += fmt.Sprintf(", runtime %s", (time.Duration(in.Runtime) * time.Second).String())
	} else {
		s += ", runtime not reported"
	}
	return s
}

// ClockSane rejects wall-clock values that jumped implausibly relative to a
// persisted reference (e.g. RTC-less Pi booting at 1970 before NTP).
func ClockSane(now, lastPersisted time.Time) bool {
	if now.Year() < 2024 {
		return false
	}
	if !lastPersisted.IsZero() && now.Before(lastPersisted.Add(-5*time.Minute)) {
		return false
	}
	return true
}
