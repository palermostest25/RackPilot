// SPDX-License-Identifier: Apache-2.0

package power

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/shelly"
	"github.com/palermostest25/RackPilot/internal/adapters/tapo"
	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// PlugReading is the latest poll of a smart plug, shown in the UI.
type PlugReading struct {
	OutletID string    `json:"outlet_id"`
	DeviceID string    `json:"device_id,omitempty"`
	Model    string    `json:"model,omitempty"`
	Name     string    `json:"name,omitempty"`
	On       bool      `json:"on"`
	Metered  bool      `json:"metered"`
	PowerW   float64   `json:"power_w"`
	TodayWh  float64   `json:"today_wh"`
	MonthWh  float64   `json:"month_wh"`
	TotalWh  float64   `json:"total_wh"`
	Error    string    `json:"error,omitempty"`
	At       time.Time `json:"at"`
}

// plug is one typed connection to a smart plug.
type plug interface {
	read(ctx context.Context) (PlugReading, error)
	set(ctx context.Context, on bool) error
	close()
}

type tapoPlug struct{ c *tapo.Client }

func (p tapoPlug) read(ctx context.Context) (PlugReading, error) {
	i, err := p.c.Info(ctx)
	if err != nil {
		return PlugReading{}, err
	}
	r := PlugReading{DeviceID: i.DeviceID, Model: i.Model, Name: i.Nickname, On: i.On}
	// P100/P105 have no meter; that is not an error.
	if e, err := p.c.Energy(ctx); err == nil {
		r.Metered, r.PowerW, r.TodayWh, r.MonthWh = true, e.PowerW, e.TodayWh, e.MonthWh
	}
	return r, nil
}
func (p tapoPlug) set(ctx context.Context, on bool) error { return p.c.Switch(ctx, on) }
func (p tapoPlug) close()                                 { p.c.Close() }

type shellyPlug struct {
	c       *shelly.Client
	channel int
}

func (p shellyPlug) read(ctx context.Context) (PlugReading, error) {
	i, err := p.c.Info(ctx)
	if err != nil {
		return PlugReading{}, err
	}
	st, err := p.c.Status(ctx, p.channel)
	if err != nil {
		return PlugReading{}, err
	}
	return PlugReading{DeviceID: i.ID, Model: i.Model, Name: i.Name, On: st.Output, Metered: true, PowerW: st.PowerW, TotalWh: st.Energy.TotalWh}, nil
}
func (p shellyPlug) set(ctx context.Context, on bool) error { return p.c.Switch(ctx, p.channel, on) }
func (p shellyPlug) close()                                 { p.c.Close() }

func channel(o model.Outlet) (int, error) {
	if o.Index == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(o.Index)
	if err != nil || n < 0 || n > 15 {
		return 0, errors.New("switch channel must be 0–15")
	}
	return n, nil
}

func dial(ctx context.Context, o model.Outlet, username, password string) (plug, error) {
	switch o.Source {
	case "tapo":
		c, err := tapo.New(ctx, o.Host, username, password)
		if err != nil {
			return nil, err
		}
		return tapoPlug{c}, nil
	case "shelly":
		ch, err := channel(o)
		if err != nil {
			return nil, err
		}
		c, err := shelly.New(ctx, o.Host, password)
		if err != nil {
			return nil, err
		}
		return shellyPlug{c, ch}, nil
	}
	return nil, errors.New("not a smart plug")
}

type plugs struct {
	mu       sync.Mutex
	clients  map[string]plug // outlet ID + host
	readings map[string]PlugReading
}

func (s *Service) plugKey(o model.Outlet) string {
	return o.ID + "|" + o.Source + "|" + o.Host + "|" + o.Index
}

func (s *Service) plugClient(ctx context.Context, o model.Outlet) (plug, error) {
	s.plugs.mu.Lock()
	defer s.plugs.mu.Unlock()
	if p := s.plugs.clients[s.plugKey(o)]; p != nil {
		return p, nil
	}
	v, err := s.vault.Get(ctx, o.SecretID())
	if err != nil {
		return nil, errors.New("connect the plug again: credentials missing")
	}
	u, pw, err := tapo.ParseCredentials(v)
	if err != nil {
		return nil, err
	}
	p, err := dial(ctx, o, u, pw)
	if err != nil {
		return nil, err
	}
	s.plugs.clients[s.plugKey(o)] = p
	return p, nil
}

func (s *Service) dropPlug(id string) {
	s.plugs.mu.Lock()
	defer s.plugs.mu.Unlock()
	for k, p := range s.plugs.clients {
		if strings.HasPrefix(k, id+"|") {
			p.close()
			delete(s.plugs.clients, k)
		}
	}
	delete(s.plugs.readings, id)
}

