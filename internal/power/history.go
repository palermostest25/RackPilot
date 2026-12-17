// SPDX-License-Identifier: Apache-2.0

package power

import (
	"context"
	"database/sql"
	"github.com/palermostest25/RackPilot/internal/nut"
	"time"
)

type bucket struct {
	source, metric string
	ts             int64
}
type point struct {
	TS  int64   `json:"ts"`
	Avg float64 `json:"avg"`
	Min float64 `json:"min"`
	Max float64 `json:"max"`
	N   int     `json:"n"`
}
type history map[bucket]point

func (h history) add(key string, r nut.Snapshot) {
	watts := "watts"
	if r.RealPowerSource != "reported" {
		watts = "estimated_watts"
	}
	for metric, num := range map[string]nut.Num{"charge": r.Charge, "runtime": r.Runtime, "load": r.Load, watts: r.RealPower, "va": r.ApparentPower, "input_voltage": r.InputVoltage, "output_voltage": r.OutputVoltage, "temperature": r.Temperature} {
		if !num.Valid {
			continue
		}
		b := bucket{key, metric, r.At.Unix() / 60 * 60}
		p := h[b]
		if p.N == 0 {
			if len(h) >= 65536 {
				continue
			}
			p.Min = num.V
			p.Max = num.V
		}
		p.N++
		p.Avg += (num.V - p.Avg) / float64(p.N)
		p.Min = min(p.Min, num.V)
		p.Max = max(p.Max, num.V)
		h[b] = p
	}
}
func (s *Service) flush(ctx context.Context, now time.Time) error {
	err := s.st.Tx(ctx, func(tx *sql.Tx) error {
		for _, period := range []string{"minute", "hour"} {
			table := "telemetry_" + period
			stmt, e := tx.PrepareContext(ctx, "INSERT INTO "+table+` (source,metric,ts,avg,min,max,n) VALUES(?,?,?,?,?,?,?) ON CONFLICT(source,metric,ts) DO UPDATE SET avg=(avg*n+excluded.avg*excluded.n)/(n+excluded.n), min=min(min,excluded.min),max=max(max,excluded.max),n=n+excluded.n`)
			if e != nil {
				return e
			}
			defer stmt.Close()
			for k, p := range s.history {
				ts := k.ts
				if period == "hour" {
					ts = ts / 3600 * 3600
				}
				if _, e = stmt.ExecContext(ctx, k.source, k.metric, ts, p.Avg, p.Min, p.Max, p.N); e != nil {
					return e
				}
			}
			before := now.AddDate(0, 0, -s.cfg.Int("retention."+period+"_days")).Unix()
			if _, e = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE ts<?", before); e != nil {
				return e
			}
		}
		return nil
	})
	if err == nil {
		clear(s.history)
	}
	return err
}
func (s *Service) series(ctx context.Context, key, metric string, hours int) ([]point, error) {
	table := "telemetry_minute"
	if hours > 24 {
		table = "telemetry_hour"
	}
	rows, e := s.st.DB.QueryContext(ctx, "SELECT ts,avg,min,max,n FROM "+table+" WHERE source=? AND metric=? AND ts>=? ORDER BY ts DESC LIMIT 1500", key, metric, time.Now().Unix()-int64(hours)*3600)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []point{}
	for rows.Next() {
		var p point
		if e = rows.Scan(&p.TS, &p.Avg, &p.Min, &p.Max, &p.N); e != nil {
			return nil, e
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
