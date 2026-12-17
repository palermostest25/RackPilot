// SPDX-License-Identifier: Apache-2.0

package insights

import (
	"math"
	"testing"
	"testing/quick"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/settings"
	"github.com/palermostest25/RackPilot/internal/store"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func closeTo(t *testing.T, v, w float64) {
	t.Helper()
	if math.Abs(v-w) > 1e-7 || math.IsNaN(v) {
		t.Fatalf("got %v, want %v", v, w)
	}
}
func fixture(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	_, err := store.InitDataDir(dir)
	check(t, err)
	st, err := store.Open(t.Context(), dir, store.Options{})
	check(t, err)
	t.Cleanup(func() { _ = st.Close() })
	v, err := secrets.New(st, make([]byte, 32))
	check(t, err)
	b := events.New(st)
	cfg, err := settings.New(t.Context(), st)
	check(t, err)
	sc := &engine.Scheduler{St: st, Bus: b, Loc: cfg.Location, Ex: engine.NewExecutor(st, b, nil, &engine.Observer{})}
	return New(st, v, b, cfg, sc, false)
}
func TestForecast(t *testing.T) {
	s := fixture(t)
	ctx := t.Context()
	put := func(kind, id string, v any) { check(t, s.st.Put(ctx, kind, id, v)) }
	for _, id := range []string{"a", "b", "guest"} {
		sys := model.System{ID: id, Name: id, WattsOn: 130, WattsStandby: 5, GroupIDs: []string{"g"}}
		if id == "guest" {
			sys.Kind = model.KindGuest
		}
		put(store.KindSystem, id, sys)
	}
	for _, id := range []string{"one", "overlap"} {
		put(store.KindSchedule, id, model.Schedule{ID: id, Days: [7]bool{true, true, true, true, true, true, true}, Enabled: true, ShutdownAt: "22:00", StartEnabled: true, StartAt: "06:00", Targets: model.Targets{Groups: []string{"g"}}})
	}
	r, err := s.forecast(ctx, "", "", "30", "2026-06-01", "")
	check(t, err)
	if len(r.Devices) != 2 {
		t.Fatal("guest counted or missing physical systems", r)
	}
	closeTo(t, r.Devices[0].Saved, 30)
	closeTo(t, r.Devices[0].SavedCost, 9.978)
	closeTo(t, r.SavedCost, 19.956)
	_, err = s.cfg.Update(ctx, map[string]any{"general.controller_watts": 5.0})
	check(t, err)
	r, err = s.forecast(ctx, "", "", "30", "2026-06-01", "")
	check(t, err)
	closeTo(t, r.Saved, 56.4)
	check(t, engine.SetOverride(ctx, s.st, engine.OvSkip, engine.OccKey("one", "2026-06-02", "shutdown"), "skip", "operator"))
	r, err = s.forecast(ctx, "", "g", "30", "2026-06-01", "one")
	check(t, err)
	closeTo(t, r.Saved, 58)
	if _, err = s.forecast(ctx, "", "", "0", "", ""); err == nil {
		t.Fatal("zero days accepted")
	}
}
func TestDSTAndMidnight(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	check(t, err)
	p := model.TOUPeriod{From: "22:00", To: "06:00", Rate: 2}
	p.Days[6] = true
	tariff := model.Tariff{Currency: "AUD", FlatPerKWh: 1, TOU: []model.TOUPeriod{p}}
	rates, err := prices(tariff)
	check(t, err)
	for _, tc := range []struct {
		date  string
		hours float64
	}{{"2026-03-08", 23}, {"2026-11-01", 25}} {
		start, err := time.ParseInLocation(time.DateOnly, tc.date, loc)
		check(t, err)
		h := period(start, start.AddDate(0, 0, 1), rates)
		result, _, err := h.calculate(1000, 0, 1000, []window{{start.Add(-time.Hour), time.Date(start.Year(), start.Month(), start.Day(), 6, 0, 0, 0, loc)}})
		check(t, err)
		closeTo(t, result.Baseline, tc.hours)
		closeTo(t, result.Cost, 18)
		closeTo(t, result.SavedCost, 2*(tc.hours-18))
	}
	tariff.Free = true
	rates, err = prices(tariff)
	check(t, err)
	closeTo(t, rates.at(time.Now()), 0)
	tariff.FlatPerKWh = -1
	if _, err := prices(tariff); err == nil {
		t.Fatal("negative tariff accepted")
	}
}
func TestIntervals(t *testing.T) {
	start := time.Unix(0, 0).UTC()
	h := period(start, start.Add(24*time.Hour), &rates{})
	for _, pair := range [][2]float64{{0, 0}, {-1, 0}, {1, -1}, {1, 2}, {math.NaN(), 1}} {
		if _, _, err := h.calculate(pair[0], pair[1], 0, nil); err == nil {
			t.Fatal("invalid watts accepted", pair)
		}
	}
	check(t, quick.Check(func(a, b, c, d uint16) bool {
		spans := []window{}
		var seen [1440]bool
		for _, pair := range [][2]uint16{{a, b}, {c, d}} {
			i, j := int(pair[0]%1440), int(pair[1]%1440)
			spans = append(spans, window{start.Add(time.Duration(i) * time.Minute), start.Add(time.Duration(j) * time.Minute)})
			for ; i < j; i++ {
				seen[i] = true
			}
		}
		n := 0
		for _, on := range seen {
			if on {
				n++
			}
		}
		e, hours, err := h.calculate(1000, 0, 1000, spans)
		return err == nil && math.Abs(hours*60-float64(n)) < 1e-8 && math.Abs(e.Saved-hours) < 1e-8
	}, nil))
}
func TestMetersSeparate(t *testing.T) {
	s := fixture(t)
	ctx := t.Context()
	check(t, s.st.Put(ctx, store.KindUPSSource, "u", model.NUTSource{ID: "u"}))
	_, err := s.st.DB.Exec("INSERT INTO telemetry_hour VALUES('u/rack','watts',?,450,450,450,50),('u/rack','va',?,900,900,900,50)", time.Now().Unix(), time.Now().Unix())
	check(t, err)
	r, err := s.forecast(ctx, "", "", "day", "", "")
	check(t, err)
	if len(r.Meters) != 1 || r.Scheduled != 0 || r.Percent != nil {
		t.Fatal("incorrect aggregate", r)
	}
	closeTo(t, r.Meters[0].KWh, .45)
}
