// SPDX-License-Identifier: Apache-2.0

// Package climate manages standalone rack cooling appliances (such as a Coolzy
// portable air cooler on a TP-Link Tapo smart plug) driven by a local rack air
// temperature sensor.
//
// Climate devices are completely separate from rack power outlets: they live
// in their own store kinds, are never part of shutdown/startup plans, and
// internal/engine never imports this package.
package climate

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/tapo"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/store"
)

const (
	// Schema is the versioned JSON schema for GET /api/v1/climate.
	Schema = "rackpilot.climate/v1"

	DefaultOnAboveC      = 32.0
	DefaultOffAtOrBelowC = 30.0
	DefaultMinOnSec      = 4 * 3600 // 4 hours
	DefaultMinOffSec     = 10 * 60  // 10 minutes compressor cooldown
	DefaultManualPause   = 4 * 3600 // 4 hours pause after manual off
	DefaultLowDrawW      = 10.0     // warn when plug is on but drawing < 10 W
	DefaultLowDrawMin    = 3        // for 3 minutes

	MinRunSec = 1800  // 30 minutes minimum timed run
	MaxRunSec = 86400 // 24 hours maximum timed run

	pollInterval = 20 * time.Second
)

// RulePatch updates only the four user-configurable cooling rule fields.
type RulePatch struct {
	OnAboveC      *float64 `json:"on_above_c"`
	OffAtOrBelowC *float64 `json:"off_at_or_below_c"`
	MinOnSec      *int     `json:"min_on_sec"`
	AutoArmed     *bool    `json:"auto_armed"`
}

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

// Device is the persisted configuration of one cooler.
type Device struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Host           string  `json:"host"`
	DeviceID       string  `json:"device_id"`
	Model          string  `json:"model"`
	Nickname       string  `json:"nickname,omitempty"`
	TempURL        string  `json:"temp_url"`
	OnAboveC       float64 `json:"on_above_c"`
	OffAtOrBelowC  float64 `json:"off_at_or_below_c"`
	MinOnSec       int     `json:"min_on_sec"`
	MinOffSec      int     `json:"min_off_sec"`
	ManualPauseSec int     `json:"manual_pause_sec"`
	TempStaleSec   int     `json:"temp_stale_sec"`
	LowDrawW       float64 `json:"low_draw_w"`
	LowDrawMin     int     `json:"low_draw_min"`
	AutoArmed      bool    `json:"auto_armed"`
}

// SecretID is the vault key for this cooler's Tapo credentials.
func (d Device) SecretID() string { return "climate:" + d.ID }

// Defaults fills zero values with safe defaults.
func (d *Device) Defaults() {
	if d.TempURL == "" {
		d.TempURL = DefaultTempURL
	}
	if d.OnAboveC == 0 {
		d.OnAboveC = DefaultOnAboveC
	}
	if d.OffAtOrBelowC == 0 {
		d.OffAtOrBelowC = DefaultOffAtOrBelowC
	}
	if d.MinOnSec == 0 {
		d.MinOnSec = DefaultMinOnSec
	}
	if d.MinOffSec == 0 {
		d.MinOffSec = DefaultMinOffSec
	}
	if d.ManualPauseSec == 0 {
		d.ManualPauseSec = DefaultManualPause
	}
	if d.TempStaleSec == 0 {
		d.TempStaleSec = DefaultTempStaleSec
	}
	if d.LowDrawW == 0 {
		d.LowDrawW = DefaultLowDrawW
	}
	if d.LowDrawMin == 0 {
		d.LowDrawMin = DefaultLowDrawMin
	}
}

// Validate checks configuration bounds.
func (d Device) Validate(demo bool) error {
	if !slugRe.MatchString(d.ID) {
		return errors.New("device ID must be lowercase letters, digits, hyphens or underscores")
	}
	if n := strings.TrimSpace(d.Name); n == "" || len([]rune(n)) > 80 {
		return errors.New("enter a cooler name (1–80 characters)")
	}
	if !demo && strings.TrimSpace(d.Host) == "" {
		return errors.New("enter the smart plug's IP address or host")
	}
	if !demo || strings.TrimSpace(d.TempURL) != "" {
		if _, err := ValidateTempURL(d.TempURL); err != nil {
			return err
		}
	}
	if d.OnAboveC < 10 || d.OnAboveC > 60 {
		return errors.New("turn-on temperature must be between 10 and 60 °C")
	}
	if d.OffAtOrBelowC < 5 || d.OffAtOrBelowC > 55 {
		return errors.New("turn-off temperature must be between 5 and 55 °C")
	}
	if d.OnAboveC-d.OffAtOrBelowC < 0.5 {
		return errors.New("turn-off temperature must be at least 0.5 °C below turn-on temperature")
	}
	if d.MinOnSec < 0 || d.MinOnSec > 86400 {
		return errors.New("minimum run time must be between 0 and 24 hours")
	}
	if d.MinOffSec < 0 || d.MinOffSec > 7200 {
		return errors.New("compressor cooldown must be between 0 and 2 hours")
	}
	if d.ManualPauseSec < 0 || d.ManualPauseSec > 86400 {
		return errors.New("manual-off pause must be between 0 and 24 hours")
	}
	if d.TempStaleSec < 60 || d.TempStaleSec > 14400 {
		return errors.New("stale temperature timeout must be between 1 minute and 4 hours")
	}
	if d.LowDrawW < 0 || d.LowDrawW > 500 {
		return errors.New("low-draw warning threshold must be between 0 and 500 W")
	}
	if d.LowDrawMin < 1 || d.LowDrawMin > 60 {
		return errors.New("low-draw delay must be between 1 and 60 minutes")
	}
	return nil
}

// RuntimeState is persisted across controller restarts so an active 4 h run,
// compressor cooldown, or manual-off pause is never lost or reset.
type RuntimeState struct {
	ID               string     `json:"id"`
	Mode             string     `json:"mode"` // "auto", "on", "off"
	LastKnownOn      *bool      `json:"last_known_on,omitempty"`
	OnSince          *time.Time `json:"on_since,omitempty"`
	MinOnUntil       *time.Time `json:"min_on_until,omitempty"`
	RunUntil         *time.Time `json:"run_until,omitempty"`
	OffSince         *time.Time `json:"off_since,omitempty"`
	MinOffUntil      *time.Time `json:"min_off_until,omitempty"`
	AutoPausedUntil  *time.Time `json:"auto_paused_until,omitempty"`
	LowDrawSince     *time.Time `json:"low_draw_since,omitempty"`
	LowDrawAlerted   bool       `json:"low_draw_alerted,omitempty"`
	UnreachAlerted   bool       `json:"unreach_alerted,omitempty"`
	TempStaleAlerted bool       `json:"temp_stale_alerted,omitempty"`
	Metered          bool       `json:"metered,omitempty"`
	TodayWh          *float64   `json:"today_wh,omitempty"`
	MonthWh          *float64   `json:"month_wh,omitempty"`
	SampledAt        *time.Time `json:"sampled_at,omitempty"`
}

