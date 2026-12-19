// SPDX-License-Identifier: Apache-2.0
package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
)

func TestMain(m *testing.M) {
	latestURL = "" // never reach GitHub from tests
	os.Exit(m.Run())
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		latest, current string
		want            bool
	}{
		{"v0.4.3", "v0.4.2", true}, {"v0.10.0", "v0.9.9", true}, {"v1.0.0", "v0.99.0", true},
		{"v0.4.2", "v0.4.2", false}, {"v0.4.1", "v0.4.2", false}, {"v0.4.3", "dev", false}, {"latest", "v0.4.2", false}, {"", "v0.4.2", false},
	} {
		if newer(c.latest, c.current) != c.want {
			t.Errorf("newer(%q,%q) != %v", c.latest, c.current, c.want)
		}
	}
}

func updateRig(t *testing.T) (*App, string) {
	b := rig(t, false)
	dir := t.TempDir()
	t.Setenv("RUNTIME_DIRECTORY", dir)
	old := updaterStatus
	updaterStatus = filepath.Join(t.TempDir(), "status")
	t.Cleanup(func() { updaterStatus = old })
	b.a.version = "v0.4.2"
	b.a.latest.Store("v0.4.3")
	return b.a, filepath.Join(dir, "update-request")
}

func requested(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func TestAutoUpdateRequestsNewerReleaseWhenIdle(t *testing.T) {
	a, req := updateRig(t)
	a.autoUpdate(context.Background())
	if got := requested(t, req); got != "v0.4.3\n" {
		t.Fatalf("request = %q", got)
	}
}

func TestAutoUpdateWaitsForJobsAndSkipsFailedRelease(t *testing.T) {
	ctx := context.Background()
	a, req := updateRig(t)
	now := time.Now().UTC()
	j := &engine.Job{ID: "job_busy", Kind: "startup", State: engine.JobBlocked, Priority: engine.PrioScheduled, CreatedAt: now, UpdatedAt: now,
		Steps: []engine.Step{{JobID: "job_busy", Idx: 0, SystemID: "nas", Action: engine.ActStart, State: engine.StepBlocked, MaxAttempts: 1}}}
	if err := engine.InsertJob(ctx, a.st, j); err != nil {
		t.Fatal(err)
	}
	a.autoUpdate(ctx)
	if requested(t, req) != "" {
		t.Fatal("automatic update while a job is active")
	}
	// A blocked job has nothing in flight: a manual update is allowed.
	if err := a.updateBlocker(ctx, false); err != nil {
		t.Fatal(err)
	}
	j.Steps[0].State = engine.StepIssued
	if err := engine.SaveStep(ctx, a.st, j.Steps[0]); err != nil {
		t.Fatal(err)
	}
	if a.updateBlocker(ctx, false) == nil {
		t.Fatal("manual update allowed with a power command in flight")
	}
	if err := engine.SetJobState(ctx, a.st, j.ID, engine.JobCompleted, "done", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(updaterStatus, []byte("v0.4.3 failed installer upgrade failed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.autoUpdate(ctx)
	if requested(t, req) != "" {
		t.Fatal("failed release retried automatically")
	}
	if info := a.updateInfo(); info["last_state"] != "failed" || info["available"] != true {
		t.Fatalf("info = %v", info)
	}
}

func TestUpdateNeedsInstallerAndReleaseTag(t *testing.T) {
	a, _ := updateRig(t)
	if a.requestUpdate("v0.4.3; rm -rf /") == nil {
		t.Fatal("invalid tag accepted")
	}
	t.Setenv("RUNTIME_DIRECTORY", "")
	if a.requestUpdate("v0.4.3") == nil {
		t.Fatal("request accepted without the installer's updater")
	}
	a.version = "dev"
	a.autoUpdate(context.Background()) // must not panic or write anywhere
}

func TestInstallRequiresFreshNewerRelease(t *testing.T) {
	oldStatus := updaterStatus
	updaterStatus = filepath.Join(t.TempDir(), "status")
	t.Cleanup(func() { updaterStatus = oldStatus })
	// The demo fixture has no background release checks.
	fixture := rig(t, true).a
	for _, tc := range []struct {
		response string
		install  bool
	}{
		{"", false},
		{"dev", false},
		{"v0.4.1", false},
		{"v0.4.2", false},
		{"v0.4.4", true},
	} {
		t.Run("feed-"+tc.response, func(t *testing.T) {
			feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.response == "" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.Write([]byte(`{"tag_name":"` + tc.response + `"}`))
			}))
			t.Cleanup(feed.Close)
			latestURL = feed.URL
			t.Cleanup(func() { latestURL = "" })
			a := &App{st: fixture.st, bus: fixture.bus, cfg: fixture.cfg, version: "v0.4.2"}
			a.latest.Store("v0.4.3")
			t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
			req := httptest.NewRequest("POST", "/", strings.NewReader(`{"action":"install"}`))
			_, err := a.update(req, user{})
			if (err == nil) != tc.install {
				t.Fatalf("install = %v, error = %v", tc.install, err)
			}
			want := ""
			if tc.install {
				want = tc.response + "\n"
			}
			if got := requested(t, requestPath()); got != want {
				t.Fatalf("request = %q, want %q", got, want)
			}
		})
	}
}

func TestUpdateDoesNotReplacePendingRequest(t *testing.T) {
	a, path := updateRig(t)
	if err := a.requestUpdate("v0.4.3"); err != nil {
		t.Fatal(err)
	}
	if a.requestUpdate("v0.4.4") == nil || requested(t, path) != "v0.4.3\n" {
		t.Fatal("replaced pending request")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(updaterStatus, []byte("v0.4.3 running installing\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if a.requestUpdate("v0.4.4") == nil || requested(t, path) != "" {
		t.Fatal("queued a second upgrade while installing")
	}
}
