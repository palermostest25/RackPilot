// SPDX-License-Identifier: Apache-2.0

package insights

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

func (s *Service) overrides(ctx context.Context) (map[string]string, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT substr(key,length(kind)+2), CASE WHEN kind IN ('delay','early') THEN value ELSE 'skip' END FROM overrides WHERE kind IN ('delay','early','skip','missed')
 UNION ALL SELECT occurrence_key, CASE WHEN state='cancelled' THEN 'skip' ELSE strftime('%Y-%m-%dT%H:%M:%SZ',not_before/1000,'unixepoch') END FROM jobs WHERE kind='shutdown' AND occurrence_key LIKE 'sched:%' AND priority=?`, engine.PrioScheduled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		if m[k] != "skip" && (len(m[k]) < 20 || len(v) >= 20 || v == "skip") {
			m[k] = v
		}
	}
	return m, rows.Err()
}

type reading struct {
	Day       string  `json:"day"`
	ID        string  `json:"id"`
	Source    string  `json:"source"`
	KWh       float64 `json:"kwh"`
	Cost      float64 `json:"cost"`
	SavedCost float64 `json:"saved_cost"`
	Hours     float64 `json:"hours"`
	Samples   int     `json:"samples"`
}

func scope(site, id, currency string) string {
	b, _ := json.Marshal([3]string{site, id, currency})
	return string(b)
}

// Sample fresh observations only. Never bridge a restart or a long gap.
// Retain the actual rate at collection time, including changes mid-day.
func (s *Service) sample(ctx context.Context, from, to time.Time) error {
	if !to.After(from) || to.Sub(from) > s.cfg.Duration("telemetry.flush_sec", time.Second)+time.Minute {
		return nil
	}
	inv, err := engine.LoadInventory(ctx, s.st)
	if err != nil {
		return err
	}
	maxAge := 2 * s.cfg.Duration("telemetry.inventory_poll_sec", time.Second)
	type bucket struct{ key, day string }
	batch := map[bucket]reading{}
	sites := map[string]model.Site{"": {}}
	for k, v := range inv.Sites {
		sites[k] = v
	}
	for siteID, site := range sites {
		t, loc, err := s.tariff(ctx, site)
		if err != nil {
			continue
		}
		r, err := prices(t)
		if err != nil {
			continue
		}
		for id, sys := range inv.Systems {
			if sys.SiteID != siteID || sys.Kind == model.KindGuest || sys.WattsOn <= 0 {
				continue
			}
			obs, ok := s.sc.Ex.Obs.Cached(id)
			if !ok || to.Before(obs.At) || to.Sub(obs.At) > maxAge {
				continue
			}
			watts := sys.WattsOn
			switch obs.State {
			case model.StateOff:
				if !obs.Trusted {
					continue
				}
				watts = sys.WattsStandby
			case model.StateReady, model.StateOn, model.StateBooting, model.StateStopping:
			default:
				continue
			}
			key := scope(siteID, id, t.Currency)
			for a := from.In(loc); a.Before(to); {
				b := a.Truncate(time.Minute).Add(time.Minute)
				if b.After(to) {
					b = to
				}
				k := bucket{key, a.Format(time.DateOnly)}
				v := batch[k]
				hours := b.Sub(a).Hours()
				v.Hours += hours
				v.KWh += watts * hours / 1000
				v.Cost += watts * hours * r.at(a) / 1000
				v.SavedCost += (sys.WattsOn - watts) * hours * r.at(a) / 1000
				batch[k] = v
				a = b.In(loc)
			}
		}
	}
	if len(batch) == 0 {
		return nil
	}
	return s.st.Tx(ctx, func(tx *sql.Tx) error {
		for k, v := range batch {
			for kind, pair := range map[string][2]float64{"state": {v.KWh, v.Cost}, "coverage": {v.Hours, v.SavedCost}} {
				_, err := tx.ExecContext(ctx, `INSERT INTO energy_daily(scope,day,kind,kwh,cost) VALUES(?,?,?,?,?)
 ON CONFLICT(scope,day,kind) DO UPDATE SET kwh=kwh+excluded.kwh,cost=cost+excluded.cost`, k.key, k.day, kind, pair[0], pair[1])
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (s *Service) history(ctx context.Context, start, end, site, group string, inv *engine.Inventory, currency string) ([]reading, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT a.scope,a.day,a.kwh,a.cost,b.kwh,b.cost FROM energy_daily a JOIN energy_daily b ON a.scope=b.scope AND a.day=b.day WHERE a.day>=? AND a.day<? AND a.kind='state' AND b.kind='coverage' ORDER BY a.day DESC`, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []reading
	for rows.Next() {
		var key string
		var v reading
		var ids [3]string
		if err := rows.Scan(&key, &v.Day, &v.KWh, &v.Cost, &v.Hours, &v.SavedCost); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(key), &ids) != nil || ids[0] != site || ids[2] != currency {
			continue
		}
		v.ID = ids[1]
		v.Source = "state estimate"
		if group == "" || slices.Contains(inv.Systems[v.ID].GroupIDs, group) {
			out = append(out, v)
		}
	}
	return out, rows.Err()
}

// Independent UPS series. A populated hour is a sampled mean, not evidence of
// an uninterrupted hour of metering. Never fold these into inventory totals.
func (s *Service) meters(ctx context.Context, site string, from, to time.Time) ([]reading, error) {
	sources, err := store.List[model.NUTSource](ctx, s.st, store.KindUPSSource)
	if err != nil {
		return nil, err
	}
	var result []reading
	for _, src := range sources {
		if src.SiteID != site {
			continue
		}
		rows, err := s.st.DB.QueryContext(ctx, `SELECT source,metric,ts,avg,n FROM telemetry_hour WHERE substr(source,1,?)=? AND metric IN ('watts','estimated_watts') AND ts>=? AND ts<? ORDER BY source,metric,ts`, len(src.ID)+1, src.ID+"/", from.Unix(), to.Unix())
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, metric string
			var ts int64
			var avg float64
			var n int
			if err := rows.Scan(&id, &metric, &ts, &avg, &n); err != nil {
				rows.Close()
				return nil, err
			}
			day := time.Unix(ts, 0).In(from.Location()).Format(time.DateOnly)
			if len(result) == 0 || result[len(result)-1].ID != id || result[len(result)-1].Source != metric || result[len(result)-1].Day != day {
				result = append(result, reading{Day: day, ID: id, Source: metric})
			}
			v := &result[len(result)-1]
			v.Samples += n
			v.KWh += avg / 1000
			v.Hours++
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return result, nil
}
