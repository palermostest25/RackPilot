// SPDX-License-Identifier: Apache-2.0

package power

import (
	"context"
	"errors"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/nut"
	"github.com/palermostest25/RackPilot/internal/store"
)

var indexRE = regexp.MustCompile("^[1-9][0-9]{0,4}$")

func bank(r nut.Snapshot, index string) (string, bool) {
	if !indexRE.MatchString(index) {
		return "unknown", false
	}
	status := strings.ToLower(r.Vars["outlet."+index+".status"])
	if status != "on" && status != "off" {
		return "unknown", false
	}
	for _, o := range r.Outlets {
		if o.Index == index && o.Switchable && o.HasOn && o.HasOff {
			return status, true
		}
	}
	return status, false
}
func (s *Service) read(ctx context.Context, id, name string) (model.NUTSource, nut.Snapshot, error) {
	n, e := store.Get[model.NUTSource](ctx, s.st, store.KindUPSSource, id)
	if e != nil || !slices.Contains(n.UPS, name) {
		return n, nut.Snapshot{}, errors.New("UPS is not configured")
	}
	n.UPS = []string{name}
	readings, e := s.sample(ctx, n)
	if e != nil || len(readings) != 1 || !readings[0].Connected {
		return n, nut.Snapshot{}, errors.New("fresh UPS response required")
	}
	return n, readings[0], nil
}
func (s *Service) State(ctx context.Context, o model.Outlet) (string, error) {
	if o.SmartPlug() {
		return s.plugState(ctx, o)
	}
	if o.Source != "nut" {
		return "unknown", errors.New("outlet has no NUT status")
	}
	_, r, e := s.read(ctx, o.NUTSourceID, o.UPS)
	if e != nil {
		return "unknown", e
	}
	state, _ := bank(r, o.Index)
	return state, nil
}
func (s *Service) Off(ctx context.Context, o model.Outlet) error { return s.switchBank(ctx, o, "off") }
func (s *Service) On(ctx context.Context, o model.Outlet) error  { return s.switchBank(ctx, o, "on") }
func (s *Service) switchBank(ctx context.Context, o model.Outlet, want string) error {
	s.commands.Lock()
	defer s.commands.Unlock()
	saved, e := store.Get[model.Outlet](ctx, s.st, store.KindOutlet, o.ID)
	if e != nil || saved != o || (o.Source != "nut" && !o.SmartPlug()) || !o.Commissioned || !o.CutEnabled || o.AlwaysOn || !s.ex.Armed() {
		return errors.New("outlet is protected, changed or not armed")
	}
	d, e := store.Get[model.Domain](ctx, s.st, store.KindDomain, o.DomainID)
	if e != nil || d.AlwaysOn || (!o.SmartPlug() && !slices.Contains(d.UPS, model.UPSRef{SourceID: o.NUTSourceID, UPS: o.UPS})) {
		return errors.New("outlet requires a matching controllable domain")
	}
	if o.SmartPlug() && o.DeviceID == "" {
		return errors.New("connect the smart plug first")
	}
	all, e := store.List[model.Outlet](ctx, s.st, store.KindOutlet)
	if e != nil {
		return e
	}
	for _, a := range all {
		if a.ID == o.ID {
			continue
		}
		if o.SmartPlug() && a.SmartPlug() && (a.DeviceID == o.DeviceID || a.Host == o.Host && a.Index == o.Index) {
			return errors.New("another outlet is bound to the same plug")
		}
		if !o.SmartPlug() && a.NUTSourceID == o.NUTSourceID && a.UPS == o.UPS && a.Index == o.Index {
			return errors.New("duplicate bank mapping")
		}
	}
	systems, e := store.List[model.System](ctx, s.st, store.KindSystem)
	if e != nil {
		return e
	}
	count := 0
	for _, a := range systems {
		if slices.Contains(a.OutletIDs, o.ID) {
			count++
			if a.ControlPlane || a.AlwaysOn || a.DomainID != d.ID {
				return errors.New("protected or cross-domain load on outlet")
			}
		}
	}
	if count == 0 {
		return errors.New("map every load before enabling the outlet")
	}
	if o.SmartPlug() {
		return s.switchPlug(ctx, o, d, want)
	}
	n, r, e := s.read(ctx, o.NUTSourceID, o.UPS)
	if e != nil {
		return e
	}
	state, ok := bank(r, o.Index)
	if !ok || !r.Status.Online || r.Status.OnBattery || r.Status.FSD || r.Status.LowBattery || r.Status.Off {
		return errors.New("requires verified on/off commands, switchable status and healthy mains")
	}
	if state == want {
		return nil
	}
	if s.demo {
		s.mu.Lock()
		s.simulated[n.ID+"/"+o.UPS+"/"+o.Index] = want
		s.mu.Unlock()
		return nil
	}
	return s.send(ctx, n, r, "outlet."+o.Index+".load."+want)
}
func (s *Service) send(ctx context.Context, n model.NUTSource, r nut.Snapshot, cmd string) error {
	if s.demo {
		return errors.New("manual UPS commands unavailable in demo")
	}
	if !slices.ContainsFunc(r.Commands, func(c nut.CommandInfo) bool { return c.Name == cmd }) {
		return errors.New("command not advertised by UPS")
	}
	c, e := endpoint(ctx, n)
	if e != nil {
		return e
	}
	host, _, _ := net.SplitHostPort(c.Addr)
	if !c.TLS && !net.ParseIP(host).IsLoopback() {
		return errors.New("remote writes require verified STARTTLS")
	}
	c.Username = n.Username
	c.Password, e = s.vault.Get(ctx, n.SecretID())
	if e != nil || c.Username == "" || c.Password == "" {
		return errors.New("configure separate command credentials")
	}
	client := nut.NewClient(c)
	defer client.Close()
	s.event(ctx, n.ID, model.SevWarning, "ups.command", "Requesting "+cmd+" on "+r.UPS)
	if e = client.InstCmd(ctx, r.UPS, cmd, ""); e != nil {
		return errors.New("command outcome unknown. Check NUT permissions and actual UPS state before any retry")
	}
	return nil
}
func (s *Service) manual(ctx context.Context, id, name, cmd, confirm string) error {
	s.commands.Lock()
	defer s.commands.Unlock()
	if confirm != name+" "+cmd {
		return errors.New("type the UPS name and command exactly")
	}
	switch cmd {
	case "beeper.enable", "beeper.disable", "test.battery.start.quick", "test.battery.stop":
	default:
		return errors.New("command is not permitted")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	n, r, e := s.read(ctx, id, name)
	if e != nil {
		return e
	}
	if cmd == "test.battery.start.quick" && (!r.Status.Online || r.Status.OnBattery || r.Status.LowBattery || r.Status.Overload || r.Status.ReplaceBatt || r.Status.FSD || r.Status.Off || !r.Charge.Valid || r.Charge.V < 95) {
		return errors.New("requires healthy mains and at least 95% battery")
	}
	return s.send(ctx, n, r, cmd)
}