// readPlug polls a plug and checks it is the bound device.
func (s *Service) readPlug(ctx context.Context, o model.Outlet) (PlugReading, error) {
	if s.demo {
		s.mu.RLock()
		st := s.simulated["plug/"+o.ID]
		s.mu.RUnlock()
		r := PlugReading{OutletID: o.ID, DeviceID: o.DeviceID, Model: o.Model, On: st != "off", Metered: true, TodayWh: 640, MonthWh: 11200, At: time.Now()}
		if r.On {
			r.PowerW = 148.2
		}
		return r, nil
	}
	if o.DeviceID == "" {
		return PlugReading{}, errors.New("plug not connected")
	}
	p, err := s.plugClient(ctx, o)
	if err != nil {
		return PlugReading{}, err
	}
	r, err := p.read(ctx)
	if err != nil {
		s.dropPlug(o.ID)
		return PlugReading{}, err
	}
	if r.DeviceID != o.DeviceID {
		s.dropPlug(o.ID)
		return PlugReading{}, tapo.ErrIdentity
	}
	r.OutletID, r.At = o.ID, time.Now()
	return r, nil
}

// PowerW implements engine.OutletMeter.
func (s *Service) PowerW(ctx context.Context, o model.Outlet) (float64, error) {
	if !o.SmartPlug() {
		return 0, errors.New("outlet has no meter")
	}
	r, err := s.readPlug(ctx, o)
	if err != nil {
		return 0, err
	}
	if !r.Metered {
		return 0, errors.New("this plug model does not meter power")
	}
	return r.PowerW, nil
}

func (s *Service) plugState(ctx context.Context, o model.Outlet) (string, error) {
	r, err := s.readPlug(ctx, o)
	if err != nil {
		return "unknown", err
	}
	if r.On {
		return "on", nil
	}
	return "off", nil
}

// switchPlug runs after the shared outlet protections in switchBank.
func (s *Service) switchPlug(ctx context.Context, o model.Outlet, d model.Domain, want string) error {
	all, err := store.List[model.Outlet](ctx, s.st, store.KindOutlet)
	if err != nil {
		return err
	}
	for _, a := range all {
		if a.ID != o.ID && a.SmartPlug() && (a.DeviceID == o.DeviceID || a.Host == o.Host && a.Index == o.Index) {
			return errors.New("another outlet is bound to the same plug")
		}
	}
	// Restoring power while the UPS is on battery would drain it.
	if want == "on" {
		s.mu.RLock()
		for _, u := range d.UPS {
			r := s.readings[u.SourceID+"/"+u.UPS]
			if !r.Connected || time.Since(r.LastGood) > 2*time.Minute || r.Status.OnBattery || r.Status.FSD || r.Status.LowBattery {
				s.mu.RUnlock()
				return errors.New("requires fresh UPS data showing healthy mains before restoring power")
			}
		}
		s.mu.RUnlock()
	}
	r, err := s.readPlug(ctx, o)
	if err != nil {
		return err
	}
	if (want == "on") == r.On {
		return nil
	}
	if s.demo {
		s.mu.Lock()
		s.simulated["plug/"+o.ID] = want
		s.mu.Unlock()
		return nil
	}
	p, err := s.plugClient(ctx, o)
	if err != nil {
		return err
	}
	s.event(ctx, o.ID, model.SevWarning, "outlet.command", "Switching smart plug "+o.Name+" "+want)
	if err := p.set(ctx, want == "on"); err != nil {
		s.dropPlug(o.ID)
		return errors.New("plug command outcome unknown. Check the plug's actual state before any retry")
	}
	return nil
}

// pollPlugs refreshes plug readings for the UI.
func (s *Service) pollPlugs(ctx context.Context) {
	all, err := store.List[model.Outlet](ctx, s.st, store.KindOutlet)
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, o := range all {
		if !o.SmartPlug() || o.DeviceID == "" {
			continue
		}
		seen[o.ID] = true
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		r, err := s.readPlug(c, o)
		cancel()
		if err != nil {
			s.plugs.mu.Lock()
			old := s.plugs.readings[o.ID]
			s.plugs.mu.Unlock()
			r = old
			r.OutletID, r.Error = o.ID, err.Error()
		}
		s.plugs.mu.Lock()
		s.plugs.readings[o.ID] = r
		s.plugs.mu.Unlock()
	}
	s.plugs.mu.Lock()
	for id := range s.plugs.readings {
		if !seen[id] {
			delete(s.plugs.readings, id)
		}
	}
	s.plugs.mu.Unlock()
}

func (s *Service) plugReadings() map[string]PlugReading {
	s.plugs.mu.Lock()
	defer s.plugs.mu.Unlock()
	out := make(map[string]PlugReading, len(s.plugs.readings))
	for k, v := range s.plugs.readings {
		out[k] = v
	}
	return out
}