// Snapshot is the public status of one cooler, matching the rackpilot.climate/v1
// contract shared with RackLume and the RackPilot web/mobile apps.
type Snapshot struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Model            string     `json:"model"`
	On               *bool      `json:"on"`
	Mode             string     `json:"mode"`
	Reachable        bool       `json:"reachable"`
	CanControl       bool       `json:"can_control"`
	PowerW           *float64   `json:"power_w"`
	TodayWh          *float64   `json:"today_wh"`
	MonthWh          *float64   `json:"month_wh"`
	TemperatureC     *float64   `json:"temperature_c"`
	TemperatureAt    *time.Time `json:"temperature_at"`
	OnAboveC         float64    `json:"on_above_c"`
	OffAtOrBelowC    float64    `json:"off_at_or_below_c"`
	MinOnSec         int        `json:"min_on_sec"`
	OnSince          *time.Time `json:"on_since"`
	MinOnUntil       *time.Time `json:"min_on_until"`
	RunUntil         *time.Time `json:"run_until"`
	AutoPausedUntil  *time.Time `json:"auto_paused_until"`
	Reason           string     `json:"reason"`
	Health           string     `json:"health"`
	HealthReason     string     `json:"health_reason"`
	SampledAt        *time.Time `json:"sampled_at"`
	CanRunTimer      bool       `json:"can_run_timer"`
	CanConfigure     bool       `json:"can_configure"`
	AutoArmed        bool       `json:"auto_armed"`
	AutomationArmed  bool       `json:"automation_armed"`
	MinOffSec        int        `json:"min_off_sec"`
	MinOffUntil      *time.Time `json:"min_off_until"`
	ManualPauseSec   int        `json:"manual_pause_sec"`
	TempStaleSec     int        `json:"temp_stale_sec"`
	TemperatureStale bool       `json:"temperature_stale"`
	LowDrawW         float64    `json:"low_draw_w"`
	LowDrawMin       int        `json:"low_draw_min"`
	Metered          bool       `json:"metered"`
}

// ConnectResult is returned by Connect (read-only identity + energy probe).
type ConnectResult struct {
	DeviceID string   `json:"device_id"`
	Model    string   `json:"model"`
	Nickname string   `json:"nickname"`
	MAC      string   `json:"mac"`
	On       bool     `json:"on"`
	Metered  bool     `json:"metered"`
	PowerW   *float64 `json:"power_w"`
	TodayWh  *float64 `json:"today_wh"`
	MonthWh  *float64 `json:"month_wh"`
}

type plugReading struct {
	DeviceID string
	Model    string
	Nickname string
	MAC      string
	On       bool
	OnTime   int64
	Metered  bool
	PowerW   float64
	TodayWh  float64
	MonthWh  float64
}

type plugConn interface {
	read(ctx context.Context) (plugReading, error)
	set(ctx context.Context, on bool) error
	close()
}

type tapoConn struct{ c *tapo.Client }

func (t tapoConn) read(ctx context.Context) (plugReading, error) {
	info, err := t.c.Info(ctx)
	if err != nil {
		return plugReading{}, err
	}
	r := plugReading{
		DeviceID: info.DeviceID,
		Model:    info.Model,
		Nickname: info.Nickname,
		MAC:      info.MAC,
		On:       info.On,
		OnTime:   info.OnTime,
	}
	if e, err := t.c.Energy(ctx); err == nil {
		r.Metered = true
		r.PowerW = round1(e.PowerW)
		r.TodayWh = round1(e.TodayWh)
		r.MonthWh = round1(e.MonthWh)
	}
	return r, nil
}
func (t tapoConn) set(ctx context.Context, on bool) error { return t.c.Switch(ctx, on) }
func (t tapoConn) close()                                 { t.c.Close() }

// Service owns cooler polling, rule evaluation, manual commands, and config.
type Service struct {
	st    *store.Store
	vault *secrets.Vault
	bus   *events.Bus
	armed func() bool
	Loc   func() *time.Location
	demo  bool
	now   func() time.Time
	wake  chan struct{}

	// demo / test simulation hooks
	fetchTemp func(ctx context.Context, rawURL string, now time.Time) (TempReading, error)
	dialPlug  func(ctx context.Context, host, user, pass string) (plugConn, error)

	cmdMu sync.Mutex // serializes commands & polls per controller

	mu        sync.Mutex
	clients   map[string]plugConn // devID|host -> plugConn
	snapshots map[string]Snapshot
	demoOn    map[string]bool
	demoTempC float64
}

// New creates the climate service.
func New(st *store.Store, v *secrets.Vault, bus *events.Bus, armed func() bool, demo bool) *Service {
	if armed == nil {
		armed = func() bool { return false }
	}
	s := &Service{
		st:        st,
		vault:     v,
		bus:       bus,
		armed:     armed,
		Loc:       func() *time.Location { return time.UTC },
		demo:      demo,
		now:       func() time.Time { return time.Now().UTC() },
		wake:      make(chan struct{}, 1),
		fetchTemp: FetchTemp,
		dialPlug: func(ctx context.Context, host, user, pass string) (plugConn, error) {
			c, err := tapo.New(ctx, host, user, pass)
			if err != nil {
				return nil, err
			}
			return tapoConn{c}, nil
		},
		clients:   map[string]plugConn{},
		snapshots: map[string]Snapshot{},
		demoOn:    map[string]bool{"coolzy": false},
		demoTempC: 30.8,
	}
	return s
}

// SeedDemo creates a simulated Coolzy cooler for demo mode and browser tests.
func (s *Service) SeedDemo(ctx context.Context) error {
	d := Device{
		ID:             "coolzy",
		Name:           "Coolzy",
		Host:           "192.0.2.50",
		DeviceID:       "DEMO-COOLZY-01",
		Model:          "P110M",
		Nickname:       "Coolzy",
		TempURL:        "http://127.0.0.1:7659/",
		OnAboveC:       DefaultOnAboveC,
		OffAtOrBelowC:  DefaultOffAtOrBelowC,
		MinOnSec:       DefaultMinOnSec,
		MinOffSec:      DefaultMinOffSec,
		ManualPauseSec: DefaultManualPause,
		TempStaleSec:   DefaultTempStaleSec,
		LowDrawW:       DefaultLowDrawW,
		LowDrawMin:     DefaultLowDrawMin,
		AutoArmed:      false,
	}
	if err := s.st.Put(ctx, store.KindClimateDevice, d.ID, d); err != nil {
		return err
	}
	s.PollOnce(ctx)
	return nil
}

// Run polls all configured coolers until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	for ctx.Err() == nil {
		s.PollOnce(ctx)
		select {
		case <-ctx.Done():
			s.closeAll()
			return
		case <-s.wake:
		case <-time.After(pollInterval):
		}
	}
	s.closeAll()
}

func (s *Service) triggerWake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, c := range s.clients {
		c.close()
		delete(s.clients, k)
	}
}

func (s *Service) dropClient(devID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, c := range s.clients {
		if strings.HasPrefix(k, devID+"|") {
			c.close()
			delete(s.clients, k)
		}
	}
}

