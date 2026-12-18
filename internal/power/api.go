// SPDX-License-Identifier: Apache-2.0

package power

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/nut"
	"github.com/palermostest25/RackPilot/internal/store"
)

type request struct {
	Source   model.NUTSource    `json:"source"`
	Password string             `json:"password"`
	Remove   bool               `json:"remove"`
	ID       string             `json:"id"`
	UPS      string             `json:"ups"`
	Command  string             `json:"command"`
	Confirm  string             `json:"confirm"`
	Policy   model.OutagePolicy `json:"policy"`
	Managed  ManagedRequest     `json:"managed"`
	Plug     PlugRequest        `json:"plug"`
}

func (s *Service) Register(mux *http.ServeMux) {
	for _, action := range []string{"discover", "source", "command", "simulate", "managed", "history", "plug"} {
		method := "POST"
		if action == "history" {
			method = "GET"
		}
		mux.HandleFunc(method+" /api/v1/power/"+action, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			var req request
			var err error
			var value any
			if method == "POST" {
				dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
				dec.DisallowUnknownFields()
				if dec.Decode(&req) != nil || dec.Decode(&struct{}{}) != io.EOF {
					err = errors.New("invalid power request")
				}
			}
			if err == nil {
				ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
				defer cancel()
				switch action {
				case "history":
					q := r.URL.Query()
					hours, _ := strconv.Atoi(q.Get("hours"))
					if hours < 1 || hours > 24*60 {
						hours = 24
					}
					value, err = s.series(ctx, q.Get("source"), q.Get("metric"), hours)
				case "discover":
					value, err = s.discover(ctx, req.Source)
				case "source":
					value, err = s.saveSource(ctx, req)
				case "command":
					err = s.manual(ctx, req.ID, req.UPS, req.Command, req.Confirm)
				case "simulate":
					value, err = simulate(req.Policy)
				case "managed":
					value, err = s.managed(ctx, req.Managed)
				case "plug":
					value, err = s.connectPlug(ctx, req.Plug)
				}
			}
			if err != nil {
				w.WriteHeader(400)
				value = map[string]string{"error": err.Error()}
			}
			if value == nil {
				value = map[string]bool{"ok": true}
			}
			_ = json.NewEncoder(w).Encode(value)
		})
	}
}
func (s *Service) discover(ctx context.Context, n model.NUTSource) ([]nut.UPSInfo, error) {
	if s.demo {
		return []nut.UPSInfo{{Name: "rack", Desc: "Simulated UPS"}}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cfg, e := endpoint(ctx, n)
	if e != nil {
		return nil, e
	}
	c := nut.NewClient(cfg)
	defer c.Close()
	list, e := c.ListUPS(ctx)
	if e != nil {
		return nil, errors.New("cannot list UPS devices. Check listener, STARTTLS certificate, pin and permissions")
	}
	return list, nil
}
func (s *Service) saveSource(ctx context.Context, q request) (any, error) {
	s.commands.Lock()
	defer s.commands.Unlock()
	n := q.Source
	old := model.NUTSource{}
	if n.ID != "" {
		var e error
		old, e = store.Get[model.NUTSource](ctx, s.st, store.KindUPSSource, n.ID)
		if e != nil {
			return nil, errors.New("source no longer exists")
		}
		inv, e := engine.LoadInventory(ctx, s.st)
		if e != nil {
			return nil, e
		}
		for _, d := range inv.Domains {
			for _, u := range d.UPS {
				if u.SourceID == n.ID && (q.Remove || d.OutageArmed || !slices.Contains(n.UPS, u.UPS)) {
					return nil, errors.New("disarm and detach affected power domains first")
				}
			}
		}
		for _, o := range inv.Outlets {
			if o.NUTSourceID == n.ID && (q.Remove || o.Commissioned || !slices.Contains(n.UPS, o.UPS)) {
				return nil, errors.New("decommission or detach affected outlets first")
			}
		}
		if q.Remove {
			if e = s.st.Delete(ctx, store.KindUPSSource, n.ID); e != nil {
				return nil, e
			}
			s.invalidate(n.ID)
			s.event(ctx, n.ID, model.SevNotice, "ups.removed", "Removed NUT source")
			return nil, s.vault.Delete(ctx, n.SecretID())
		}
	} else {
		all, e := s.sources(ctx)
		if e != nil {
			return nil, e
		}
		if len(all) >= 32 || q.Remove {
			return nil, errors.New("invalid source or 32 source limit reached")
		}
		n.ID = store.NewID("nut")
	}
	if strings.TrimSpace(n.Name) == "" || len(n.Name) > 100 || len(n.UPS) < 1 || len(n.UPS) > 16 || n.PollSec != 0 && (n.PollSec < 2 || n.PollSec > 120) {
		return nil, errors.New("provide a source name, 1–16 UPS names and poll interval 2–120 s or 0 for default")
	}
	if !s.demo {
		if _, e := endpoint(ctx, n); e != nil {
			return nil, e
		}
	}
	for i, name := range n.UPS {
		if !nut.ValidName(name) || slices.Contains(n.UPS[:i], name) {
			return nil, errors.New("invalid or duplicate UPS name")
		}
	}
	n.Managed = false
	n.HasSecret = false
	if n.Username != "" {
		if !nut.ValidName(n.Username) || strings.ContainsAny(q.Password, "\r\n\x00") || len(q.Password) > 512 {
			return nil, errors.New("invalid command credentials")
		}
		if q.Password == "" {
			if !old.HasSecret || old.Username != n.Username || old.Host != n.Host || old.Port != n.Port || old.TLS != n.TLS || old.PinSHA256 != n.PinSHA256 {
				return nil, errors.New("enter a new password for changed credentials or endpoint")
			}
		} else {
			if old.HasSecret && (old.Host != n.Host || old.Port != n.Port || old.TLS != n.TLS || old.PinSHA256 != n.PinSHA256) {
				return nil, errors.New("clear the previous credentials before changing endpoint")
			}
			if e := s.vault.Put(ctx, n.SecretID(), "NUT command account", q.Password); e != nil {
				return nil, e
			}
		}
		n.HasSecret = true
	}
	if e := s.st.Put(ctx, store.KindUPSSource, n.ID, n); e != nil {
		return nil, e
	}
	if !n.HasSecret && old.HasSecret {
		if e := s.vault.Delete(ctx, n.SecretID()); e != nil {
			return nil, e
		}
	}
	s.invalidate(n.ID)
	s.event(ctx, n.ID, model.SevNotice, "ups.config", "NUT source saved")
	return n, nil
}
func simulate(p model.OutagePolicy) (any, error) {
	if e := p.Validate(); e != nil {
		return nil, e
	}
	now := time.Now()
	j := engine.DomainState{State: engine.OSOnline}
	in := engine.PowerInput{Fresh: true, OnBattery: true, ChargeValid: true, Charge: 100, RuntimeValid: true, Runtime: 90000}
	var out []map[string]any
	run := func(sec int) {
		var eff []engine.Effect
		j, eff = engine.StepOutage(j, in, p, now.Add(time.Duration(sec)*time.Second))
		out = append(out, map[string]any{"seconds": sec, "state": j.State, "effects": eff})
		if j.State == engine.OSPrepare {
			j.JobID = "simulation"
			in.JobIssued = true
			in.JobState = engine.JobCompleted
		}
	}
	end := p.DebounceSec + p.GraceSec
	if p.MaxOutageSec > 0 {
		end = min(end, p.MaxOutageSec)
	}
	end = max(end, p.DebounceSec)
	run(0)
	run(p.DebounceSec)
	run(end)
	run(end + 1)
	in.OnBattery = false
	in.Online = true
	run(end + 2)
	run(end + 3 + p.RecoveryStableSec)
	return out, nil
}