// PlugRequest connects an outlet to a smart plug and binds its identity.
type PlugRequest struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Host     string `json:"host"`
	Index    string `json:"index"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Service) connectPlug(ctx context.Context, q PlugRequest) (any, error) {
	s.commands.Lock()
	defer s.commands.Unlock()
	o, err := store.Get[model.Outlet](ctx, s.st, store.KindOutlet, q.ID)
	if err != nil {
		return nil, errors.New("save the outlet first")
	}
	if q.Source != "tapo" && q.Source != "shelly" {
		return nil, errors.New("choose Tapo or Shelly")
	}
	if strings.ContainsAny(q.Username+q.Password, "\r\n\x00") || len(q.Username) > 256 || len(q.Password) > 256 {
		return nil, errors.New("invalid credentials")
	}
	next := o
	next.Source, next.Host, next.Index = q.Source, strings.TrimSpace(q.Host), strings.TrimSpace(q.Index)
	if q.Source == "tapo" {
		next.Index = ""
	}
	if _, err := channel(next); err != nil {
		return nil, err
	}
	user, pass := q.Username, q.Password
	if pass == "" {
		// Keep stored credentials only for the same device address.
		v, e := s.vault.Get(ctx, o.SecretID())
		if e != nil || o.Host != next.Host || o.Source != next.Source {
			return nil, errors.New("enter the plug's credentials")
		}
		if user, pass, e = tapo.ParseCredentials(v); e != nil {
			return nil, e
		}
	}
	if q.Source == "shelly" && user == "" {
		user = "admin"
	}
	var r PlugReading
	if s.demo {
		r = PlugReading{DeviceID: "DEMO-" + strings.ToUpper(o.ID), Model: map[string]string{"tapo": "P110M", "shelly": "SNPL-00112EU"}[q.Source], On: true}
	} else {
		if q.Source == "tapo" && (user == "" || pass == "") {
			return nil, errors.New("enter the Tapo app account email and password")
		}
		p, e := dial(ctx, next, user, pass)
		if e != nil {
			return nil, e
		}
		defer p.close()
		if r, e = p.read(ctx); e != nil {
			return nil, e
		}
	}
	all, err := store.List[model.Outlet](ctx, s.st, store.KindOutlet)
	if err != nil {
		return nil, err
	}
	for _, a := range all {
		if a.ID != o.ID && a.SmartPlug() && a.DeviceID == r.DeviceID {
			return nil, errors.New("this plug is already mapped as outlet " + a.Name)
		}
	}
	if next.DeviceID != r.DeviceID || next.Host != o.Host || next.Source != o.Source || next.Index != o.Index {
		next.Commissioned, next.CutEnabled = false, false
	}
	next.DeviceID, next.Model, next.ReportedSwitchable = r.DeviceID, r.Model, true
	next.NUTSourceID, next.UPS = "", ""
	if err := s.vault.Put(ctx, o.SecretID(), "Smart plug "+o.Name, tapo.Credentials(user, pass)); err != nil {
		return nil, err
	}
	if err := s.st.Put(ctx, store.KindOutlet, o.ID, next); err != nil {
		return nil, err
	}
	s.dropPlug(o.ID)
	r.OutletID, r.At = o.ID, time.Now()
	s.plugs.mu.Lock()
	s.plugs.readings[o.ID] = r
	s.plugs.mu.Unlock()
	s.event(ctx, o.ID, model.SevNotice, "outlet.config", "Connected smart plug "+r.Model+" to outlet "+o.Name)
	return map[string]any{"outlet": next, "reading": r}, nil
}

var _ engine.OutletMeter = (*Service)(nil)

// supportedPlugs lists the plug families the UI offers.
var supportedPlugs = []map[string]string{
	{"source": "tapo", "label": "TP-Link Tapo (P100, P105, P110, P110M, P115)", "credentials": "Tapo app account email and password"},
	{"source": "shelly", "label": "Shelly Gen2+ (Plus Plug, Plug S Gen3, Plus 1PM, Pro)", "credentials": "Device password, if authentication is enabled"},
}

// CheckRoutine uses cached telemetry only. Switching still performs its own
// independent identity, load, mains and authorization checks at execution.
func (s *Service) CheckRoutine(d model.Domain, o model.Outlet) error {
	s.mu.RLock()
	online := aggregate(d, s.readings, time.Now()).Online
	s.mu.RUnlock()
	if len(d.UPS) > 0 && !online {
		return errors.New("Wait for fresh UPS readings on mains power.")
	}
	r, ok := s.plugReadings()[o.ID]
	if !ok || r.Error != "" || r.DeviceID != o.DeviceID || time.Since(r.At) > 2*time.Minute || !r.On {
		return errors.New("Check that the saved plug is connected, on and reporting.")
	}
	if r.Metered && r.PowerW <= 0 {
		return errors.New("The plug reads 0 W. Check that the running hosts are actually plugged into it.")
	}
	if o.StandbyMaxW > 0 && !r.Metered {
		return errors.New("The standby check needs a plug with a power meter.")
	}
	return nil
}