func (s *Service) clientFor(ctx context.Context, d Device) (plugConn, error) {
	key := d.ID + "|" + d.Host
	s.mu.Lock()
	if c := s.clients[key]; c != nil {
		s.mu.Unlock()
		return c, nil
	}
	s.mu.Unlock()

	raw, err := s.vault.Get(ctx, d.SecretID())
	if err != nil {
		return nil, errors.New("smart plug credentials missing; reconnect the plug")
	}
	user, pass, err := tapo.ParseCredentials(raw)
	if err != nil {
		return nil, err
	}
	c, err := s.dialPlug(ctx, d.Host, user, pass)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	// Close any stale host key for this device.
	for k, old := range s.clients {
		if strings.HasPrefix(k, d.ID+"|") && k != key {
			old.close()
			delete(s.clients, k)
		}
	}
	s.clients[key] = c
	s.mu.Unlock()
	return c, nil
}

func (s *Service) readPlug(ctx context.Context, d Device) (plugReading, error) {
	if s.demo {
		s.mu.Lock()
		on := s.demoOn[d.ID]
		s.mu.Unlock()
		r := plugReading{
			DeviceID: d.DeviceID,
			Model:    d.Model,
			Nickname: d.Nickname,
			MAC:      "02-00-5E-00-53-10",
			On:       on,
			Metered:  true,
			TodayWh:  850,
			MonthWh:  12400,
		}
		if on {
			r.PowerW = 212.4
			r.OnTime = 1800
		}
		return r, nil
	}
	if d.DeviceID == "" {
		return plugReading{}, errors.New("plug not connected")
	}
	c, err := s.clientFor(ctx, d)
	if err != nil {
		return plugReading{}, err
	}
	r, err := c.read(ctx)
	if err != nil {
		s.dropClient(d.ID)
		return plugReading{}, err
	}
	if r.DeviceID != d.DeviceID {
		s.dropClient(d.ID)
		return plugReading{}, tapo.ErrIdentity
	}
	return r, nil
}

func (s *Service) switchPlug(ctx context.Context, d Device, on bool) error {
	if s.demo {
		s.mu.Lock()
		s.demoOn[d.ID] = on
		s.mu.Unlock()
		return nil
	}
	c, err := s.clientFor(ctx, d)
	if err != nil {
		return err
	}
	if err := c.set(ctx, on); err != nil {
		s.dropClient(d.ID)
		return err
	}
	return nil
}

func (s *Service) readTemp(ctx context.Context, d Device, now time.Time) (TempReading, error) {
	if s.demo {
		s.mu.Lock()
		tc := s.demoTempC
		s.mu.Unlock()
		return TempReading{
			TemperatureC: &tc,
			ObservedAt:   now.Add(-2 * time.Minute),
			IntervalSec:  900,
			OK:           true,
			FetchedAt:    now,
		}, nil
	}
	return s.fetchTemp(ctx, d.TempURL, now)
}

func (s *Service) loadState(ctx context.Context, id string) RuntimeState {
	st, err := store.Get[RuntimeState](ctx, s.st, store.KindClimateState, id)
	if err != nil {
		return RuntimeState{ID: id, Mode: "auto"}
	}
	st.ID = id
	if st.Mode == "" {
		st.Mode = "auto"
	}
	return st
}

func (s *Service) saveState(ctx context.Context, st RuntimeState) {
	_ = s.st.Put(ctx, store.KindClimateState, st.ID, st)
}

func (s *Service) emit(ctx context.Context, sev model.Severity, category, actor, target, msg string) {
	if s.bus == nil {
		return
	}
	s.bus.Emit(ctx, events.Event{
		Severity: sev,
		Category: category,
		Actor:    actor,
		Target:   target,
		Message:  msg,
	})
}

// PollOnce refreshes every configured cooler, runs automatic rule evaluation,
// persists runtime state, and updates cached snapshots.
func (s *Service) PollOnce(ctx context.Context) {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	devs, err := store.List[Device](ctx, s.st, store.KindClimateDevice)
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, d := range devs {
		d.Defaults()
		seen[d.ID] = true
		snap := s.pollDevice(ctx, d)
		s.mu.Lock()
		s.snapshots[d.ID] = snap
		s.mu.Unlock()
	}
	s.mu.Lock()
	for id := range s.snapshots {
		if !seen[id] {
			delete(s.snapshots, id)
		}
	}
	s.mu.Unlock()
}

