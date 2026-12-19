// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// JobState values.
const (
	JobPending   = "pending" // waiting for not_before (warning period)
	JobRunning   = "running"
	JobBlocked   = "blocked" // some step needs operator attention
	JobCompleted = "completed"
	JobFailed    = "failed"
	JobCancelled = "cancelled"
	JobAborted   = "aborted"
)

// Step states.
const (
	StepPending        = "pending"
	StepIssuing        = "issuing" // durable intent written, call in flight
	StepIssued         = "issued"
	StepDone           = "done"
	StepDoneUnverified = "done_unverified"
	StepNoop           = "noop"
	StepSimulated      = "simulated"
	StepBlocked        = "blocked"
	StepFailed         = "failed"
	StepSkipped        = "skipped"
	StepManual         = "manual"
	StepUnknown        = "unknown"
	StepAborted        = "aborted"
)

// Priorities (critical UPS safety > manual > normal schedule).
const (
	PrioOutage    = 100
	PrioManual    = 60
	PrioScheduled = 50
)

// JobMeta is persisted with the job.
type JobMeta struct {
	TestRun       bool                        `json:"test_run,omitempty"`
	ScheduleID    string                      `json:"schedule_id,omitempty"`
	DomainID      string                      `json:"domain_id,omitempty"`
	OutletCut     bool                        `json:"outlet_cut"`
	StaggerSec    int                         `json:"stagger_sec"`
	MaxParallel   int                         `json:"max_parallel"`
	ParentJobID   string                      `json:"parent_job_id,omitempty"`
	Hold          bool                        `json:"hold"` // outage job waiting for fresh telemetry after restart
	Snapshot      map[string]model.PowerState `json:"snapshot"`
	DelayedMin    int                         `json:"delayed_min"`
	Stopping      bool                        `json:"stopping,omitempty"`
	IncludePaused bool                        `json:"include_paused,omitempty"`
	InventoryHash string                      `json:"inventory_hash,omitempty"`
	ScheduleHash  string                      `json:"schedule_hash,omitempty"`
	Expedite      bool                        `json:"expedite"`
	// WakeAt pins the return time to the shutdown that was admitted.
	WakeAt *time.Time `json:"wake_at,omitempty"`
	// CatchUpSec applies even when the controller sleeps through a pending timer.
	CatchUpSec *int64 `json:"catch_up_sec,omitempty"`
	// EarlyFrom is the start time before the owner moved the job earlier.
	EarlyFrom *time.Time `json:"early_from,omitempty"`
}

