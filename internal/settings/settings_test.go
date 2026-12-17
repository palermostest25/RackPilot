// SPDX-License-Identifier: Apache-2.0
package settings

import (
	"context"
	"testing"

	"github.com/palermostest25/RackPilot/internal/store"
)

func open(t *testing.T) (*store.Store, *Service) {
	t.Helper()
	dir := t.TempDir()
	if _, err := store.InitDataDir(dir); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), dir, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, err := New(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	return st, s
}

func TestSafeDefaults(t *testing.T) {
	_, s := open(t)
	if s.Bool("automation.armed") {
		t.Fatal("automation must default to monitor mode")
	}
	if !byKey["automation.armed"].Dangerous {
		t.Fatal("arming must be marked dangerous")
	}
	seen := map[string]bool{}
	for _, d := range Defs {
		if seen[d.Key] {
			t.Fatalf("duplicate key %s", d.Key)
		}
		seen[d.Key] = true
		if d.Label == "" || d.Help == "" || d.Section == "" {
			t.Errorf("%s lacks label/help/section", d.Key)
		}
		if _, err := Coerce(&d, d.Default); err != nil {
			t.Errorf("%s default invalid: %v", d.Key, err)
		}
	}
}

func TestUpdateValidatesAndPersists(t *testing.T) {
	st, s := open(t)
	ctx := context.Background()
	for _, bad := range []map[string]any{
		{"nope.unknown": 1},
		{"general.timezone": "Mars/Olympus"},
		{"auth.reauth_min": 0.0},
		{"auth.reauth_min": "five"},
		{"general.base_url": "javascript:alert(1)"},
	} {
		if _, err := s.Update(ctx, bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	keys, err := s.Update(ctx, map[string]any{"general.timezone": "Europe/London", "auth.reauth_min": 10.0})
	if err != nil || len(keys) != 2 {
		t.Fatal(keys, err)
	}
	again, err := New(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if again.String("general.timezone") != "Europe/London" || again.Int("auth.reauth_min") != 10 || again.Location().String() != "Europe/London" {
		t.Fatal("settings not persisted", again.All())
	}
	// A partial batch with one bad value changes nothing.
	if _, err := s.Update(ctx, map[string]any{"general.timezone": "UTC", "auth.reauth_min": -1.0}); err == nil {
		t.Fatal("bad batch accepted")
	}
	if s.String("general.timezone") != "Europe/London" {
		t.Fatal("partial update applied")
	}
}