func (s *Service) pollDevice(ctx context.Context, d Device) Snapshot {
	now := s.now().UTC()
	st := s.loadState(ctx, d.ID)
	autoArmed := s.armed()

	// Always read the temperature sensor (even if plug fails, UI still sees rack temp).
	temp, tempErr := s.readTemp(ctx, d, now)
	if tempErr != nil && temp.Error == "" {
		temp.Error = secrets.RedactString(tempErr.Error())
	}

	// Read real plug state first. Never guess state if unreachable.
	pr, plugErr := s.readPlug(ctx, d)
	if plugErr != nil {
		errMsg := secrets.RedactString(plugErr.Error())
		if !st.UnreachAlerted {
			st.UnreachAlerted = true
			s.emit(ctx, model.SevWarning, "climate.fault", "climate", d.ID,
				fmt.Sprintf("%s smart plug is unreachable: %s", d.Name, errMsg))
		}
		s.saveState(ctx, st)
		return buildUnreachableSnapshot(d, st, temp, autoArmed, now, errMsg)
	}
	st.UnreachAlerted = false
	sampled := now
	st.SampledAt = &sampled
	if pr.Metered {
		st.Metered = true
		tw, mw := pr.TodayWh, pr.MonthWh
		st.TodayWh = &tw
		st.MonthWh = &mw
	}

	reconcilePlug(d, &st, pr, now)

	timedExpired := pr.On && st.RunUntil != nil && !now.Before(*st.RunUntil)
	wantSwitch, reason, health, healthReason := Evaluate(d, &st, pr, temp, autoArmed, now, s.location())

	// Emit fault notifications once per episode.
	if st.LowDrawSince != nil && d.LowDrawW > 0 && now.Sub(*st.LowDrawSince) >= time.Duration(d.LowDrawMin)*time.Minute {
		if !st.LowDrawAlerted {
			st.LowDrawAlerted = true
			s.emit(ctx, model.SevWarning, "climate.fault", "climate", d.ID,
				fmt.Sprintf("%s plug is on but drawing %.1f W — the cooler itself may be off or may not auto-restart.", d.Name, pr.PowerW))
		}
	}
	tempFresh := temp.FreshAt(now, d.TempStaleSec)
	if !tempFresh {
		if !st.TempStaleAlerted {
			st.TempStaleAlerted = true
			s.emit(ctx, model.SevWarning, "climate.fault", "climate", d.ID,
				fmt.Sprintf("%s temperature sensor is stale or unavailable; automatic switching paused.", d.Name))
		}
	} else {
		st.TempStaleAlerted = false
	}

	// Execute automatic switch if warranted.
	if wantSwitch != nil && *wantSwitch != pr.On {
		target := *wantSwitch
		if err := s.switchPlug(ctx, d, target); err != nil {
			errMsg := secrets.RedactString(err.Error())
			health = "critical"
			healthReason = "Failed to switch plug: " + errMsg
			s.emit(ctx, model.SevWarning, "climate.fault", "climate", d.ID,
				fmt.Sprintf("%s failed to switch %s: %s", d.Name, onOff(target), errMsg))
		} else {
			// Re-read plug to confirm actual state.
			if pr2, err2 := s.readPlug(ctx, d); err2 == nil {
				pr = pr2
				t2 := s.now().UTC()
				st.SampledAt = &t2
				if pr.Metered {
					tw, mw := pr.TodayWh, pr.MonthWh
					st.TodayWh = &tw
					st.MonthWh = &mw
				}
			} else {
				pr.On = target
			}
			now2 := s.now().UTC()
			if target {
				onTrue := true
				st.LastKnownOn = &onTrue
				st.OnSince = &now2
				minUntil := now2.Add(time.Duration(d.MinOnSec) * time.Second)
				st.MinOnUntil = &minUntil
				st.RunUntil = nil
				st.OffSince = nil
				st.MinOffUntil = nil
				st.LowDrawSince = nil
				st.LowDrawAlerted = false
				st.Mode = "auto"
				s.emit(ctx, model.SevNotice, "climate.auto_on", "climate", d.ID,
					fmt.Sprintf("%s turned on automatically at %.1f °C (above %.1f °C; minimum run %s).", d.Name, *temp.TemperatureC, d.OnAboveC, fmtDur(time.Duration(d.MinOnSec)*time.Second)))
			} else {
				onFalse := false
				st.LastKnownOn = &onFalse
				st.OffSince = &now2
				minOff := now2.Add(time.Duration(d.MinOffSec) * time.Second)
				st.MinOffUntil = &minOff
				st.OnSince = nil
				st.MinOnUntil = nil
				st.RunUntil = nil
				st.AutoPausedUntil = nil
				st.LowDrawSince = nil
				st.LowDrawAlerted = false
				st.Mode = "auto"
				if timedExpired {
					s.emit(ctx, model.SevNotice, "climate.auto_off", "climate", d.ID,
						fmt.Sprintf("%s timed run ended; turned off.", d.Name))
				} else {
					s.emit(ctx, model.SevNotice, "climate.auto_off", "climate", d.ID,
						fmt.Sprintf("%s turned off automatically at %.1f °C (at or below %.1f °C).", d.Name, *temp.TemperatureC, d.OffAtOrBelowC))
				}
			}
			_, reason, health, healthReason = Evaluate(d, &st, pr, temp, autoArmed, now2, s.location())
		}
	}

	s.saveState(ctx, st)
	return buildSnapshot(d, st, pr, temp, autoArmed, now, reason, health, healthReason)
}

func (s *Service) location() *time.Location {
	if s.Loc != nil {
		if l := s.Loc(); l != nil {
			return l
		}
	}
	return time.UTC
}

// Command applies a manual command ("on", "off", "auto") to device id, reads
// the plug back, persists state, and returns the updated Snapshot.
// Repeating a command is always harmless.
func (s *Service) Command(ctx context.Context, id, cmd, actor string) (Snapshot, error) {
	return s.CommandWithDuration(ctx, id, cmd, 0, actor)
}

