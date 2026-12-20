// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestEarlyBeforeWarningMovesWarningAndKeepsPairing(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 20, 0, 0, 0, perth)
	r, s, setNow := schedRig(t, now)
	ctx := context.Background()
	key := OccKey("s1", "2026-12-17", "shutdown")
	at, err := s.Early(ctx, key, time.Date(2026, 12, 17, 21, 0, 0, 0, perth), "phone")
	if err != nil || !at.Equal(time.Date(2026, 12, 17, 21, 0, 0, 0, perth)) {
		t.Fatal(at, err)
	}
	o, _ := NextShutdown(ctx, r.st, perth, now)
	if o == nil || !o.Early || !o.At.Equal(at) || o.Planned == nil || o.Planned.In(perth).Format("15:04") != "23:00" {
		t.Fatalf("next shutdown does not show the early time: %+v", o)
	}
	// Warning is 30 minutes: nothing before 20:30, the job at 20:30.
	setNow(now.Add(29 * time.Minute))
	s.Tick(ctx)
	if j, _ := JobByOccurrence(ctx, r.st, key); j != nil {
		t.Fatal("job created before the moved warning")
	}
	setNow(now.Add(30 * time.Minute))
	s.Tick(ctx)
	j, _ := JobByOccurrence(ctx, r.st, key)
	if j == nil || j.State != JobPending || !j.NotBefore.Equal(at) {
		t.Fatalf("expected pending job at the early time: %+v", j)
	}
	full, _ := LoadJob(ctx, r.st, j.ID)
	if full.Meta.EarlyFrom == nil || full.Meta.EarlyFrom.In(perth).Format("15:04") != "23:00" {
		t.Fatalf("planned time not kept: %+v", full.Meta)
	}
	if full.OccurrenceKey != key {
		t.Fatal("occurrence key changed; the morning start would not pair")
	}
}

func TestEarlyOnPendingJobAndReset(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 22, 40, 0, 0, perth)
	r, s, _ := schedRig(t, now)
	ctx := context.Background()
	s.Tick(ctx)
	key := OccKey("s1", "2026-12-17", "shutdown")
	at, err := s.Early(ctx, key, now.Add(10*time.Minute), "phone")
	if err != nil || !at.Equal(now.Add(10*time.Minute)) {
		t.Fatal(at, err)
	}
	j, _ := JobByOccurrence(ctx, r.st, key)
	if !j.NotBefore.Equal(at) {
		t.Fatal(j.NotBefore)
	}
	if err := s.ResetEarly(ctx, key, "phone"); err != nil {
		t.Fatal(err)
	}
	j, _ = JobByOccurrence(ctx, r.st, key)
	if j.NotBefore.In(perth).Format("15:04") != "23:00" {
		t.Fatal("reset did not restore the planned time", j.NotBefore)
	}
	if _, ok := GetOverride(ctx, r.st, OvEarly, key); ok {
		t.Fatal("early override left behind")
	}
	if err := s.ResetEarly(ctx, key, "phone"); err != nil {
		t.Fatal("reset without an early time should be a no-op", err)
	}
}

