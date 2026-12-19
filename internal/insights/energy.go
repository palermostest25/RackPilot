// SPDX-License-Identifier: Apache-2.0

package insights

import (
	"context"
	"errors"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// Start-day semantics for overnight periods. First matching period wins.
type rates [7 * 1440]float64

func prices(t model.Tariff) (*rates, error) {
	if err := t.Validate(); err != nil {
		return nil, err
	}
	if len(t.TOU) > 32 || math.IsNaN(t.FlatPerKWh) || t.FixedDaily > 1e6 {
		return nil, errors.New("invalid tariff or too many rate periods")
	}
	var r rates
	for i := range r {
		r[i] = t.FlatPerKWh
	}
	for i := len(t.TOU) - 1; i >= 0; i-- {
		p := t.TOU[i]
		a, _ := model.ParseHHMM(p.From)
		b, _ := model.ParseHHMM(p.To)
		if a == b || p.Days == [7]bool{} {
			return nil, errors.New("select rate days and distinct times")
		}
		if b < a {
			b += 1440
		}
		for d, on := range p.Days {
			if on {
				for m := a; m < b; m++ {
					r[(d*1440+m)%len(r)] = p.Rate
				}
			}
		}
	}
	if t.Free {
		r = rates{}
	}
	return &r, nil
}
func (r *rates) at(t time.Time) float64 { return r[int(t.Weekday())*1440+t.Hour()*60+t.Minute()] }

type window struct{ from, to time.Time }
type estimate struct {
	Baseline  float64  `json:"baseline"`
	Scheduled float64  `json:"scheduled"`
	Saved     float64  `json:"saved"`
	Cost      float64  `json:"cost"`
	SavedCost float64  `json:"saved_cost"`
	Percent   *float64 `json:"percent"`
}

func (a *estimate) add(b estimate) {
	a.Baseline += b.Baseline
	a.Scheduled += b.Scheduled
	a.Cost += b.Cost
	a.SavedCost += b.SavedCost
	a.Saved = a.Baseline - a.Scheduled
	if a.Baseline > 0 {
		p := 100 * a.Saved / a.Baseline
		a.Percent = &p
	}
}

type device struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Source  string    `json:"source"`
	Updated time.Time `json:"updated"`
	Watts   float64   `json:"watts"`
	Standby float64   `json:"standby"`
	Off     float64   `json:"off"`
	estimate
}

// Accumulate a price integral once per report, so overlapping schedules and
// repeated DST hours cost exactly once even for a large fleet.
type horizon struct {
	start, end time.Time
	integral   []float64
}

func period(start, end time.Time, r *rates) horizon {
	h := horizon{start, end, make([]float64, int(end.Sub(start)/time.Minute)+1)}
	for i := 1; i < len(h.integral); i++ {
		h.integral[i] = h.integral[i-1] + r.at(start.Add(time.Duration(i-1)*time.Minute))/60
	}
	return h
}
func (h horizon) price(t time.Time) float64 {
	i := int(t.Sub(h.start) / time.Minute)
	return h.integral[max(0, min(i, len(h.integral)-1))]
}
func (h horizon) calculate(on, standby, baseline float64, windows []window) (estimate, float64, error) {
	if !(on > 0 && on <= 20000 && standby >= 0 && standby <= on && baseline >= 0 && baseline <= 20000 && h.end.After(h.start)) {
		return estimate{}, 0, errors.New("check watts and reporting dates")
	}
	sort.Slice(windows, func(i, j int) bool { return windows[i].from.Before(windows[j].from) })
	var off, discount float64
	cursor := h.start
	for _, w := range windows {
		if w.from.Before(cursor) {
			w.from = cursor
		}
		if w.to.After(h.end) {
			w.to = h.end
		}
		if !w.to.After(w.from) {
			continue
		}
		off += w.to.Sub(w.from).Hours()
		discount += h.price(w.to) - h.price(w.from)
		cursor = w.to
	}
	hours := h.end.Sub(h.start).Hours()
	cost := (on*h.price(h.end) - (on-standby)*discount) / 1000
	var result estimate
	result.add(estimate{Baseline: baseline * hours / 1000, Scheduled: (on*(hours-off) + standby*off) / 1000, Cost: cost, SavedCost: baseline*h.price(h.end)/1000 - cost})
	return result, off, nil
}

type profile struct {
	ControllerSite string             `json:"controller_site"`
	Overhead       map[string]float64 `json:"overhead"`
}
type report struct {
	estimate
	Devices []device     `json:"devices"`
	Missing []string     `json:"missing"`
	Days    int          `json:"days"`
	Start   string       `json:"start"`
	End     string       `json:"end"`
	Zone    string       `json:"zone"`
	Fixed   float64      `json:"fixed"`
	Tariff  model.Tariff `json:"tariff"`
	History []reading    `json:"history"`
	Meters  []reading    `json:"meters"`
}