// CommandWithDuration applies a manual command ("on", "off", "auto") with an
// optional timed run duration (runSec in 1800..86400, valid only with "on").
func (s *Service) CommandWithDuration(ctx context.Context, id, cmd string, runSec int, actor string) (Snapshot, error) {
	cmd = strings.ToLower(strings.TrimSpace(cmd))
	if cmd != "on" && cmd != "off" && cmd != "auto" {
		return Snapshot{}, errors.New("command must be on, off, or auto")
	}
	if runSec != 0 {
		if cmd != "on" {
			return Snapshot{}, errors.New("run_sec is only valid with command on")
		}
		if runSec < MinRunSec || runSec > MaxRunSec {
			return Snapshot{}, errors.New("run_sec must be between 1800 (30 min) and 86400 (24 hours)")
		}
	}
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	d, err := store.Get[Device](ctx, s.st, store.KindClimateDevice, id)
	if err != nil {
		return Snapshot{}, errors.New("unknown climate device")
	}
	d.Defaults()
	now := s.now().UTC()
	st := s.loadState(ctx, d.ID)
	autoArmed := s.armed()

	// Always verify plug identity and current state before acting.
	pr, err := s.readPlug(ctx, d)
	if err != nil {
		return Snapshot{}, errors.New(secrets.RedactString(err.Error()))
	}
	reconcilePlug(d, &st, pr, now)

	switch cmd {
	case "on":
		st.AutoPausedUntil = nil
		if !pr.On {
			if err := s.switchPlug(ctx, d, true); err != nil {
				return Snapshot{}, errors.New(secrets.RedactString(err.Error()))
			}
			st.OnSince = &now
			st.OffSince = nil
			st.MinOffUntil = nil
			st.LowDrawSince = nil
			st.LowDrawAlerted = false
			onTrue := true
			st.LastKnownOn = &onTrue
		}
		if runSec > 0 {
			if st.OnSince == nil {
				st.OnSince = &now
			}
			until := now.Add(time.Duration(runSec) * time.Second)
			st.RunUntil = &until
			st.MinOnUntil = nil // owner's explicit timer wins over the 4 h minimum
			st.Mode = "on"
			s.emit(ctx, model.SevNotice, "climate.manual_on", actor, d.ID,
				fmt.Sprintf("%s timed run set for %s (until %s) by %s.", d.Name, fmtDur(time.Duration(runSec)*time.Second), until.In(s.location()).Format("15:04"), actor))
		} else {
			st.RunUntil = nil
			if !pr.On {
				minUntil := now.Add(time.Duration(d.MinOnSec) * time.Second)
				st.MinOnUntil = &minUntil
				s.emit(ctx, model.SevNotice, "climate.manual_on", actor, d.ID,
					fmt.Sprintf("%s turned on manually by %s (minimum run %s).", d.Name, actor, fmtDur(time.Duration(d.MinOnSec)*time.Second)))
			} else if st.MinOnUntil == nil {
				if st.OnSince == nil {
					st.OnSince = &now
				}
				minUntil := st.OnSince.Add(time.Duration(d.MinOnSec) * time.Second)
				st.MinOnUntil = &minUntil
			}
			if st.MinOnUntil != nil && now.Before(*st.MinOnUntil) {
				st.Mode = "on"
			} else {
				st.Mode = "auto"
			}
		}

	case "off":
		wasOn := pr.On
		st.RunUntil = nil
		if pr.On {
			if err := s.switchPlug(ctx, d, false); err != nil {
				return Snapshot{}, errors.New(secrets.RedactString(err.Error()))
			}
			st.OffSince = &now
			minOff := now.Add(time.Duration(d.MinOffSec) * time.Second)
			st.MinOffUntil = &minOff
			st.OnSince = nil
			st.MinOnUntil = nil
			st.LowDrawSince = nil
			st.LowDrawAlerted = false
			onFalse := false
			st.LastKnownOn = &onFalse
		}
		// Pause automatic rule for manual_pause_sec so it doesn't kick straight back on.
		if d.ManualPauseSec > 0 && (wasOn || st.AutoPausedUntil == nil || !now.Before(*st.AutoPausedUntil)) {
			until := now.Add(time.Duration(d.ManualPauseSec) * time.Second)
			st.AutoPausedUntil = &until
		}
		if st.AutoPausedUntil != nil && now.Before(*st.AutoPausedUntil) {
			st.Mode = "off"
		} else {
			st.Mode = "auto"
		}
		if wasOn {
			s.emit(ctx, model.SevNotice, "climate.manual_off", actor, d.ID,
				fmt.Sprintf("%s turned off manually by %s (automatic rule paused for %s).", d.Name, actor, fmtDur(time.Duration(d.ManualPauseSec)*time.Second)))
		}

	case "auto":
		wasChanged := st.AutoPausedUntil != nil || st.RunUntil != nil || st.Mode != "auto"
		st.AutoPausedUntil = nil
		st.RunUntil = nil
		st.Mode = "auto"
		if pr.On && st.MinOnUntil == nil && st.OnSince != nil {
			minUntil := st.OnSince.Add(time.Duration(d.MinOnSec) * time.Second)
			st.MinOnUntil = &minUntil
		}
		if wasChanged {
			s.emit(ctx, model.SevNotice, "climate.manual_auto", actor, d.ID,
				fmt.Sprintf("%s returned to automatic mode by %s.", d.Name, actor))
		}
	}

	// Read plug back to verify real post-command state.
	prAfter, err := s.readPlug(ctx, d)
	if err != nil {
		s.saveState(ctx, st)
		return Snapshot{}, errors.New("command sent, but plug could not be read back: " + secrets.RedactString(err.Error()))
	}
	nowAfter := s.now().UTC()
	st.SampledAt = &nowAfter
	if prAfter.Metered {
		st.Metered = true
		tw, mw := prAfter.TodayWh, prAfter.MonthWh
		st.TodayWh = &tw
		st.MonthWh = &mw
	}
	onVal := prAfter.On
	st.LastKnownOn = &onVal

	temp, tempErr := s.readTemp(ctx, d, nowAfter)
	if tempErr != nil && temp.Error == "" {
		temp.Error = secrets.RedactString(tempErr.Error())
	}

	// If switching back to "auto" immediately qualifies for automatic action, apply it now.
	wantSwitch, reason, health, healthReason := Evaluate(d, &st, prAfter, temp, autoArmed, nowAfter, s.location())
	if cmd == "auto" && wantSwitch != nil && *wantSwitch != prAfter.On {
		target := *wantSwitch
		if err := s.switchPlug(ctx, d, target); err == nil {
			if pr2, err2 := s.readPlug(ctx, d); err2 == nil {
				prAfter = pr2
				t2 := s.now().UTC()
				st.SampledAt = &t2
			} else {
				prAfter.On = target
			}
			now2 := s.now().UTC()
			if target {
				onTrue := true
				st.LastKnownOn = &onTrue
				st.OnSince = &now2
				minUntil := now2.Add(time.Duration(d.MinOnSec) * time.Second)
				st.MinOnUntil = &minUntil
				st.RunUntil = nil
				st.OffSince = nil
				st.MinOffUntil = nil
				s.emit(ctx, model.SevNotice, "climate.auto_on", "climate", d.ID,
					fmt.Sprintf("%s turned on automatically at %.1f °C.", d.Name, *temp.TemperatureC))
			} else {
				onFalse := false
				st.LastKnownOn = &onFalse
				st.OffSince = &now2
				minOff := now2.Add(time.Duration(d.MinOffSec) * time.Second)
				st.MinOffUntil = &minOff
				st.OnSince = nil
				st.MinOnUntil = nil
				st.RunUntil = nil
				s.emit(ctx, model.SevNotice, "climate.auto_off", "climate", d.ID,
					fmt.Sprintf("%s turned off automatically at %.1f °C.", d.Name, *temp.TemperatureC))
			}
			_, reason, health, healthReason = Evaluate(d, &st, prAfter, temp, autoArmed, now2, s.location())
		}
	}

	s.saveState(ctx, st)
	snap := buildSnapshot(d, st, prAfter, temp, autoArmed, nowAfter, reason, health, healthReason)
	s.mu.Lock()
	s.snapshots[d.ID] = snap
	s.mu.Unlock()
	return snap, nil
}

// UpdateRule patches only the four cooling rule fields (on_above_c,
// off_at_or_below_c, min_on_sec, auto_armed), applies min_on_sec to any
// automatic run already in progress, audits the change, and returns the
// updated Snapshot.
func (s *Service) UpdateRule(ctx context.Context, id string, patch RulePatch, actor string) (Snapshot, error) {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	d, err := store.Get[Device](ctx, s.st, store.KindClimateDevice, id)
	if err != nil {
		return Snapshot{}, errors.New("unknown climate device")
	}
	d.Defaults()
	if patch.OnAboveC != nil {
		d.OnAboveC = *patch.OnAboveC
	}
	if patch.OffAtOrBelowC != nil {
		d.OffAtOrBelowC = *patch.OffAtOrBelowC
	}
	if patch.MinOnSec != nil {
		d.MinOnSec = *patch.MinOnSec
	}
	if patch.AutoArmed != nil {
		d.AutoArmed = *patch.AutoArmed
	}
	if err := d.Validate(s.demo); err != nil {
		return Snapshot{}, err
	}
	if err := s.st.Put(ctx, store.KindClimateDevice, d.ID, d); err != nil {
		return Snapshot{}, err
	}
	if patch.MinOnSec != nil {
		st := s.loadState(ctx, d.ID)
		if st.OnSince != nil && st.RunUntil == nil {
			until := st.OnSince.Add(time.Duration(d.MinOnSec) * time.Second)
			st.MinOnUntil = &until
			s.saveState(ctx, st)
		}
	}
	autoState := "off"
	if d.AutoArmed {
		autoState = "on"
	}
	s.emit(ctx, model.SevNotice, "climate.rule_updated", actor, d.ID,
		fmt.Sprintf("%s rule updated by %s (auto %s, on > %.1f °C, off ≤ %.1f °C, min run %s).",
			d.Name, actor, autoState, d.OnAboveC, d.OffAtOrBelowC, fmtDur(time.Duration(d.MinOnSec)*time.Second)))

	snap := s.pollDevice(ctx, d)
	s.mu.Lock()
	s.snapshots[d.ID] = snap
	s.mu.Unlock()
	s.triggerWake()
	return snap, nil
}

