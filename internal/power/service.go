// SPDX-License-Identifier: Apache-2.0

// Package power connects NUT telemetry to the durable job executor.
package power

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
	"github.com/palermostest25/RackPilot/internal/nut"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/settings"
	"github.com/palermostest25/RackPilot/internal/store"
)

type Service struct {
	st        *store.Store
	vault     *secrets.Vault
	bus       *events.Bus
	cfg       *settings.Service
	ex        *engine.Executor
	demo      bool
	mu        sync.RWMutex
	readings  map[string]nut.Snapshot
	states    map[string]engine.DomainState
	domains   map[string]model.Domain
	simulated map[string]string
	commands  sync.Mutex
	history   history
	journals  map[string]journal
	lastError time.Time
	started   time.Time
	plugs     plugs
}

func New(st *store.Store, v *secrets.Vault, b *events.Bus, s *settings.Service, ex *engine.Executor, demo bool) *Service {
	return &Service{st: st, vault: v, bus: b, cfg: s, ex: ex, demo: demo, readings: map[string]nut.Snapshot{}, states: map[string]engine.DomainState{}, domains: map[string]model.Domain{}, simulated: map[string]string{}, history: history{}, journals: map[string]journal{}, started: time.Now(), plugs: plugs{clients: map[string]plug{}, readings: map[string]PlugReading{}}}
}
func (s *Service) sources(ctx context.Context) ([]model.NUTSource, error) {
	a, e := store.List[model.NUTSource](ctx, s.st, store.KindUPSSource)
	if e == nil && s.demo && len(a) == 0 {
		a = []model.NUTSource{{ID: "demo", Name: "Demo rack", Host: "demo.invalid", Port: 3493, UPS: []string{"rack"}, AlwaysOn: true}}
	}
	if a == nil {
		a = []model.NUTSource{}
	}
	return a, e
}
func (s *Service) Snapshot() any {
	sources, _ := s.sources(context.Background())
	s.mu.RLock()
	defer s.mu.RUnlock()
	readings := []nut.Snapshot{}
	for _, n := range sources {
		for _, name := range n.UPS {
			r := s.readings[n.ID+"/"+name]
			if r.UPS == "" {
				r = nut.Snapshot{UPS: name, SourceID: n.ID, Stale: true, Error: "Waiting for first poll"}
			}
			if time.Since(r.LastGood) > time.Duration(max(60, 3*s.interval(n)))*time.Second {
				r.Stale = true
			}
			readings = append(readings, r)
		}
	}
	states := map[string]engine.DomainState{}
	for k, v := range s.states {
		states[k] = v
	}
	return map[string]any{"sources": sources, "ups": readings, "states": states, "defaults": model.DefaultOutagePolicy(), "drivers": nut.SupportedDrivers, "plugs": s.plugReadings(), "plug_types": supportedPlugs}
}
func (s *Service) Suppressed(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if id == "" {
		return false
	}
	// Scheduling runs independently of the one-second domain evaluation.
	// Fail closed before the first evaluation and recheck the latest poll.
	d, ok := s.domains[id]
	return !ok || d.Policy.SuppressSchedules && len(d.UPS) > 0 &&
		(s.states[id].State != engine.OSOnline || !aggregate(d, s.readings, time.Now()).Online)
}
func (s *Service) interval(n model.NUTSource) int {
	if n.PollSec >= 2 {
		return n.PollSec
	}
	return s.cfg.Int("telemetry.poll_sec")
}
func (s *Service) event(ctx context.Context, id string, sev model.Severity, category, msg string) {
	s.bus.Emit(ctx, events.Event{Severity: sev, Category: category, Target: id, Message: msg, Actor: "power"})
}

