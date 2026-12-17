// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
)

var t0 = time.Date(2026, 12, 17, 22, 0, 0, 0, time.UTC)

func ol() PowerInput {
	return PowerInput{Fresh: true, Online: true, Charge: 100, ChargeValid: true, Runtime: 1800, RuntimeValid: true}
}
func ob(charge, runtime float64) PowerInput {
	return PowerInput{Fresh: true, OnBattery: true, Charge: charge, ChargeValid: true, Runtime: runtime, RuntimeValid: true}
}

func has(eff []Effect, k EffectKind) bool {
	for _, e := range eff {
		if e.Kind == k {
			return true
		}
	}
	return false
}

func run(t *testing.T, st DomainState, in PowerInput, p model.OutagePolicy, at time.Time) (DomainState, []Effect) {
	t.Helper()
	return StepOutage(st, in, p, at)
}

func TestBlipDoesNotShutdown(t *testing.T) {
	p := model.DefaultOutagePolicy()
	s, _ := run(t, DomainState{}, ol(), p, t0)
	if s.State != OSOnline {
		t.Fatal(s.State)
	}
	s, eff := run(t, s, ob(99, 1700), p, t0.Add(time.Second))
	if s.State != OSDebounce || has(eff, EffStartShutdown) {
		t.Fatalf("%s %v", s.State, eff)
	}
	s, eff = run(t, s, ol(), p, t0.Add(10*time.Second))
	if s.State != OSOnline || has(eff, EffStartShutdown) {
		t.Fatalf("blip caused %s %v", s.State, eff)
	}
}

func TestSustainedOutageStartsShutdownAfterGrace(t *testing.T) {
	p := model.DefaultOutagePolicy()
	s, _ := run(t, DomainState{State: OSOnline}, ob(99, 1700), p, t0)
	s, _ = run(t, s, ob(97, 1600), p, t0.Add(31*time.Second))
	if s.State != OSOnBattery {
		t.Fatal(s.State)
	}
	s, eff := run(t, s, ob(95, 1500), p, t0.Add(100*time.Second))
	if has(eff, EffStartShutdown) {
		t.Fatal("started before grace")
	}
	s, eff = run(t, s, ob(90, 1400), p, t0.Add(151*time.Second))
	if !has(eff, EffStartShutdown) || s.State != OSPrepare {
		t.Fatalf("expected shutdown after debounce+grace: %s %v", s.State, eff)
	}
}

func TestLowBatteryAndFSDExpedite(t *testing.T) {
	p := model.DefaultOutagePolicy()
	in := ob(95, 1500)
	in.LowBattery = true
	s, eff := run(t, DomainState{State: OSOnline}, in, p, t0)
	if s.State != OSPrepare || !has(eff, EffStartShutdown) || !s.Critical {
		t.Fatalf("LB must skip debounce: %s %v", s.State, eff)
	}
	in = ob(95, 1500)
	in.FSD = true
	s, eff = run(t, DomainState{State: OSOnBattery, OBSince: t0}, in, p, t0.Add(time.Second))
	if !has(eff, EffStartShutdown) {
		t.Fatal("FSD ignored")
	}
	for _, e := range eff {
		if e.Kind == EffStartShutdown && !e.Expedite {
			t.Fatal("FSD should expedite")
		}
	}
}

func TestRuntimeReserveTriggers(t *testing.T) {
	p := model.DefaultOutagePolicy() // expected 420 + reserve 300 = 720
	s, eff := run(t, DomainState{State: OSOnBattery, OBSince: t0}, ob(80, 700), p, t0.Add(40*time.Second))
	if !has(eff, EffStartShutdown) {
		t.Fatalf("runtime below expected shutdown+reserve should trigger: %s", s.State)
	}
}

func TestMissingRuntimeIsNotZero(t *testing.T) {
	p := model.DefaultOutagePolicy()
	in := PowerInput{Fresh: true, OnBattery: true, Charge: 95, ChargeValid: true}
	_, eff := run(t, DomainState{State: OSOnBattery, OBSince: t0}, in, p, t0.Add(40*time.Second))
	if has(eff, EffStartShutdown) {
		t.Fatal("missing runtime treated as zero")
	}
}

func TestStaleTelemetryIsNotOutage(t *testing.T) {
	p := model.DefaultOutagePolicy()
	s, eff := run(t, DomainState{State: OSOnline}, PowerInput{Fresh: false, LastGood: t0}, p, t0.Add(time.Minute))
	if s.State != OSStale || has(eff, EffStartShutdown) {
		t.Fatalf("%s %v", s.State, eff)
	}
	s, _ = run(t, s, ol(), p, t0.Add(2*time.Minute))
	if s.State != OSOnline {
		t.Fatal(s.State)
	}
}