// Snapshots returns all cooler snapshots sorted by ID.
func (s *Service) Snapshots(ctx context.Context) []Snapshot {
	devs, err := store.List[Device](ctx, s.st, store.KindClimateDevice)
	if err != nil {
		return []Snapshot{}
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i].ID < devs[j].ID })
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Snapshot, 0, len(devs))
	for _, d := range devs {
		d.Defaults()
		if snap, ok := s.snapshots[d.ID]; ok {
			snap.AutomationArmed = s.armed()
			out = append(out, snap)
			continue
		}
		st := s.loadState(ctx, d.ID)
		out = append(out, buildUnreachableSnapshot(d, st, TempReading{}, s.armed(), s.now().UTC(), "Waiting for first poll"))
	}
	return out
}

// Configs returns all persisted cooler configs (for admin settings UI only).
func (s *Service) Configs(ctx context.Context) []Device {
	devs, err := store.List[Device](ctx, s.st, store.KindClimateDevice)
	if err != nil {
		return []Device{}
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i].ID < devs[j].ID })
	for i := range devs {
		devs[i].Defaults()
	}
	return devs
}

// Connect performs a read-only probe of a Tapo plug to verify credentials and
// inspect its nickname, model, and current draw before saving. Never switches.
func (s *Service) Connect(ctx context.Context, id, host, username, password string) (ConnectResult, error) {
	host = strings.TrimSpace(host)
	username = strings.TrimSpace(username)
	if strings.ContainsAny(username+password, "\r\n\x00") || len(username) > 256 || len(password) > 256 {
		return ConnectResult{}, errors.New("invalid credentials")
	}
	if s.demo {
		pw := 212.4
		tw := 850.0
		mw := 12400.0
		return ConnectResult{
			DeviceID: "DEMO-COOLZY-01",
			Model:    "P110M",
			Nickname: "Coolzy",
			MAC:      "02-00-5E-00-53-10",
			On:       s.demoOn["coolzy"],
			Metered:  true,
			PowerW:   &pw,
			TodayWh:  &tw,
			MonthWh:  &mw,
		}, nil
	}
	if password == "" && id != "" {
		if old, err := store.Get[Device](ctx, s.st, store.KindClimateDevice, id); err == nil && old.Host == host {
			if raw, err := s.vault.Get(ctx, old.SecretID()); err == nil {
				if u, p, err := tapo.ParseCredentials(raw); err == nil {
					if username == "" {
						username = u
					}
					password = p
				}
			}
		}
	}
	if username == "" || password == "" {
		return ConnectResult{}, errors.New("enter the Tapo account email and password")
	}
	c, err := s.dialPlug(ctx, host, username, password)
	if err != nil {
		return ConnectResult{}, errors.New(secrets.RedactString(err.Error()))
	}
	defer c.close()
	r, err := c.read(ctx)
	if err != nil {
		return ConnectResult{}, errors.New(secrets.RedactString(err.Error()))
	}
	res := ConnectResult{
		DeviceID: r.DeviceID,
		Model:    r.Model,
		Nickname: r.Nickname,
		MAC:      r.MAC,
		On:       r.On,
		Metered:  r.Metered,
	}
	if r.Metered {
		pw, tw, mw := r.PowerW, r.TodayWh, r.MonthWh
		res.PowerW, res.TodayWh, res.MonthWh = &pw, &tw, &mw
	}
	return res, nil
}

// TestTemp performs a read-only check of a temperature sensor URL.
func (s *Service) TestTemp(ctx context.Context, rawURL string) (TempReading, error) {
	now := s.now().UTC()
	if s.demo {
		s.mu.Lock()
		tc := s.demoTempC
		s.mu.Unlock()
		return TempReading{
			TemperatureC: &tc,
			ObservedAt:   now.Add(-2 * time.Minute),
			IntervalSec:  900,
			OK:           true,
			FetchedAt:    now,
		}, nil
	}
	return s.fetchTemp(ctx, rawURL, now)
}

// Save creates or updates a cooler device, binding its Tapo DeviceID and
// storing credentials in the vault. Enabling auto_armed requires confirm=="ARM".
func (s *Service) Save(ctx context.Context, d Device, username, password, confirm, actor string) (Device, error) {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	d.ID = strings.ToLower(strings.TrimSpace(d.ID))
	if d.ID == "" {
		d.ID = slugify(d.Name)
	}
	d.Name = strings.TrimSpace(d.Name)
	d.Host = strings.TrimSpace(d.Host)
	d.TempURL = strings.TrimSpace(d.TempURL)
	d.Defaults()
	if err := d.Validate(s.demo); err != nil {
		return Device{}, err
	}

	old, hadOld := Device{}, false
	if prev, err := store.Get[Device](ctx, s.st, store.KindClimateDevice, d.ID); err == nil {
		old, hadOld = prev, true
	}

	if d.AutoArmed && (!hadOld || !old.AutoArmed) && confirm != "ARM" {
		return Device{}, errors.New("type ARM to arm automatic cooling")
	}

	if strings.ContainsAny(username+password, "\r\n\x00") || len(username) > 256 || len(password) > 256 {
		return Device{}, errors.New("invalid credentials")
	}

	// Keep existing credentials when editing the same plug host with blank password.
	credUser, credPass := strings.TrimSpace(username), password
	saveSecret := credPass != ""
	if !s.demo && credPass == "" {
		if !hadOld || old.Host != d.Host {
			return Device{}, errors.New("enter the Tapo account email and password")
		}
		raw, err := s.vault.Get(ctx, old.SecretID())
		if err != nil {
			return Device{}, errors.New("enter the Tapo account email and password")
		}
		var errParse error
		credUser, credPass, errParse = tapo.ParseCredentials(raw)
		if errParse != nil {
			return Device{}, errParse
		}
	}

	// Bind plug identity when creating or changing host/credentials.
	if s.demo {
		if d.DeviceID == "" {
			d.DeviceID = "DEMO-" + strings.ToUpper(d.ID)
		}
		if d.Model == "" {
			d.Model = "P110M"
		}
		if d.Nickname == "" {
			d.Nickname = d.Name
		}
	} else if !hadOld || old.Host != d.Host || old.DeviceID == "" || saveSecret {
		c, err := s.dialPlug(ctx, d.Host, credUser, credPass)
		if err != nil {
			return Device{}, errors.New(secrets.RedactString(err.Error()))
		}
		r, err := c.read(ctx)
		c.close()
		if err != nil {
			return Device{}, errors.New(secrets.RedactString(err.Error()))
		}
		d.DeviceID = r.DeviceID
		d.Model = r.Model
		d.Nickname = r.Nickname
	} else {
		d.DeviceID = old.DeviceID
		d.Model = old.Model
		d.Nickname = old.Nickname
	}

	// Refuse binding a plug that is already mapped as a rack power outlet or
	// another climate device.
	if d.DeviceID != "" {
		if outlets, err := store.List[model.Outlet](ctx, s.st, store.KindOutlet); err == nil {
			for _, o := range outlets {
				if o.SmartPlug() && o.DeviceID == d.DeviceID {
					return Device{}, errors.New("this smart plug is already mapped as rack outlet " + o.Name + "; a cooler must use its own plug")
				}
			}
		}
		if others, err := store.List[Device](ctx, s.st, store.KindClimateDevice); err == nil {
			for _, o := range others {
				if o.ID != d.ID && o.DeviceID == d.DeviceID {
					return Device{}, errors.New("this smart plug is already mapped as cooler " + o.Name)
				}
			}
		}
	}

	if !s.demo && saveSecret {
		if err := s.vault.Put(ctx, d.SecretID(), "Climate plug "+d.Name, tapo.Credentials(credUser, credPass)); err != nil {
			return Device{}, err
		}
	}
	if err := s.st.Put(ctx, store.KindClimateDevice, d.ID, d); err != nil {
		return Device{}, err
	}
	s.dropClient(d.ID)
	s.emit(ctx, model.SevNotice, "climate.config", actor, d.ID, "Saved cooler "+d.Name)
	snap := s.pollDevice(ctx, d)
	s.mu.Lock()
	s.snapshots[d.ID] = snap
	s.mu.Unlock()
	s.triggerWake()
	return d, nil
}