// Resolve once and connect to the checked IP, preserving the TLS name.
func endpoint(ctx context.Context, n model.NUTSource) (nut.Config, error) {
	var c nut.Config
	if n.Port < 1 || n.Port > 65535 || len(n.Host) > 253 || n.Host == "" || strings.ContainsAny(n.Host, " /@%\r\n") {
		return c, errors.New("invalid NUT endpoint")
	}
	if n.PinSHA256 != "" && (!n.TLS || len(netx.NormalisePin(n.PinSHA256)) != 64) {
		return c, errors.New("a SHA-256 pin requires TLS and 64 hexadecimal digits")
	}
	ips, e := net.DefaultResolver.LookupIP(ctx, "ip", n.Host)
	if e != nil || len(ips) == 0 {
		return c, errors.New("NUT host could not be resolved")
	}
	// Prefer IPv4: upsd commonly listens on IPv4 only, and "localhost"
	// usually resolves to ::1 first.
	sort.SliceStable(ips, func(i, j int) bool { return ips[i].To4() != nil && ips[j].To4() == nil })
	for _, ip := range ips {
		local := ip.IsLoopback() && (n.Host == "localhost" || net.ParseIP(n.Host) != nil) && n.Port == 3493
		if !local && (netx.CheckIP(ip) != nil || (!ip.IsPrivate() && !ip.IsLoopback())) {
			continue
		}
		return nut.Config{Addr: net.JoinHostPort(ip.String(), strconv.Itoa(n.Port)), ServerName: n.Host, TLS: n.TLS, PinSHA256: n.PinSHA256, Timeout: 4 * time.Second}, nil
	}
	return c, errors.New("use a private LAN address or explicit localhost port 3493")
}
func decode(n model.NUTSource, name string, vars map[string]string, cmds []string, rw map[string]string) nut.Snapshot {
	for _, m := range []map[string]string{vars, rw} {
		for k, v := range m {
			key := strings.ToLower(k)
			if secrets.IsSecretKey(key) || strings.Contains(key, "serial") || strings.Contains(key, "community") || strings.HasPrefix(key, "driver.parameter.") || strings.Contains(key, "password") || strings.Contains(key, "token") {
				delete(m, k)
				continue
			}
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && (math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > 1e12) {
				delete(m, k)
			}
		}
	}
	r := nut.Decode(n.ID, name, vars, cmds, rw, time.Now())
	if r.Charge.V < 0 || r.Charge.V > 100 {
		r.Charge.Valid = false
	}
	if r.Runtime.V < 0 {
		r.Runtime.Valid = false
	}
	if r.RealPower.V < 0 {
		r.RealPower.Valid = false
	}
	return r
}
func (s *Service) sample(ctx context.Context, n model.NUTSource) ([]nut.Snapshot, error) {
	var client *nut.Client
	if !s.demo {
		cfg, e := endpoint(ctx, n)
		if e != nil {
			return nil, e
		}
		client = nut.NewClient(cfg)
		defer client.Close()
	}
	var out []nut.Snapshot
	for _, name := range n.UPS {
		if s.demo {
			s.mu.RLock()
			state := s.simulated[n.ID+"/"+name+"/1"]
			s.mu.RUnlock()
			if state == "" {
				state = "on"
			}
			out = append(out, decode(n, name, map[string]string{"ups.model": "Simulated line-interactive UPS", "ups.status": "OL", "battery.charge": "100", "battery.runtime": "2340", "ups.load": "26", "ups.realpower": fmt.Sprint(384 + int(12*math.Sin(float64(time.Now().Unix())/27))), "ups.power": "432", "input.voltage": "239", "output.voltage": "238", "input.frequency": "50", "ups.temperature": "29", "driver.name": "simulation", "outlet.1.switchable": "yes", "outlet.1.status": state}, []string{"outlet.1.load.on", "outlet.1.load.off", "test.battery.start.quick"}, nil))
			continue
		}
		vars, e := client.Vars(ctx, name)
		if e != nil {
			out = append(out, nut.Snapshot{SourceID: n.ID, UPS: name, Error: "NUT variables unavailable. Check UPS name, driver and permissions."})
			continue
		}
		sampled := time.Now()
		cmds, _ := client.Commands(ctx, name)
		rw, _ := client.RWVars(ctx, name)
		r := decode(n, name, vars, cmds, rw)
		r.At, r.LastGood = sampled, sampled
		out = append(out, r)
	}
	return out, nil
}

type result struct {
	source   model.NUTSource
	readings []nut.Snapshot
	err      error
}
type poll struct {
	source   model.NUTSource
	next     time.Time
	busy     bool
	failures int
}