func TestStaleWhileOnBatteryFailsafeOnlyWhenOptedIn(t *testing.T) {
	p := model.DefaultOutagePolicy()
	s, _ := run(t, DomainState{State: OSOnBattery, OBSince: t0}, PowerInput{Fresh: false}, p, t0.Add(time.Minute))
	s2, _ := run(t, s, PowerInput{Fresh: false}, p, t0.Add(2*time.Minute))
	if s2.State != OSStale {
		t.Fatal(s2.State)
	}
	p.StaleIsOutage = true
	s3, _ := run(t, s, PowerInput{Fresh: false}, p, t0.Add(2*time.Minute))
	if s3.State != OSOnBattery {
		t.Fatal("opt-in failsafe did not keep outage handling", s3.State)
	}
}

func TestMainsReturnBeforeAnyRequestCancels(t *testing.T) {
	p := model.DefaultOutagePolicy()
	s := DomainState{State: OSPrepare, OBSince: t0, JobID: "job1"}
	in := ol()
	in.JobState, in.JobIssued = JobPending, false
	s, eff := run(t, s, in, p, t0.Add(time.Minute))
	if !has(eff, EffCancelShutdown) || s.State != OSOnline {
		t.Fatalf("%s %v", s.State, eff)
	}
}

func TestMainsReturnAfterShutdownStartedFinishesFirst(t *testing.T) {
	p := model.DefaultOutagePolicy()
	s := DomainState{State: OSShuttingDown, OBSince: t0, JobID: "job1"}
	in := ol()
	in.JobState, in.JobIssued = JobRunning, true
	s, eff := run(t, s, in, p, t0.Add(time.Minute))
	if has(eff, EffCancelShutdown) || has(eff, EffStartRecovery) || s.State != OSShuttingDown {
		t.Fatalf("opposing command while shutting down: %s %v", s.State, eff)
	}
	in.JobState = JobCompleted
	s, _ = run(t, s, in, p, t0.Add(2*time.Minute))
	if s.State != OSSafeOff {
		t.Fatal(s.State)
	}
	s, _ = run(t, s, in, p, t0.Add(3*time.Minute))
	if s.State != OSRecoveryDelay {
		t.Fatal(s.State)
	}
	// Not yet stable.
	s, eff = run(t, s, in, p, t0.Add(4*time.Minute))
	if has(eff, EffStartRecovery) {
		t.Fatal("recovery before stable period")
	}
	// Battery below recharge threshold.
	low := in
	low.Charge = 30
	s, eff = run(t, s, low, p, t0.Add(10*time.Minute))
	if has(eff, EffStartRecovery) {
		t.Fatal("recovery before recharge")
	}
	s, eff = run(t, s, in, p, t0.Add(11*time.Minute))
	if !has(eff, EffStartRecovery) || s.State != OSStarting {
		t.Fatalf("%s %v", s.State, eff)
	}
}

func TestFlappingDuringRecoveryResets(t *testing.T) {
	p := model.DefaultOutagePolicy()
	s := DomainState{State: OSRecoveryDelay, MainsSince: t0}
	s, _ = run(t, s, ob(80, 900), p, t0.Add(time.Minute))
	if s.State != OSWaitingMains {
		t.Fatal(s.State)
	}
}

func TestBlockedJobRaisesCritical(t *testing.T) {
	p := model.DefaultOutagePolicy()
	in := ob(40, 600)
	in.JobState, in.JobIssued = JobBlocked, true
	s, eff := run(t, DomainState{State: OSShuttingDown, JobID: "j", OBSince: t0}, in, p, t0.Add(5*time.Minute))
	if s.State != OSBlocked {
		t.Fatal(s.State)
	}
	found := false
	for _, e := range eff {
		if e.Kind == EffNotify && e.Severity == model.SevCritical {
			found = true
		}
	}
	if !found {
		t.Fatal("no critical alert")
	}
}

func TestRecoveryUnknownChargeStaysOff(t *testing.T) {
	p := model.DefaultOutagePolicy()
	in := PowerInput{Fresh: true, Online: true}
	s, eff := run(t, DomainState{State: OSRecoveryDelay, MainsSince: t0}, in, p, t0.Add(time.Hour))
	if has(eff, EffStartRecovery) || s.State != OSRecoveryDelay {
		t.Fatal("recovered without charge data")
	}
}

func TestRemainOffPolicy(t *testing.T) {
	p := model.DefaultOutagePolicy()
	p.RecoveryMode = "remain_off"
	s, eff := run(t, DomainState{State: OSRecoveryDelay, MainsSince: t0}, ol(), p, t0.Add(time.Hour))
	if has(eff, EffStartRecovery) || s.State != OSOnline {
		t.Fatal(s.State)
	}
}

func TestClockSanity(t *testing.T) {
	if ClockSane(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC), time.Time{}) {
		t.Fatal("1970 accepted")
	}
	if ClockSane(t0, t0.Add(time.Hour)) {
		t.Fatal("backwards jump accepted")
	}
	if !ClockSane(t0, t0.Add(-time.Hour)) {
		t.Fatal("normal time rejected")
	}
}