// Job is a durable orchestration run.
type Job struct {
	ID            string    `json:"id"`
	Kind          string    `json:"kind"` // shutdown | startup
	OccurrenceKey string    `json:"occurrence_key,omitempty"`
	State         string    `json:"state"`
	DryRun        bool      `json:"dry_run"`
	Reason        string    `json:"reason"`
	Priority      int       `json:"priority"`
	RequestedBy   string    `json:"requested_by"`
	PolicyVersion int       `json:"policy_version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	NotBefore     time.Time `json:"not_before"`
	FinishedAt    time.Time `json:"finished_at"`
	Meta          JobMeta   `json:"meta"`
	Plan          Plan      `json:"plan"`
	Summary       string    `json:"summary"`
	Steps         []Step    `json:"steps,omitempty"`
}

// Step is a durable plan step.
type Step struct {
	// Before records the observation before the first command.
	Before model.PowerState `json:"before,omitempty"`

	JobID       string         `json:"job_id"`
	Idx         int            `json:"idx"`
	Stage       int            `json:"stage"`
	SystemID    string         `json:"system_id"`
	Name        string         `json:"name"`
	Action      Action         `json:"action"`
	Method      string         `json:"method"`
	MethodIdx   int            `json:"method_idx"`
	State       string         `json:"state"`
	Attempts    int            `json:"attempts"`
	MaxAttempts int            `json:"max_attempts"`
	Deadline    time.Time      `json:"deadline"`
	IssuedAt    time.Time      `json:"issued_at"`
	Op          adapters.OpRef `json:"op"`
	Evidence    model.Evidence `json:"evidence"`
	LastError   string         `json:"last_error,omitempty"`
	BlockedBy   string         `json:"blocked_by,omitempty"`
	Depends     []int          `json:"depends"`
	UpdatedAt   time.Time      `json:"updated_at"`
	TimeoutSec  int            `json:"timeout_sec"`
	// Override is an operator "Start now": ignore ordering and wait for nothing.
	Override bool `json:"override,omitempty"`
	// Waited records that the hypervisor already had its grace period to
	// start this guest by itself.
	Waited bool `json:"waited,omitempty"`
}

// Terminal reports whether a step will not change without operator action.
func (s Step) Terminal() bool {
	switch s.State {
	case StepDone, StepDoneUnverified, StepNoop, StepSimulated, StepBlocked, StepFailed, StepSkipped, StepAborted:
		return true
	}
	return false
}

// Succeeded reports whether dependents may proceed.
func (s Step) Succeeded() bool {
	switch s.State {
	case StepDone, StepNoop, StepSimulated:
		return true
	}
	return false
}

type stepEvidence struct {
	Before model.PowerState `json:"before,omitempty"`

	Op         adapters.OpRef `json:"op"`
	Evidence   model.Evidence `json:"evidence"`
	Name       string         `json:"name"`
	MethodIdx  int            `json:"method_idx"`
	TimeoutSec int            `json:"timeout_sec"`
	Override   bool           `json:"override,omitempty"`
	Waited     bool           `json:"waited,omitempty"`
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v).UTC()
}

// InsertJob persists a job and all its steps atomically.
func InsertJob(ctx context.Context, st *store.Store, j *Job) error {
	meta, _ := json.Marshal(j.Meta)
	plan, _ := json.Marshal(j.Plan)
	return st.Tx(ctx, func(tx *sql.Tx) error {
		var occ any
		if j.OccurrenceKey != "" {
			occ = j.OccurrenceKey
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO jobs(id,kind,occurrence_key,state,dry_run,reason,priority,requested_by,policy_version,created_at,updated_at,not_before,snapshot,plan,summary)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, j.ID, j.Kind, occ, j.State, boolInt(j.DryRun), j.Reason, j.Priority, j.RequestedBy, j.PolicyVersion,
			ms(j.CreatedAt), ms(j.UpdatedAt), ms(j.NotBefore), string(meta), string(plan), j.Summary)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return ErrDuplicateOccurrence
			}
			return err
		}
		for _, s := range j.Steps {
			if err := upsertStep(ctx, tx, s); err != nil {
				return err
			}
		}
		return nil
	})
}

// ErrDuplicateOccurrence is returned when an occurrence already has a job.
var ErrDuplicateOccurrence = errors.New("a job for this occurrence already exists")

func upsertStep(ctx context.Context, tx *sql.Tx, s Step) error {
	ev, _ := json.Marshal(stepEvidence{Before: s.Before, Op: s.Op, Evidence: s.Evidence, Name: s.Name, MethodIdx: s.MethodIdx, TimeoutSec: s.TimeoutSec, Override: s.Override, Waited: s.Waited})
	deps, _ := json.Marshal(s.Depends)
	_, err := tx.ExecContext(ctx, `INSERT INTO job_steps(job_id,idx,stage,system_id,action,method,state,attempts,max_attempts,deadline,issued_at,op_ref,evidence,last_error,blocked_by,depends,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(job_id,idx) DO UPDATE SET method=excluded.method,state=excluded.state,attempts=excluded.attempts,max_attempts=excluded.max_attempts,deadline=excluded.deadline,
		issued_at=excluded.issued_at,op_ref=excluded.op_ref,evidence=excluded.evidence,last_error=excluded.last_error,blocked_by=excluded.blocked_by,updated_at=excluded.updated_at`,
		s.JobID, s.Idx, s.Stage, s.SystemID, string(s.Action), s.Method, s.State, s.Attempts, s.MaxAttempts, ms(s.Deadline), ms(s.IssuedAt), s.Op.Ref, string(ev), s.LastError, s.BlockedBy, string(deps), time.Now().UnixMilli())
	return err
}

// SaveStep persists one step.
func SaveStep(ctx context.Context, st *store.Store, s Step) error {
	return st.Tx(ctx, func(tx *sql.Tx) error { return upsertStep(ctx, tx, s) })
}

// SetJobState updates a job's state (and summary when non-empty).
func SetJobState(ctx context.Context, st *store.Store, id, state, summary string, meta *JobMeta, notBefore *time.Time) error {
	return st.Tx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UnixMilli()
		fin := int64(0)
		switch state {
		case JobCompleted, JobFailed, JobCancelled, JobAborted:
			fin = now
		}
		q := `UPDATE jobs SET state=?, updated_at=?, finished_at=?`
		args := []any{state, now, fin}
		if summary != "" {
			q += `, summary=?`
			args = append(args, summary)
		}
		if meta != nil {
			b, _ := json.Marshal(meta)
			q += `, snapshot=?`
			args = append(args, string(b))
		}
		if notBefore != nil {
			q += `, not_before=?`
			args = append(args, ms(*notBefore))
		}
		q += ` WHERE id=?`
		args = append(args, id)
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	})
}

// LoadJob reads a job and its steps.
func LoadJob(ctx context.Context, st *store.Store, id string) (*Job, error) {
	jobs, err := queryJobs(ctx, st, `WHERE id=?`, id)
	if err != nil {
		return nil, err
	}
	if len(jobs) == 0 {
		return nil, store.ErrNotFound
	}
	j := jobs[0]
	rows, err := st.DB.QueryContext(ctx, `SELECT idx,stage,system_id,action,method,state,attempts,max_attempts,deadline,issued_at,evidence,last_error,blocked_by,depends,updated_at FROM job_steps WHERE job_id=? ORDER BY idx`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		s := Step{JobID: id}
		var action, ev, deps string
		var dl, is, up int64
		if err := rows.Scan(&s.Idx, &s.Stage, &s.SystemID, &action, &s.Method, &s.State, &s.Attempts, &s.MaxAttempts, &dl, &is, &ev, &s.LastError, &s.BlockedBy, &deps, &up); err != nil {
			return nil, err
		}
		s.Action = Action(action)
		s.Deadline, s.IssuedAt, s.UpdatedAt = fromMS(dl), fromMS(is), fromMS(up)
		var se stepEvidence
		if err := json.Unmarshal([]byte(ev), &se); err != nil {
			return nil, err
		}
		s.Before = se.Before
		s.Op, s.Evidence, s.Name, s.MethodIdx, s.TimeoutSec, s.Override, s.Waited = se.Op, se.Evidence, se.Name, se.MethodIdx, se.TimeoutSec, se.Override, se.Waited
		if err := json.Unmarshal([]byte(deps), &s.Depends); err != nil {
			return nil, err
		}
		j.Steps = append(j.Steps, s)
	}
	return &j, rows.Err()
}

func queryJobs(ctx context.Context, st *store.Store, where string, args ...any) ([]Job, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT id,kind,COALESCE(occurrence_key,''),state,dry_run,reason,priority,requested_by,policy_version,created_at,updated_at,not_before,finished_at,snapshot,plan,summary FROM jobs `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var j Job
		var dry int
		var c, u, nb, f int64
		var meta, plan string
		if err := rows.Scan(&j.ID, &j.Kind, &j.OccurrenceKey, &j.State, &dry, &j.Reason, &j.Priority, &j.RequestedBy, &j.PolicyVersion, &c, &u, &nb, &f, &meta, &plan, &j.Summary); err != nil {
			return nil, err
		}
		j.DryRun = dry != 0
		j.CreatedAt, j.UpdatedAt, j.NotBefore, j.FinishedAt = fromMS(c), fromMS(u), fromMS(nb), fromMS(f)
		if err := json.Unmarshal([]byte(meta), &j.Meta); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(plan), &j.Plan); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// ListJobs returns recent jobs (without steps).
func ListJobs(ctx context.Context, st *store.Store, activeOnly bool, limit int) ([]Job, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	where := `ORDER BY created_at DESC LIMIT ?`
	if activeOnly {
		where = `WHERE state IN ('pending','running','blocked') ORDER BY created_at DESC LIMIT ?`
	}
	out, err := queryJobs(ctx, st, where, limit)
	if out == nil {
		out = []Job{}
	}
	return out, err
}

// JobByOccurrence returns the job for an occurrence key, if any.
func JobByOccurrence(ctx context.Context, st *store.Store, key string) (*Job, error) {
	jobs, err := queryJobs(ctx, st, `WHERE occurrence_key=?`, key)
	if err != nil || len(jobs) == 0 {
		return nil, err
	}
	return &jobs[0], nil
}

// PruneJobs deletes finished jobs older than before.
func PruneJobs(ctx context.Context, st *store.Store, before time.Time) error {
	return st.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE state IN ('completed','failed','cancelled','aborted') AND finished_at>0 AND finished_at<?`, before.UnixMilli())
		return err
	})
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
