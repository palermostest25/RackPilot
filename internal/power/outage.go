// SPDX-License-Identifier: Apache-2.0

package power

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/nut"
	"github.com/palermostest25/RackPilot/internal/store"
)

type journal struct {
	engine.DomainState
	Live     bool                        `json:"live"`
	ShedJob  string                      `json:"shed_job,omitempty"`
	Snapshot map[string]model.PowerState `json:"snapshot,omitempty"`
	Pending  engine.EffectKind           `json:"pending,omitempty"`
}

func aggregate(d model.Domain, readings map[string]nut.Snapshot, now time.Time) engine.PowerInput {
	in := engine.PowerInput{Online: len(d.UPS) > 0}
	allCharge := true
	for _, u := range d.UPS {
		r := readings[u.SourceID+"/"+u.UPS]
		st := r.Status
		if in.LastGood.IsZero() || r.LastGood.Before(in.LastGood) {
			in.LastGood = r.LastGood
		}
		if !r.Connected || r.Stale || now.Before(r.LastGood) || now.Sub(r.LastGood) > time.Duration(d.Policy.StaleAfterSec)*time.Second {
			in.Online = false
			continue
		}
		in.FSD = in.FSD || st.FSD
		in.LowBattery = in.LowBattery || st.LowBattery
		in.OnBattery = in.OnBattery || st.OnBattery || st.FSD || st.LowBattery
		in.Online = in.Online && st.Online && !st.Off && !st.OnBattery && !st.LowBattery && !st.FSD
		allCharge = allCharge && r.Charge.Valid
		if r.Charge.Valid && (!in.ChargeValid || r.Charge.V < in.Charge) {
			in.ChargeValid = true
			in.Charge = r.Charge.V
		}
		if r.Runtime.Valid && (!in.RuntimeValid || r.Runtime.V < in.Runtime) {
			in.RuntimeValid = true
			in.Runtime = r.Runtime.V
		}
	}
	if !in.OnBattery && !allCharge {
		in.ChargeValid = false
	}
	in.Fresh = in.Online || in.OnBattery
	return in
}
func (s *Service) reportError(ctx context.Context, err error) {
	if time.Since(s.lastError) < time.Minute {
		return
	}
	s.lastError = time.Now()
	s.event(ctx, "power", model.SevCritical, "ups.error", "Power evaluation failed. Check configuration and writable storage. "+err.Error())
}
func (s *Service) persist(ctx context.Context, d model.Domain, j journal, now time.Time) error {
	b, e := json.Marshal(j)
	if e != nil {
		return e
	}
	_, e = s.st.DB.ExecContext(ctx, `INSERT INTO domain_state(domain_id,state,data,updated_at) VALUES(?,?,?,?) ON CONFLICT(domain_id) DO UPDATE SET state=excluded.state,data=excluded.data,updated_at=excluded.updated_at`, d.ID, j.State, string(b), now.UnixMilli())
	if e != nil {
		return e
	}
	s.journals[d.ID] = j
	s.mu.Lock()
	s.states[d.ID] = j.DomainState
	s.mu.Unlock()
	return nil
}
func (s *Service) load(ctx context.Context, id string) (journal, error) {
	if j, ok := s.journals[id]; ok {
		return j, nil
	}
	var j journal
	var raw string
	err := s.st.DB.QueryRowContext(ctx, "SELECT data FROM domain_state WHERE domain_id=?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		j.DomainID = id
		return j, nil
	}
	if err != nil {
		return j, err
	}
	if err = json.Unmarshal([]byte(raw), &j); err != nil || j.DomainID != id {
		return j, errors.New("invalid power domain journal")
	}
	// Downtime never counts as stable mains.
	j.MainsSince = time.Time{}
	return j, nil
}
func (s *Service) advance(ctx context.Context, now time.Time) error {
	domains, err := store.List[model.Domain](ctx, s.st, store.KindDomain)
	if err != nil {
		s.mu.Lock()
		clear(s.domains)
		s.mu.Unlock()
		return err
	}
	var first error
	valid := make(map[string]model.Domain, len(domains))
	for _, d := range domains {
		if err = s.step(ctx, d, now); err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		valid[d.ID] = d
	}
	s.mu.Lock()
	s.domains = valid
	if first == nil {
		for id := range s.states {
			if _, ok := valid[id]; !ok {
				delete(s.journals, id)
				delete(s.states, id)
			}
		}
	}
	s.mu.Unlock()
	return first
}
func (s *Service) step(ctx context.Context, d model.Domain, now time.Time) error {
	cur, err := s.load(ctx, d.ID)
	if err != nil {
		return err
	}
	if !engine.ClockSane(now, cur.Since) {
		return errors.New("controller clock is unreliable")
	}
	s.mu.RLock()
	in := aggregate(d, s.readings, now)
	s.mu.RUnlock()
	// Right after start no poll has completed yet. Stay UNKNOWN (which still
	// blocks schedules) instead of raising a stale-telemetry alarm on every restart.
	if _, warm := s.journals[d.ID]; !warm && !in.Fresh && in.LastGood.IsZero() &&
		(cur.State == "" || cur.State == engine.OSUnknown || cur.State == engine.OSOnline || cur.State == engine.OSStale) &&
		now.Sub(s.started) < time.Duration(max(d.Policy.StaleAfterSec, 30))*time.Second {
		shown := cur.DomainState
		shown.State = engine.OSUnknown
		s.mu.Lock()
		s.states[d.ID] = shown
		s.mu.Unlock()
		return nil
	}
	live := d.OutageArmed && !d.AlwaysOn && (d.PolicyOwner == "coexist" || d.PolicyOwner == "rackpilot") && s.ex.Armed() && d.Policy.Validate() == nil
	j := cur
	if cur.OBSince.IsZero() && in.OnBattery {
		j.Live = live
	}
	j.Live = j.Live && live
	if j.Pending != "" {
		// A crash may have occurred between durable intent and linking the job.
		// Reattach by occurrence, never replay an ambiguous effect.
		existing, e := engine.JobByOccurrence(ctx, s.st, j.key())
		if e != nil {
			return e
		}
		if existing != nil {
			j.Snapshot = existing.Meta.Snapshot
			j.attach(existing.ID)
		} else {
			j.State = engine.OSBlocked
			j.LastReason = "Interrupted before job creation. Review Activity and reconcile manually."
			j.Pending = ""
			j.Live = false
			s.event(ctx, d.ID, model.SevCritical, "ups.interrupted", j.LastReason)
		}
		return s.persist(ctx, d, j, now)
	}
	for _, id := range []string{j.JobID, j.RecoveryJobID, j.ShedJob} {
		if id == "" {
			continue
		}
		job, e := engine.LoadJob(ctx, s.st, id)
		if e != nil {
			return e
		}
		isStart := id == j.RecoveryJobID
		if isStart {
			in.RecoveryJobState = job.State
		} else if id == j.JobID {
			in.JobState = job.State
			in.JobIssued = engine.IssuedAny(job) || job.State != engine.JobRunning
		}
		if job.State != engine.JobRunning && job.State != engine.JobPending {
			continue
		}
		if !j.Live || isStart && (!in.Online || in.OnBattery) {
			if e = s.ex.Abort(ctx, id, "power safety interlock"); e != nil && !errors.Is(e, engine.ErrStepState) {
				return e
			}
			continue
		}
		if job.Meta.Hold && in.Fresh {
			if !isStart && in.Online && !engine.IssuedAny(job) && d.Policy.CancelIfMainsReturns {
				continue
			}
			if isStart {
				if j.MainsSince.IsZero() {
					j.MainsSince = now
				}
				if now.Sub(j.MainsSince) < time.Duration(d.Policy.RecoveryStableSec)*time.Second || d.Policy.MinRechargePct > 0 && (!in.ChargeValid || in.Charge < d.Policy.MinRechargePct) {
					continue
				}
			}
			if e = s.ex.Release(ctx, id); e != nil {
				return e
			}
		}
	}
	if j.State == engine.OSPrepare && j.JobID == "" {
		in.JobState = engine.JobCompleted
	}
	policy := d.Policy
	if !j.Live || in.JobState == engine.JobBlocked || in.JobState == engine.JobFailed || in.JobState == engine.JobAborted || in.JobState == engine.JobCancelled {
		policy.RecoveryMode = "remain_off"
	}
	if j.State == engine.OSRecoveryDelay && j.JobID == "" && j.ShedJob == "" {
		policy.RecoveryMode = "remain_off"
	}
	// Do not consume a persisted stale-data failsafe until this process has observed the UPS.
	if _, warm := s.journals[d.ID]; !warm && !in.Fresh {
		policy.StaleIsOutage = false
	}
	next, effects := engine.StepOutage(j.DomainState, in, policy, now)
	j.DomainState = next
	if j.State == engine.OSOnline && cur.ShedJob != "" && cur.State == engine.OSOnBattery {
		j.State = engine.OSWaitingMains
		j.OBSince = cur.OBSince
		j.JobID = cur.ShedJob
		j.ShedJob = ""
	}
	var issue engine.Effect
	for _, effect := range effects {
		switch effect.Kind {
		case engine.EffCancelShutdown:
			if err = s.ex.Cancel(ctx, cur.JobID, "power", effect.Message); err != nil {
				return err
			}
		case engine.EffStartShutdown, engine.EffStartRecovery, engine.EffShed:
			if j.Live {
				issue = effect
				j.Pending = effect.Kind
			}
		}
	}
	if j.State == engine.OSOnline {
		j = journal{DomainState: engine.DomainState{DomainID: d.ID, State: j.State, Since: j.Since, Flaps: j.Flaps}}
	}
	_, warm := s.journals[d.ID]
	if !reflect.DeepEqual(cur, j) || !warm {
		if err = s.persist(ctx, d, j, now); err != nil {
			return err
		}
	}
	for _, effect := range effects {
		if effect.Kind == engine.EffNotify {
			msg := effect.Message
			if !cur.Live && !j.Live {
				msg = "Monitor only · " + msg
			}
			if !j.Live && effect.Event == "ups.safe_off" {
				msg = "Monitor only · no power actions were issued"
			}
			s.event(ctx, d.ID, effect.Severity, effect.Event, msg)
		}
	}
	if j.Pending == "" {
		return nil
	}
	job, e := s.issue(ctx, d, &j, issue)
	if e != nil {
		j.Pending = ""
		j.State = engine.OSBlocked
		j.LastReason = e.Error()
		j.Live = false
		s.event(ctx, d.ID, model.SevCritical, "ups.blocked", "Could not plan outage action. "+e.Error())
	} else {
		j.attach(job.ID)
	}
	return s.persist(ctx, d, j, now)
}
func (j journal) key() string {
	return fmt.Sprintf("power/%s/%d/%s", j.DomainID, j.OBSince.UnixNano(), j.Pending)
}
func (j *journal) attach(id string) {
	switch j.Pending {
	case engine.EffStartShutdown:
		j.JobID = id
	case engine.EffStartRecovery:
		j.RecoveryJobID = id
	case engine.EffShed:
		j.ShedJob = id
	}
	j.Pending = ""
}
func (s *Service) issue(ctx context.Context, d model.Domain, j *journal, e engine.Effect) (*engine.Job, error) {
	inv, err := engine.LoadInventory(ctx, s.st)
	if err != nil {
		return nil, err
	}
	ids := inv.Expand(model.Targets{Domains: []string{d.ID}})
	spec := engine.JobSpec{Targets: ids, Kind: "shutdown", Reason: e.Message, RequestedBy: "power", Priority: engine.PrioOutage, OccurrenceKey: j.key(), Meta: engine.JobMeta{DomainID: d.ID, Expedite: e.Expedite}, PlanOpts: engine.PlanOptions{Kind: "outage"}}
	if j.Snapshot == nil && e.Kind != engine.EffStartRecovery {
		j.Snapshot = s.ex.Obs.States(ids)
	}
	spec.Meta.Snapshot = j.Snapshot
	switch e.Kind {
	case engine.EffStartShutdown:
		spec.Meta.OutletCut = d.Policy.OutletCut
	case engine.EffShed:
		spec.PlanOpts.ShedBelowPriority = d.Policy.ShedPriorityBelow
	case engine.EffStartRecovery:
		spec.Kind = "startup"
		spec.Meta.MaxParallel = d.Policy.MaxParallelBoots
		spec.Meta.StaggerSec = d.Policy.StaggerSec
		spec.Meta.ParentJobID = j.JobID
		spec.Targets = engine.RestoreSet(inv, ids, j.Snapshot, d.Policy.RecoveryMode, d.Policy.RecoveryList)
		if d.Policy.OutletCut && d.Policy.RecoveryMode != "remain_off" {
			down, err := engine.LoadJob(ctx, s.st, j.JobID)
			if err != nil {
				return nil, err
			}
			spec.Outlets = recoveryOutlets(inv, d.ID, down, spec.Targets)
		}
		for _, id := range spec.Targets {
			if inv.Systems[id].DomainID != d.ID {
				return nil, errors.New("recovery requires a system outside this power domain")
			}
		}
	}
	return s.ex.Create(ctx, spec)
}

// Recovery may only energize feeds recorded as cut by this outage.
// An unrelated outlet may be deliberately off for an overnight schedule.
func recoveryOutlets(inv *engine.Inventory, domainID string, down *engine.Job, targets []string) []string {
	if down.DryRun || down.Kind != "shutdown" || down.State != engine.JobCompleted || down.Meta.DomainID != domainID || !down.Meta.OutletCut {
		return nil
	}
	selected := make(map[string]bool, len(targets))
	for _, id := range targets {
		selected[id] = true
	}
	var out []string
	for _, step := range down.Steps {
		if step.Action != engine.ActOutletOff || step.State != engine.StepDone || step.Op.Noop {
			continue
		}
		o := inv.Outlets[step.SystemID]
		if o.DomainID != domainID || !o.Commissioned || !o.CutEnabled || o.AlwaysOn {
			continue
		}
		for _, load := range inv.LoadsOn(o.ID) {
			if selected[load] {
				out = append(out, o.ID)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// MainsOK permits a planned test only with live utility power.
func (s *Service) MainsOK(d model.Domain) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return aggregate(d, s.readings, time.Now()).Online
}