func TestEarlyRejectsInvalidTimes(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, perth)
	_, s, _ := schedRig(t, now)
	ctx := context.Background()
	key := OccKey("s1", "2026-12-17", "shutdown")
	for name, at := range map[string]time.Time{
		"after planned": time.Date(2026, 12, 17, 23, 30, 0, 0, perth),
		"too early":     time.Date(2026, 12, 17, 10, 0, 0, 0, perth),
	} {
		if _, err := s.Early(ctx, key, at, "phone"); !errors.Is(err, ErrStepState) {
			t.Fatalf("%s accepted: %v", name, err)
		}
	}
	for _, bad := range []string{"sched:s1:2026-12-17:startup", "test-down:x", "sched:nope:2026-12-17:shutdown"} {
		if _, err := s.Early(ctx, bad, now.Add(time.Hour), "phone"); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
	if err := s.Skip(ctx, key, "phone"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Early(ctx, key, time.Date(2026, 12, 17, 22, 0, 0, 0, perth), "phone"); err == nil {
		t.Fatal("skipped occurrence moved earlier")
	}
}

func TestDelayAfterEarlyBeforeWarning(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 19, 0, 0, 0, perth)
	r, s, _ := schedRig(t, now)
	ctx := context.Background()
	key := OccKey("s1", "2026-12-17", "shutdown")
	if _, err := s.Early(ctx, key, time.Date(2026, 12, 17, 21, 0, 0, 0, perth), "phone"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Delay(ctx, key, time.Hour, 3*time.Hour, "phone"); err != nil {
		t.Fatal(err)
	}
	o, _ := NextShutdown(ctx, r.st, perth, now)
	if o.At.In(perth).Format("15:04") != "22:00" {
		t.Fatal("delay ignored an early time", o.At)
	}
	// Past the planned time the early override gives way to a plain delay.
	if _, err := s.Delay(ctx, key, 2*time.Hour, 3*time.Hour, "phone"); err != nil {
		t.Fatal(err)
	}
	o, _ = NextShutdown(ctx, r.st, perth, now)
	if o.At.In(perth).Format("15:04") != "00:00" || o.Early {
		t.Fatalf("expected a one hour delay: %+v", o)
	}
}

func TestEarlyNowStartsPendingJob(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 22, 40, 0, 0, perth)
	r, s, _ := schedRig(t, now)
	ctx := context.Background()
	s.Tick(ctx)
	key := OccKey("s1", "2026-12-17", "shutdown")
	at, err := s.Early(ctx, key, time.Time{}, "phone")
	if err != nil || !at.Equal(now) {
		t.Fatal(at, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		j, _ := JobByOccurrence(ctx, r.st, key)
		if j.State != JobPending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("job did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := s.Early(ctx, key, time.Time{}, "phone"); !errors.Is(err, ErrStepState) {
		t.Fatal("moved a started job", err)
	}
}

func TestUnskipOnlyBeforeWarning(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 20, 0, 0, 0, perth)
	r, s, setNow := schedRig(t, now)
	ctx := context.Background()
	key := OccKey("s1", "2026-12-17", "shutdown")
	if err := s.Unskip(ctx, key, "phone"); err == nil {
		t.Fatal("unskipped an occurrence that was not skipped")
	}
	if err := s.Skip(ctx, key, "phone"); err != nil {
		t.Fatal(err)
	}
	if err := s.Unskip(ctx, key, "phone"); err != nil {
		t.Fatal(err)
	}
	setNow(time.Date(2026, 12, 17, 22, 35, 0, 0, perth))
	s.Tick(ctx)
	if err := s.Skip(ctx, key, "phone"); err != nil {
		t.Fatal(err)
	}
	if err := s.Unskip(ctx, key, "phone"); err == nil {
		t.Fatal("restored a cancelled job's occurrence")
	}
	other := OccKey("s1", "2026-12-18", "shutdown")
	_ = SetOverride(ctx, r.st, OvSkip, other, "suppressed by outage handling", "scheduler")
	if err := s.Unskip(ctx, other, "phone"); err == nil {
		t.Fatal("lifted an outage suppression")
	}
}

func waitWithClock(r *rig, id string, start time.Time, setNow func(time.Time)) *Job {
	stop := make(chan struct{})
	go func() {
		at := start
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				at = at.Add(time.Second)
				setNow(at)
			}
		}
	}()
	defer close(stop)
	return r.waitJob(id, JobCompleted, JobFailed, JobBlocked)
}