// Delete removes a cooler, its runtime state, and its vault credentials.
func (s *Service) Delete(ctx context.Context, id, actor string) error {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	d, err := store.Get[Device](ctx, s.st, store.KindClimateDevice, id)
	if err != nil {
		return errors.New("unknown climate device")
	}
	s.dropClient(id)
	_ = s.st.Delete(ctx, store.KindClimateDevice, id)
	_ = s.st.Delete(ctx, store.KindClimateState, id)
	_ = s.vault.Delete(ctx, d.SecretID())
	s.mu.Lock()
	delete(s.snapshots, id)
	s.mu.Unlock()
	s.emit(ctx, model.SevNotice, "climate.config", actor, id, "Removed cooler "+d.Name)
	return nil
}

// reconcilePlug synchronizes persisted RuntimeState with the real plug state
// read from hardware, without resetting an in-progress minimum run on restart.
func reconcilePlug(d Device, st *RuntimeState, pr plugReading, now time.Time) {
	if st.Mode == "" {
		st.Mode = "auto"
	}
	if pr.On {
		if st.OnSince == nil {
			since := now
			if pr.OnTime > 0 && pr.OnTime < 30*86400 {
				since = now.Add(-time.Duration(pr.OnTime) * time.Second)
			}
			st.OnSince = &since
			until := since.Add(time.Duration(d.MinOnSec) * time.Second)
			st.MinOnUntil = &until
		}
		st.OffSince = nil
		st.MinOffUntil = nil
		if st.Mode == "off" {
			// Plug was turned on outside RackPilot; resume automatic control.
			st.AutoPausedUntil = nil
			st.Mode = "auto"
		}
		if st.RunUntil != nil && now.Before(*st.RunUntil) {
			// Active timed run keeps mode="on" until run_until passes.
			st.Mode = "on"
		} else if st.RunUntil == nil && st.Mode == "on" && (st.MinOnUntil == nil || !now.Before(*st.MinOnUntil)) {
			// Manual run's minimum window has completed; hand back to auto.
			st.Mode = "auto"
		}
		if pr.Metered && d.LowDrawW > 0 {
			if pr.PowerW < d.LowDrawW {
				if st.LowDrawSince == nil {
					t := now
					st.LowDrawSince = &t
				}
			} else {
				st.LowDrawSince = nil
				st.LowDrawAlerted = false
			}
		}
	} else {
		if st.LastKnownOn != nil && *st.LastKnownOn && st.OffSince == nil {
			t := now
			st.OffSince = &t
			if d.MinOffSec > 0 {
				u := now.Add(time.Duration(d.MinOffSec) * time.Second)
				st.MinOffUntil = &u
			}
		}
		st.OnSince = nil
		st.MinOnUntil = nil
		st.RunUntil = nil
		st.LowDrawSince = nil
		st.LowDrawAlerted = false
		if st.Mode == "on" {
			st.Mode = "auto"
		}
		if st.AutoPausedUntil != nil && !now.Before(*st.AutoPausedUntil) {
			st.AutoPausedUntil = nil
			st.Mode = "auto"
		}
		if st.Mode == "off" && st.AutoPausedUntil == nil {
			st.Mode = "auto"
		}
	}
	onVal := pr.On
	st.LastKnownOn = &onVal
}

// Evaluate is the pure rule decision function. It returns wantSwitch (nil for
// no change), a plain-English reason, and health status/reason.
func Evaluate(d Device, st *RuntimeState, pr plugReading, temp TempReading, autoArmed bool, now time.Time, loc *time.Location) (wantSwitch *bool, reason, health, healthReason string) {
	if loc == nil {
		loc = time.UTC
	}
	health = "ok"
	var warns []string

	// Low-draw fault warning: plug is on, metered, and drawing near zero for >= LowDrawMin.
	if pr.On && pr.Metered && d.LowDrawW > 0 && st.LowDrawSince != nil && now.Sub(*st.LowDrawSince) >= time.Duration(d.LowDrawMin)*time.Minute {
		health = "warning"
		warns = append(warns, fmt.Sprintf("Plug is on but drawing %.1f W — the cooler itself may be off or may not restart automatically when power returns.", pr.PowerW))
	}

	tempFresh := temp.FreshAt(now, d.TempStaleSec)
	if !tempFresh {
		health = "warning"
		if temp.ObservedAt.IsZero() {
			warns = append(warns, "Rack temperature sensor has not reported; automatic switching is paused.")
		} else {
			warns = append(warns, fmt.Sprintf("Rack temperature reading is %s old; automatic switching is paused.", fmtDur(now.Sub(temp.ObservedAt))))
		}
	}
	healthReason = strings.Join(warns, " ")

	canAuto := autoArmed && d.AutoArmed

	// Explicit timed run takes precedence over both the 4 h minimum and stale temperature.
	if pr.On && st.RunUntil != nil {
		if now.Before(*st.RunUntil) {
			return nil, fmt.Sprintf("Timed run; turns off at %s (in %s).", st.RunUntil.In(loc).Format("15:04"), fmtDur(st.RunUntil.Sub(now))), health, healthReason
		}
		// Timed run has ended: stay on only if rack air is fresh and above on_above_c
		// with automatic control enabled; otherwise turn off (including on stale/missing temp).
		if tempFresh && canAuto && *temp.TemperatureC > d.OnAboveC {
			st.RunUntil = nil
			st.Mode = "auto"
			return nil, fmt.Sprintf("Timed run ended; staying on at %.1f °C until rack air reaches %.1f °C or below.", *temp.TemperatureC, d.OffAtOrBelowC), health, healthReason
		}
		off := false
		return &off, "Timed run ended; turning off.", health, healthReason
	}

	// Manual-off pause takes precedence over temperature rule.
	if st.AutoPausedUntil != nil && now.Before(*st.AutoPausedUntil) {
		rem := fmtDur(st.AutoPausedUntil.Sub(now))
		return nil, fmt.Sprintf("Off manually; automatic cooling resumes in %s.", rem), health, healthReason
	}

	// Never switch on stale or missing temperature.
	if !tempFresh {
		stateWord := "off"
		if pr.On {
			stateWord = "on"
		}
		if temp.ObservedAt.IsZero() {
			return nil, fmt.Sprintf("Keeping %s: waiting for a valid rack temperature reading.", stateWord), health, healthReason
		}
		return nil, fmt.Sprintf("Keeping %s: rack temperature reading is stale (%s old).", stateWord, fmtDur(now.Sub(temp.ObservedAt))), health, healthReason
	}

	t := *temp.TemperatureC

	if pr.On {
		if st.MinOnUntil != nil && now.Before(*st.MinOnUntil) {
			rem := fmtDur(st.MinOnUntil.Sub(now))
			if st.Mode == "on" {
				return nil, fmt.Sprintf("On manually at %.1f °C; minimum run ends in %s, then automatic control takes over.", t, rem), health, healthReason
			}
			return nil, fmt.Sprintf("Cooling at %.1f °C; staying on for %s more (minimum run).", t, rem), health, healthReason
		}
		if t <= d.OffAtOrBelowC {
			if canAuto {
				off := false
				return &off, fmt.Sprintf("Rack air cooled to %.1f °C (at or below %.1f °C); turning off.", t, d.OffAtOrBelowC), health, healthReason
			}
			return nil, fmt.Sprintf("On at %.1f °C (at or below %.1f °C), but automatic cooling is disarmed.", t, d.OffAtOrBelowC), health, healthReason
		}
		return nil, fmt.Sprintf("Staying on at %.1f °C until rack air reaches %.1f °C or below.", t, d.OffAtOrBelowC), health, healthReason
	}

	// Currently OFF.
	if st.MinOffUntil != nil && now.Before(*st.MinOffUntil) {
		rem := fmtDur(st.MinOffUntil.Sub(now))
		if t > d.OnAboveC {
			return nil, fmt.Sprintf("Rack air is %.1f °C (above %.1f °C); waiting %s for compressor cooldown.", t, d.OnAboveC, rem), health, healthReason
		}
		return nil, fmt.Sprintf("Off at %.1f °C (turns on above %.1f °C).", t, d.OnAboveC), health, healthReason
	}
	if t > d.OnAboveC {
		if canAuto {
			on := true
			return &on, fmt.Sprintf("Rack air is %.1f °C (above %.1f °C); turning on for at least %s.", t, d.OnAboveC, fmtDur(time.Duration(d.MinOnSec)*time.Second)), health, healthReason
		}
		return nil, fmt.Sprintf("Off at %.1f °C (above %.1f °C), but automatic cooling is disarmed.", t, d.OnAboveC), health, healthReason
	}
	return nil, fmt.Sprintf("Off at %.1f °C (turns on above %.1f °C).", t, d.OnAboveC), health, healthReason
}

