// SPDX-License-Identifier: Apache-2.0
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/adapters/builtin"
	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/adapters/wol"
	"github.com/palermostest25/RackPilot/internal/climate"
	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/fleet"
	"github.com/palermostest25/RackPilot/internal/insights"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/power"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/settings"
	"github.com/palermostest25/RackPilot/internal/store"
	"github.com/palermostest25/RackPilot/internal/thermal"
)

type Options struct {
	Demo                       bool
	Version, Origin, Artifacts string
	DirectCert                 []byte
}
type App struct {
	enrollmentURL             func() string
	st                        *store.Store
	vault                     *secrets.Vault
	cfg                       *settings.Service
	bus                       *events.Bus
	ex                        *engine.Executor
	sc                        *engine.Scheduler
	power                     *power.Service
	insights                  *insights.Service
	climate                   *climate.Service
	mux                       *http.ServeMux
	demo                      bool
	world                     *sim.World
	demoCSRF, version, origin string
	limit                     limit
	changes                   sync.Mutex
	backupSlot                chan struct{}
	wg                        sync.WaitGroup
	cancel                    context.CancelFunc
	latest                    atomic.Value
	stopped                   atomic.Bool
	directCert                []byte
	pairs                     pairLimit
}

func New(parent context.Context, st *store.Store, v *secrets.Vault, opt Options) (*App, error) {
	cfg, err := settings.New(parent, st)
	if err != nil {
		return nil, err
	}
	a := &App{st: st, vault: v, cfg: cfg, bus: events.New(st), demo: opt.Demo, demoCSRF: token(), version: opt.Version, origin: opt.Origin, mux: http.NewServeMux(), backupSlot: make(chan struct{}, 1), directCert: opt.DirectCert}
	reg := adapters.NewRegistry()
	if opt.Demo {
		a.world = sim.NewWorld()
		sim.Register(reg, a.world)
		if err := a.seed(parent); err != nil {
			return nil, err
		}
	} else {
		builtin.Register(reg)
	}
	fl := fleet.New(st, v, a.bus, cfg, reg, opt.Demo, opt.Artifacts)
	fl.DirectTLS(opt.Origin, opt.DirectCert)
	a.enrollmentURL = fl.ControllerURL
	fl.Register(a.mux)
	if !opt.Demo {
		reg.Register(wol.Adapter{Relay: fl.Relay})
	}
	ex := engine.NewExecutor(st, a.bus, reg, &engine.Observer{Reg: reg, Secret: v.Get, Timeout: 8 * time.Second})
	a.ex = ex
	ex.Armed = func() bool { return !a.stopped.Load() && cfg.Bool("automation.armed") }
	ex.Cfg = func() engine.Config {
		c := engine.Config{PollInterval: cfg.Duration("automation.verify_poll_sec", time.Second), EvidenceMaxAge: cfg.Duration("automation.evidence_max_age_sec", time.Second), ReadinessTimeout: cfg.Duration("automation.startup_readiness_sec", time.Second), SilentAfterAck: 30 * time.Second, StartFallbackAfter: 180 * time.Second, RecoverBlockedGuests: cfg.Bool("automation.recover_blocked_guests"), IndependentHosts: cfg.Bool("automation.independent_host_start"), GuestBootGrace: cfg.Duration("automation.guest_boot_grace_sec", time.Second), MaxParallel: cfg.Int("automation.max_parallel"), ContinueIndependent: cfg.Bool("automation.continue_independent"), HostTaskWait: cfg.Duration("automation.host_task_wait_min", time.Minute), IdleNAS: cfg.Bool("automation.idle_nas_shutdown")}
		if a.demo {
			c.PollInterval = 250 * time.Millisecond
		}
		return c
	}
	a.power = power.New(st, v, a.bus, cfg, ex, opt.Demo)
	ex.Outlets = a.power
	ex.MainsOK = a.power.MainsOK
	a.power.Register(a.mux)
	a.sc = &engine.Scheduler{St: st, Bus: a.bus, Ex: ex, Loc: cfg.Location, Now: time.Now, CatchUp: func() time.Duration { return cfg.Duration("scheduler.catch_up_min", time.Minute) }}
	a.sc.Suppressed = func(ids []string) bool {
		inv, e := engine.LoadInventory(parent, st)
		if e != nil {
			return true
		}
		for _, id := range ids {
			if s, ok := inv.Systems[id]; !ok || s.DomainID != "" && a.power.Suppressed(s.DomainID) {
				return true
			}
		}
		return false
	}
	ex.Suppressed = a.sc.Suppressed
	ex.Guests = fl.SyncGuests
	a.sc.CheckLead = func() time.Duration { return cfg.Duration("scheduler.check_min", time.Minute) }
	ex.WarningDelivered = func(ctx context.Context, id string) bool {
		var ok bool
		return st.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM deliveries WHERE event='schedule.warning' AND dedupe_key=? AND state='sent')", id).Scan(&ok) == nil && ok
	}
	a.insights = insights.New(st, v, a.bus, cfg, a.sc, opt.Demo)
	a.insights.Register(a.mux)
	a.climate = climate.New(st, v, a.bus, ex.Armed, opt.Demo)
	a.climate.Loc = cfg.Location
	if opt.Demo {
		if err := a.climate.SeedDemo(parent); err != nil {
			return nil, err
		}
	}
	th := thermal.New(parent, st, v, opt.Demo)
	th.Register(a.mux)
	a.registerMobile()
	ctx, cancel := context.WithCancel(parent)
	a.cancel = cancel
	if err = ex.Start(ctx, a.sc.CatchUp()); err != nil {
		cancel()
		ex.Stop()
		ex.Wait()
		return nil, err
	}
	for _, fn := range []func(context.Context){a.power.Run, a.insights.Run, a.climate.Run, th.Run, a.sc.Run, a.observe, a.maintenance} {
		a.wg.Go(func() { fn(ctx) })
	}
	a.audit("controller.started", "controller", "Controller started and journal checked")
	return a, nil
}
func (a *App) Close() { a.cancel(); a.wg.Wait(); a.ex.Stop(); a.ex.Wait() }
func (a *App) audit(category, actor, message string) {
	a.bus.Emit(context.Background(), events.Event{Severity: model.SevNotice, Category: category, Actor: actor, Message: message})
}
func (a *App) observe(ctx context.Context) {
	for ctx.Err() == nil {
		inv, err := engine.LoadInventory(ctx, a.st)
		if err == nil {
			slots := make(chan struct{}, a.cfg.Int("automation.max_parallel"))
			var wg sync.WaitGroup
			for _, s := range inv.Systems {
				if ctx.Err() != nil {
					break
				}
				slots <- struct{}{}
				wg.Go(func() { defer func() { <-slots }(); a.ex.Obs.Observe(ctx, inv, s) })
			}
			wg.Wait()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(a.cfg.Duration("telemetry.inventory_poll_sec", time.Second)):
		}
	}
}
func (a *App) maintenance(ctx context.Context) {
	if a.demo {
		return
	}
	var checked time.Time
	// No automatic install in the first ten minutes after start: a freshly
	// booted controller first observes the rack and resumes any job.
	started := time.Now()
	for ctx.Err() == nil {
		now := time.Now()
		for _, query := range []string{"DELETE FROM sessions WHERE expires_at<unixepoch()", "DELETE FROM action_tokens WHERE expires_at<unixepoch()-86400", "DELETE FROM enroll_tokens WHERE expires_at<unixepoch()-86400"} {
			a.st.DB.ExecContext(ctx, query)
		}
		events.Prune(ctx, a.st, now.AddDate(0, 0, -a.cfg.Int("retention.audit_days")))
		engine.PruneJobs(ctx, a.st, now.AddDate(0, 0, -a.cfg.Int("retention.jobs_days")))
		engine.PruneNotes(ctx, a.st, now.AddDate(0, 0, -30))
		if a.cfg.Bool("backup.auto_enabled") {
			if err := a.snapshot(ctx, now); err != nil && ctx.Err() == nil {
				a.audit("backup.failed", "controller", "Local snapshot failed. Check free space and permissions.")
			}
		}
		if (a.cfg.Bool("updates.check") || a.cfg.Bool("updates.auto")) && time.Since(checked) > 24*time.Hour {
			checked = now
			a.checkUpdate(ctx)
		}
		if a.cfg.Bool("updates.auto") && time.Since(started) >= 10*time.Minute {
			a.autoUpdate(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

// latestURL is the release feed; tests blank it so they never reach GitHub.
var latestURL = "https://api.github.com/repos/palermostest25/RackPilot/releases/latest"

func (a *App) checkUpdate(ctx context.Context) string {
	if latestURL == "" {
		return ""
	}
	tag := fetchRelease(ctx)
	a.latest.Store(tag)
	return tag
}

func fetchRelease(ctx context.Context) string {
	req, err := http.NewRequestWithContext(ctx, "GET", latestURL, nil)
	if err != nil {
		return ""
	}
	res, err := (&http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	var release struct {
		Tag string `json:"tag_name"`
	}
	if res.StatusCode == 200 && json.NewDecoder(res.Body).Decode(&release) == nil {
		if _, ok := semver(release.Tag); ok {
			return release.Tag
		}
	}
	return ""
}

// Retention owns only files generated by snapshot, never operator-named copies.
var snapshotName = regexp.MustCompile(`^snapshot-[0-9]{10}\.db$`)

func (a *App) snapshot(ctx context.Context, now time.Time) error {
	dir := filepath.Join(a.st.Dir, "backups")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var paths []string
	// ReadDir returns sorted names and treats the data path literally.
	for _, entry := range entries {
		if entry.Type().IsRegular() && snapshotName.MatchString(entry.Name()) {
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}
	}
	if len(paths) > 0 {
		info, e := os.Stat(paths[len(paths)-1])
		if e != nil {
			return e
		}
		if now.Sub(info.ModTime()) < a.cfg.Duration("backup.interval_hours", time.Hour) {
			return nil
		}
	}
	dst := filepath.Join(dir, fmt.Sprintf("snapshot-%d.db", now.Unix()))
	if err = a.st.Backup(ctx, dst+".tmp"); err != nil {
		return err
	}
	if err = os.Rename(dst+".tmp", dst); err != nil {
		return err
	}
	// Persist the replacement before removing any previous recovery point.
	if err = store.SyncDir(dir); err != nil {
		return err
	}
	for len(paths) >= a.cfg.Int("backup.keep") {
		if len(paths) == 0 {
			return errors.New("invalid retention")
		}
		if err = os.Remove(paths[0]); err != nil {
			return err
		}
		paths = paths[1:]
	}
	return nil
}
func (a *App) seed(ctx context.Context) error {
	put := func(kind, id string, x any) error { return a.st.Put(ctx, kind, id, x) }
	if e := put("site", "studio", model.Site{ID: "studio", Name: "Studio", Timezone: "Australia/Perth"}); e != nil {
		return e
	}
	if e := put("nut_source", "demo", model.NUTSource{ID: "demo", Name: "Studio UPS", Host: "ups.example.invalid", Port: 3493, UPS: []string{"rack"}, SiteID: "studio", AlwaysOn: true, PollSec: 5}); e != nil {
		return e
	}
	if e := put("domain", "rack", model.Domain{ID: "rack", Name: "Main rack", SiteID: "studio", UPS: []model.UPSRef{{SourceID: "demo", UPS: "rack"}}, Policy: model.DefaultOutagePolicy(), PolicyOwner: "coexist"}); e != nil {
		return e
	}
	for _, s := range []model.System{
		{ID: "node", Name: "Compute 01", Kind: model.KindProxmoxNode, WattsOn: 125, WattsStandby: 6},
		{ID: "archive", Name: "Archive", Kind: model.KindTrueNAS, WattsOn: 64, WattsStandby: 4},
		{ID: "media", Name: "Media server", Kind: model.KindGuest, ParentID: "node", GuestType: "qemu", VMID: 201, DependsOn: []string{"archive"}},
		{ID: "worker", Name: "Build runner", Kind: model.KindGuest, ParentID: "node", GuestType: "lxc", VMID: 202},
		{ID: "control", Name: "Controller", Kind: model.KindPiKVM, AlwaysOn: true, ControlPlane: true, WattsOn: 5},
	} {
		s.SiteID = "studio"
		s.DomainID = "rack"
		s.WattsSource = "manual"
		s.Defaults()
		t := model.MRedfish
		if s.Kind == model.KindGuest {
			t = model.MProxmoxGuest
		}
		s.Methods = []model.Method{{Type: t, Roles: []string{"observe", "shutdown", "start"}, Commissioned: true}}
		if e := put("system", s.ID, s); e != nil {
			return e
		}
		a.world.Add(s.ID, &sim.Device{Parent: s.ParentID, ShutdownDelay: time.Second, StartDelay: time.Second})
	}
	now := time.Now().UTC()
	return put("schedule", "night", model.Schedule{ID: "night", ActiveSince: &now, Name: "Overnight pause", Enabled: true, StartEnabled: true, ShutdownAt: "23:00", StartAt: "07:00", WarningMin: 30, Days: [7]bool{true, true, true, true, true, true, true}, Targets: model.Targets{Systems: []string{"node", "archive"}}})
}