func TestWakeSetResetAndEarlyFire(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 21, 0, 0, 0, perth)
	r, s, setNow := schedRig(t, now)
	ctx := context.Background()
	downKey := OccKey("s1", "2026-12-17", "shutdown")
	upKey := OccKey("s1", "2026-12-17", "startup")

	// Reject invalid wake times: before shutdown, in the past, or >12h off.
	for name, at := range map[string]time.Time{
		"in past":         now.Add(-time.Hour),
		"before shutdown": time.Date(2026, 12, 17, 22, 30, 0, 0, perth),
		"too far later":   time.Date(2026, 12, 18, 20, 0, 0, 0, perth),
	} {
		if _, err := s.SetWake(ctx, upKey, at, "phone"); !errors.Is(err, ErrStepState) {
			t.Fatalf("%s accepted: %v", name, err)
		}
	}
	if _, err := s.WakeNow(ctx, upKey, "phone"); !errors.Is(err, ErrStepState) {
		t.Fatalf("WakeNow accepted while awake: %v", err)
	}

	// Move tonight's wake earlier (05:30 instead of 07:00) before shutdown runs.
	earlyWake := time.Date(2026, 12, 18, 5, 30, 0, 0, perth)
	got, err := s.SetWake(ctx, upKey, earlyWake, "phone")
	if err != nil || !got.Equal(earlyWake) {
		t.Fatalf("SetWake early: %v %v", got, err)
	}
	// Resetting back to planned works before shutdown.
	if err := s.ResetWake(ctx, upKey, "phone"); err != nil {
		t.Fatal(err)
	}
	if _, ok := WakeOverride(ctx, r.st, upKey); ok {
		t.Fatal("wake override still present after reset")
	}
	// Move wake earlier again and let shutdown run at 23:00.
	if _, err := s.SetWake(ctx, upKey, earlyWake, "phone"); err != nil {
		t.Fatal(err)
	}
	setNow(time.Date(2026, 12, 17, 22, 35, 0, 0, perth))
	s.Tick(ctx)
	down, _ := JobByOccurrence(ctx, r.st, downKey)
	if down == nil {
		t.Fatal("shutdown job not created")
	}
	setNow(time.Date(2026, 12, 17, 23, 0, 0, 0, perth))
	r.ex.Poke(down.ID)
	r.waitJob(down.ID, JobCompleted)

	// While asleep: nothing fires at 05:29, startup fires at 05:30 (not 07:00).
	setNow(time.Date(2026, 12, 18, 5, 29, 0, 0, perth))
	s.Tick(ctx)
	if j, _ := JobByOccurrence(ctx, r.st, upKey); j != nil {
		t.Fatal("startup fired before overridden wake time")
	}
	setNow(earlyWake)
	s.Tick(ctx)
	up, _ := JobByOccurrence(ctx, r.st, upKey)
	if up == nil {
		t.Fatal("startup did not start at early wake")
	}
	waitWithClock(r, up.ID, earlyWake, setNow)
	// Original 07:00 wake must not create a duplicate job, and further wake edits are refused.
	setNow(time.Date(2026, 12, 18, 7, 0, 0, 0, perth))
	s.Tick(ctx)
	if _, err := s.SetWake(ctx, upKey, time.Date(2026, 12, 18, 8, 0, 0, 0, perth), "phone"); !errors.Is(err, ErrStepState) {
		t.Fatalf("SetWake accepted after startup completed: %v", err)
	}
}

func TestWakeNowHonoursOutageAndArming(t *testing.T) {
	perth, _ := time.LoadLocation("Australia/Perth")
	now := time.Date(2026, 12, 17, 22, 35, 0, 0, perth)
	r, s, setNow := schedRig(t, now)
	ctx := context.Background()
	downKey := OccKey("s1", "2026-12-17", "shutdown")
	upKey := OccKey("s1", "2026-12-17", "startup")

	s.Tick(ctx)
	down, _ := JobByOccurrence(ctx, r.st, downKey)
	if down == nil {
		t.Fatal("shutdown job not created")
	}
	setNow(time.Date(2026, 12, 17, 23, 0, 0, 0, perth))
	r.ex.Poke(down.ID)
	r.waitJob(down.ID, JobCompleted)

	// Outage handling active must block WakeNow.
	setNow(time.Date(2026, 12, 18, 4, 30, 0, 0, perth))
	suppressed := true
	s.Suppressed = func([]string) bool { return suppressed }
	if _, err := s.WakeNow(ctx, upKey, "phone"); !errors.Is(err, ErrStepState) {
		t.Fatalf("WakeNow allowed during outage: %v", err)
	}
	if j, _ := JobByOccurrence(ctx, r.st, upKey); j != nil {
		t.Fatal("startup job created while outage suppressed")
	}
	suppressed = false

	// Disarmed master switch must block WakeNow for a live shutdown.
	r.armed = false
	if _, err := s.WakeNow(ctx, upKey, "phone"); !errors.Is(err, ErrStepState) {
		t.Fatalf("WakeNow allowed while disarmed: %v", err)
	}
	r.armed = true

	// Normal WakeNow succeeds immediately and prevents a second wake.
	j, err := s.WakeNow(ctx, upKey, "phone")
	if err != nil || j == nil {
		t.Fatalf("WakeNow failed: %v %v", j, err)
	}
	waitWithClock(r, j.ID, time.Date(2026, 12, 18, 4, 30, 0, 0, perth), setNow)
	if _, err := s.WakeNow(ctx, upKey, "phone"); !errors.Is(err, ErrStepState) {
		t.Fatalf("duplicate WakeNow accepted: %v", err)
	}
}