func buildSnapshot(d Device, st RuntimeState, pr plugReading, temp TempReading, autoArmed bool, now time.Time, reason, health, healthReason string) Snapshot {
	onVal := pr.On
	snap := Snapshot{
		ID:               d.ID,
		Name:             d.Name,
		Model:            firstNonEmpty(pr.Model, d.Model),
		On:               &onVal,
		Mode:             firstNonEmpty(st.Mode, "auto"),
		Reachable:        true,
		CanControl:       d.DeviceID != "" || d.Host != "",
		TodayWh:          st.TodayWh,
		MonthWh:          st.MonthWh,
		TemperatureC:     temp.TemperatureC,
		OnAboveC:         d.OnAboveC,
		OffAtOrBelowC:    d.OffAtOrBelowC,
		MinOnSec:         d.MinOnSec,
		OnSince:          st.OnSince,
		MinOnUntil:       st.MinOnUntil,
		RunUntil:         st.RunUntil,
		AutoPausedUntil:  st.AutoPausedUntil,
		Reason:           reason,
		Health:           health,
		HealthReason:     healthReason,
		SampledAt:        st.SampledAt,
		CanRunTimer:      d.DeviceID != "" || d.Host != "",
		CanConfigure:     true,
		AutoArmed:        d.AutoArmed,
		AutomationArmed:  autoArmed,
		MinOffSec:        d.MinOffSec,
		MinOffUntil:      st.MinOffUntil,
		ManualPauseSec:   d.ManualPauseSec,
		TempStaleSec:     d.TempStaleSec,
		TemperatureStale: !temp.FreshAt(now, d.TempStaleSec),
		LowDrawW:         d.LowDrawW,
		LowDrawMin:       d.LowDrawMin,
		Metered:          pr.Metered || st.Metered,
	}
	if pr.Metered {
		pw := pr.PowerW
		snap.PowerW = &pw
	}
	if !temp.ObservedAt.IsZero() {
		t := temp.ObservedAt.UTC()
		snap.TemperatureAt = &t
	}
	return snap
}

func buildUnreachableSnapshot(d Device, st RuntimeState, temp TempReading, autoArmed bool, now time.Time, errMsg string) Snapshot {
	snap := Snapshot{
		ID:               d.ID,
		Name:             d.Name,
		Model:            d.Model,
		On:               nil, // never guess state when unreachable
		Mode:             firstNonEmpty(st.Mode, "auto"),
		Reachable:        false,
		CanControl:       d.DeviceID != "" || d.Host != "",
		PowerW:           nil,
		TodayWh:          st.TodayWh,
		MonthWh:          st.MonthWh,
		TemperatureC:     temp.TemperatureC,
		OnAboveC:         d.OnAboveC,
		OffAtOrBelowC:    d.OffAtOrBelowC,
		MinOnSec:         d.MinOnSec,
		OnSince:          st.OnSince,
		MinOnUntil:       st.MinOnUntil,
		RunUntil:         st.RunUntil,
		AutoPausedUntil:  st.AutoPausedUntil,
		Reason:           "Smart plug is unreachable; actual power state is unknown.",
		Health:           "critical",
		HealthReason:     errMsg,
		SampledAt:        st.SampledAt, // keep last successful plug read
		CanRunTimer:      d.DeviceID != "" || d.Host != "",
		CanConfigure:     true,
		AutoArmed:        d.AutoArmed,
		AutomationArmed:  autoArmed,
		MinOffSec:        d.MinOffSec,
		MinOffUntil:      st.MinOffUntil,
		ManualPauseSec:   d.ManualPauseSec,
		TempStaleSec:     d.TempStaleSec,
		TemperatureStale: !temp.FreshAt(now, d.TempStaleSec),
		LowDrawW:         d.LowDrawW,
		LowDrawMin:       d.LowDrawMin,
		Metered:          st.Metered,
	}
	if !temp.ObservedAt.IsZero() {
		t := temp.ObservedAt.UTC()
		snap.TemperatureAt = &t
	}
	return snap
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == ' ':
			if b.Len() > 0 && b.String()[b.Len()-1] != '-' {
				b.WriteByte('-')
			}
		}
		if b.Len() >= 32 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func fmtDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	mins := int(math.Ceil(d.Minutes()))
	if mins < 1 {
		return "under 1 min"
	}
	if mins < 60 {
		return fmt.Sprintf("%d min", mins)
	}
	h := mins / 60
	m := mins % 60
	if m == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}