func (s *Service) tariff(ctx context.Context, site model.Site) (model.Tariff, *time.Location, error) {
	loc := s.cfg.Location()
	if site.Timezone != "" {
		var err error
		loc, err = time.LoadLocation(site.Timezone)
		if err != nil {
			return model.Tariff{}, nil, err
		}
	}
	id := site.TariffID
	if id == "" {
		id = s.cfg.String("energy.default_tariff")
	}
	if id == "" {
		return model.Tariff{Name: "Suggested only", Currency: s.cfg.String("general.currency"), FlatPerKWh: 0.3326}, loc, nil
	}
	t, err := store.Get[model.Tariff](ctx, s.st, store.KindTariff, id)
	return t, loc, err
}
func (s *Service) forecast(ctx context.Context, siteID, group, span, date, scenario string) (report, error) {
	var out report
	inv, err := engine.LoadInventory(ctx, s.st)
	if err != nil {
		return out, err
	}
	site, ok := inv.Sites[siteID]
	if !ok && siteID != "" {
		return out, errors.New("unknown site")
	}
	t, loc, err := s.tariff(ctx, site)
	if err != nil {
		return out, errors.New("check site timezone and tariff")
	}
	r, err := prices(t)
	if err != nil {
		return out, err
	}
	if date == "" {
		date = time.Now().In(loc).Format(time.DateOnly)
	}
	start, err := time.ParseInLocation(time.DateOnly, date, loc)
	if err != nil || start.Year() < 1970 || start.Year() > 2200 {
		return out, errors.New("invalid start date")
	}
	var end time.Time
	switch span {
	case "day":
		end = start.AddDate(0, 0, 1)
	case "year":
		end = time.Date(start.Year()+1, 1, 1, 0, 0, 0, 0, loc)
		start = end.AddDate(-1, 0, 0)
	case "month", "":
		if s.cfg.String("energy.month_mode") == "30d" {
			end = start.AddDate(0, 0, 30)
		} else {
			start = time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, loc)
			end = start.AddDate(0, 1, 0)
		}
	default:
		days, e := strconv.Atoi(span)
		if e != nil || days < 1 || days > 366 {
			return out, errors.New("use a 1–366 day billing period")
		}
		end = start.AddDate(0, 0, days)
	}
	out.Start = start.Format(time.DateOnly)
	out.End = end.Format(time.DateOnly)
	out.Zone = loc.String()
	out.Tariff = t
	for d := start; d.Before(end); d = d.AddDate(0, 0, 1) {
		out.Days++
	}
	if group == "" && !t.Free {
		out.Fixed = t.FixedDaily * float64(out.Days)
	}
	rules, err := store.List[model.Schedule](ctx, s.st, store.KindSchedule)
	if err != nil {
		return out, err
	}
	overrides, err := s.overrides(ctx)
	if err != nil {
		return out, err
	}
	blocks := map[string][]window{}
	for _, rule := range rules {
		if !rule.Enabled || scenario != "" && scenario != rule.ID {
			continue
		}
		ids := inv.Expand(rule.Targets)
		if !rule.StartEnabled {
			out.Missing = append(out.Missing, rule.Name+" has no paired startup and is excluded")
			continue
		}
		downs := map[string]time.Time{}
		for _, o := range engine.Occurrences(rule, s.cfg.Location(), start.AddDate(0, 0, -2), end) {
			if o.Skipped != "" || overrides[o.Key] == "skip" {
				continue
			}
			if o.Kind == "shutdown" {
				if due, err := time.Parse(time.RFC3339, overrides[o.Key]); err == nil {
					downs[o.Date] = due
					continue
				}
				delay, _ := strconv.Atoi(overrides[o.Key])
				downs[o.Date] = o.At.Add(time.Duration(delay) * time.Minute)
				continue
			}
			d, ok := downs[o.Date]
			if !ok || !o.At.After(d) {
				continue
			}
			for _, id := range ids {
				sys := inv.Systems[id]
				if sys.SiteID == siteID && !sys.Paused(d) && !sys.AlwaysOn && !sys.ScheduleExcluded && !sys.ControlPlane && !inv.Domains[sys.DomainID].AlwaysOn {
					blocks[id] = append(blocks[id], window{d, o.At})
				}
			}
		}
	}
	h := period(start, end, r)
	selected := map[string]bool{}
	if group != "" {
		for _, id := range inv.Expand(model.Targets{Groups: []string{group}}) {
			selected[id] = true
		}
	}
	for _, id := range inv.SortedIDs() {
		sys := inv.Systems[id]
		if sys.SiteID != siteID || group != "" && !selected[id] || sys.Kind == model.KindGuest {
			continue
		}
		e, off, err := h.calculate(sys.WattsOn, sys.WattsStandby, sys.WattsOn, blocks[id])
		if err != nil {
			out.Missing = append(out.Missing, sys.Name+" needs valid on and standby watts")
			continue
		}
		out.Devices = append(out.Devices, device{id, sys.Name, sys.WattsSource, sys.UpdatedAt, sys.WattsOn, sys.WattsStandby, off, e})
		out.add(e)
	}
	p, _ := store.Get[profile](ctx, s.st, "energy", "profile")
	if group == "" {
		extra := func(name string, w, base float64) {
			if w > 0 {
				e, _, _ := h.calculate(w, w, base, nil)
				out.Devices = append(out.Devices, device{Name: name, Source: "manual", Watts: w, Standby: w, estimate: e})
				out.add(e)
			}
		}
		w := p.Overhead[siteID]
		extra("UPS overhead", w, w)
		if p.ControllerSite == siteID {
			extra("Incremental controller", s.cfg.Float("general.controller_watts"), 0)
		}
	}
	out.History, err = s.history(ctx, out.Start, out.End, siteID, group, inv, t.Currency)
	if err == nil && group == "" {
		out.Meters, err = s.meters(ctx, siteID, start, end)
	}
	return out, err
}
