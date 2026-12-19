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