// Back off only when the entire source failed. A missing UPS must not
// slow down monitoring of other units served by the same upsd.
func (s *Service) accept(ctx context.Context, res result) (allFailed bool) {
	allFailed = true
	for i, name := range res.source.UPS {
		key := res.source.ID + "/" + name
		s.mu.RLock()
		old := s.readings[key]
		s.mu.RUnlock()
		var r nut.Snapshot
		if i < len(res.readings) {
			r = res.readings[i]
		}
		if res.err != nil || !r.Connected {
			msg := r.Error
			if res.err != nil {
				msg = res.err.Error()
			}
			r = old
			r.UPS = name
			r.SourceID = res.source.ID
			r.At = time.Now()
			r.Stale = true
			r.Connected = false
			r.Error = msg
			if !old.Stale {
				s.event(ctx, key, model.SevWarning, "ups.disconnected", msg)
			}
		} else {
			allFailed = false
			if !old.Connected || r.Status.Raw != old.Status.Raw || r.Alarm != old.Alarm {
				sev := model.SevNotice
				if r.Status.ReplaceBatt || r.Status.Overload || r.Status.OnBattery || r.Status.Bypass || r.Alarm != "" {
					sev = model.SevWarning
				}
				if r.Status.LowBattery || r.Status.FSD {
					sev = model.SevCritical
				}
				s.event(ctx, key, sev, "ups.status", "UPS status "+r.Status.Raw+" "+r.Alarm)
			}
			s.history.add(key, r)
		}
		s.mu.Lock()
		s.readings[key] = r
		s.mu.Unlock()
	}
	return allFailed
}
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	results := make(chan result, 4)
	pending := map[string]*poll{}
	active := 0
	lastFlush := time.Now()
	lastTick := time.Time{}
	var plugPolling atomic.Bool
	lastPlugs := time.Time{}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.flush(c, time.Now())
	}()
	for {
		now := time.Now()
		sources, err := s.sources(ctx)
		if err == nil {
			valid := map[string]bool{}
			for _, n := range sources {
				valid[n.ID] = true
				p := pending[n.ID]
				if p == nil || !reflect.DeepEqual(p.source, n) {
					if p != nil {
						s.invalidate(n.ID)
					}
					p = &poll{source: n}
					pending[n.ID] = p
				}
				if active >= 4 || p.busy || p.next.After(now) {
					continue
				}
				p.busy = true
				active++
				go func() {
					c, cancel := context.WithTimeout(ctx, 8*time.Second)
					defer cancel()
					readings, e := s.sample(c, n)
					results <- result{n, readings, e}
				}()
			}
			for id := range pending {
				if !valid[id] {
					delete(pending, id)
					s.invalidate(id)
				}
			}
		}
		if now.Sub(lastPlugs) >= 30*time.Second && plugPolling.CompareAndSwap(false, true) {
			lastPlugs = now
			go func() {
				defer plugPolling.Store(false)
				s.pollPlugs(ctx)
			}()
		}
		if now.Sub(lastTick) >= time.Second {
			if e := s.advance(ctx, now); e != nil && ctx.Err() == nil {
				s.reportError(ctx, e)
			}
			lastTick = now
		}
		if now.Sub(lastFlush) >= time.Duration(s.cfg.Int("telemetry.flush_sec"))*time.Second {
			if e := s.flush(ctx, now); e != nil {
				s.reportError(ctx, e)
			}
			lastFlush = now
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case res := <-results:
			active--
			p := pending[res.source.ID]
			if p == nil || !reflect.DeepEqual(p.source, res.source) {
				continue
			}
			p.busy = false
			delay := s.interval(p.source)
			if s.accept(ctx, res) {
				p.failures = min(5, p.failures+1)
				delay = min(120, delay<<p.failures)
			} else {
				p.failures = 0
			}
			p.next = time.Now().Add(time.Duration(delay)*time.Second - time.Duration(rand.IntN(300))*time.Millisecond)
		}
	}
}
func (s *Service) invalidate(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, r := range s.readings {
		if r.SourceID == id {
			delete(s.readings, key)
		}
	}
}
