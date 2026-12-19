// SPDX-License-Identifier: Apache-2.0
package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/store"
)

// Self-update. RackPilot never replaces itself: the service is unprivileged
// and its program directory is read-only. It writes the wanted release tag to
// its systemd runtime directory, and the root rackpilot-update.path unit that
// install.sh sets up downloads, verifies and installs that release with the
// normal upgrade (cold data snapshot, readiness check, automatic rollback).

var releaseTag = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)$`)

// updaterStatus is written by packaging/update.sh: "<tag> <state> <message>".
var updaterStatus = "/run/rackpilot-updater/status"

func semver(tag string) ([3]int, bool) {
	var v [3]int
	m := releaseTag.FindStringSubmatch(tag)
	if m == nil || len(tag) > 32 {
		return v, false
	}
	for i := range v {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

// newer reports whether latest is a later release than current. Development
// builds have no release version and are never updated automatically.
func newer(latest, current string) bool {
	l, ok1 := semver(latest)
	c, ok2 := semver(current)
	if !ok1 || !ok2 {
		return false
	}
	for i := range l {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}

func runtimeDir() string {
	d, _, _ := strings.Cut(os.Getenv("RUNTIME_DIRECTORY"), ":")
	return d
}

func requestPath() string {
	if d := runtimeDir(); d != "" {
		return filepath.Join(d, "update-request")
	}
	return ""
}

func (a *App) latestTag() string {
	s, _ := a.latest.Load().(string)
	return s
}

// lastUpdate returns the updater's last reported tag, state and message.
func lastUpdate() (tag, state, msg string) {
	b, err := os.ReadFile(updaterStatus)
	if err != nil {
		return "", "", ""
	}
	f := strings.SplitN(strings.TrimSpace(string(b)), " ", 3)
	for len(f) < 3 {
		f = append(f, "")
	}
	return f[0], f[1], f[2]
}

func (a *App) updateInfo() object {
	latest := a.latestTag()
	tag, state, msg := lastUpdate()
	o := object{"version": a.version, "latest": latest, "available": newer(latest, a.version) || latest != "" && semverless(a.version),
		"auto": a.cfg.Bool("updates.auto"), "updater": requestPath() != "", "last_tag": tag, "last_state": state, "last_message": msg}
	if p := requestPath(); p != "" {
		_, err := os.Stat(p)
		o["requested"] = err == nil
	}
	return o
}

func semverless(v string) bool { _, ok := semver(v); return !ok }

// updateBlocker refuses while a power command is in flight or outage
// protection owns a job. A restart is otherwise safe: the executor resumes
// durable jobs and never re-sends a request whose outcome is unknown.
// Automatic updates (idle) wait until no live job is active at all.
func (a *App) updateBlocker(ctx context.Context, idle bool) error {
	q, msg := `SELECT EXISTS(SELECT 1 FROM jobs j WHERE j.dry_run=0 AND j.state IN ('pending','running','blocked') AND
 (j.priority>=? OR EXISTS(SELECT 1 FROM job_steps s WHERE s.job_id=j.id AND s.state IN ('issuing','issued','manual'))))`,
		"a power command is in flight or outage protection is active; update when it finishes"
	args := []any{engine.PrioOutage}
	if idle {
		q, msg, args = `SELECT EXISTS(SELECT 1 FROM jobs WHERE dry_run=0 AND state IN ('pending','running','blocked'))`, "a job is active", nil
	}
	var busy bool
	if err := a.st.DB.QueryRowContext(ctx, q, args...).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return errors.New(msg)
	}
	return nil
}

func (a *App) requestUpdate(tag string) error {
	if _, ok := semver(tag); !ok {
		return errors.New("no valid release to install")
	}
	p := requestPath()
	if p == "" {
		return errors.New("updates are installed by the Linux/PiKVM installer; with Docker, pull the new image")
	}
	if _, state, _ := lastUpdate(); state == "running" {
		return errors.New("an update is already running")
	}
	// Manual and automatic requests can race. Publish a complete tag once.
	return store.CreateFileAtomic(p, []byte(tag+"\n"), 0o644)
}

func (a *App) update(r *http.Request, u user) (any, error) {
	var x struct{ Action string }
	if err := decode(r, &x); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	switch x.Action {
	case "check":
		if a.checkUpdate(ctx) == "" {
			return nil, errors.New("could not reach GitHub to check for a release")
		}
		return a.updateInfo(), nil
	case "install":
		if a.demo {
			return nil, errors.New("demo isolation")
		}
		latest := a.checkUpdate(ctx)
		if latest == "" {
			return nil, errors.New("could not reach GitHub to find the latest release")
		}
		if latest == a.version {
			return nil, errors.New("already running " + latest)
		}
		if !semverless(a.version) && !newer(latest, a.version) {
			return nil, errors.New("release is not newer than the installed version")
		}
		if err := a.updateBlocker(ctx, false); err != nil {
			return nil, err
		}
		if err := a.requestUpdate(latest); err != nil {
			return nil, err
		}
		a.audit("update.requested", u.Username, "Requested update to "+latest)
		return a.updateInfo(), nil
	}
	return nil, errors.New("invalid update action")
}

// autoUpdate installs a newer release once, while nothing is running. A
// release that already failed to install is not retried automatically.
func (a *App) autoUpdate(ctx context.Context) {
	latest := a.latestTag()
	if a.demo || !newer(latest, a.version) || requestPath() == "" {
		return
	}
	if tag, state, _ := lastUpdate(); tag == latest && state == "failed" {
		return
	}
	if _, err := os.Stat(requestPath()); err == nil {
		return
	}
	if a.updateBlocker(ctx, true) != nil {
		return
	}
	if err := a.requestUpdate(latest); err == nil {
		a.audit("update.requested", "controller", "Automatic update to "+latest)
	}
}
