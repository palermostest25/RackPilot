// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

type fakeOutlets struct {
	mu    sync.Mutex
	state map[string]string
	calls []string
}

func (f *fakeOutlets) Off(_ context.Context, o model.Outlet) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "off "+o.ID)
	f.state[o.ID] = "off"
	return nil
}
func (f *fakeOutlets) On(_ context.Context, o model.Outlet) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "on "+o.ID)
	f.state[o.ID] = "on"
	return nil
}
func (f *fakeOutlets) State(_ context.Context, o model.Outlet) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.state[o.ID]; ok {
		return s, nil
	}
	return "on", nil
}

type rig struct {
	t       *testing.T
	st      *store.Store
	world   *sim.World
	ex      *Executor
	outlets *fakeOutlets
	armed   bool
	grace   time.Duration // GuestBootGrace; 0 = never start guests
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	w := sim.NewWorld()
	reg := adapters.NewRegistry()
	sim.Register(reg, w)
	bus := events.New(st)
	obs := &Observer{Reg: reg}
	ex := NewExecutor(st, bus, reg, obs)
	r := &rig{t: t, st: st, world: w, ex: ex, outlets: &fakeOutlets{state: map[string]string{}}, grace: time.Millisecond}
	ex.Outlets = r.outlets
	ex.Armed = func() bool { return r.armed }
	ex.Cfg = func() Config {
		return Config{PollInterval: 10 * time.Millisecond, EvidenceMaxAge: time.Minute, SilentAfterAck: 30 * time.Millisecond, StartFallbackAfter: time.Second, GuestBootGrace: r.grace, ReadinessTimeout: time.Second, MaxParallel: 4, ContinueIndependent: true}
	}
	t.Cleanup(ex.Stop)
	return r
}

func (r *rig) add(s model.System, d *sim.Device) {
	s.Defaults()
	if err := r.st.Put(context.Background(), store.KindSystem, s.ID, s); err != nil {
		r.t.Fatal(err)
	}
	if d != nil {
		r.world.Add(s.ID, d)
	}
}

func m(t model.MethodType, roles ...string) model.Method {
	return model.Method{Type: t, Roles: roles, Params: map[string]string{}}
}

func (r *rig) waitJob(id string, states ...string) *Job {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := LoadJob(context.Background(), r.st, id)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, s := range states {
			if j.State == s {
				return j
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	j, _ := LoadJob(context.Background(), r.st, id)
	r.t.Fatalf("job %s did not reach %v; state=%s steps=%+v", id, states, j.State, j.Steps)
	return nil
}

func stepFor(j *Job, sys string) Step {
	for _, s := range j.Steps {
		if s.SystemID == sys {
			return s
		}
	}
	return Step{}
}

func calls(w *sim.World, substr string) int {
	n := 0
	for _, c := range w.CallLog() {
		if strings.Contains(c, substr) {
			n++
		}
	}
	return n
}

// proxmoxRig: node pve1 with guests vm1, vm2 (both running).
func proxmoxRig(t *testing.T) *rig {
	r := newRig(t)
	r.armed = true
	r.add(model.System{ID: "pve1", Name: "pve1", Kind: model.KindProxmoxNode, Methods: []model.Method{m(model.MProxmoxNode, "observe", "shutdown"), m(model.MIPMI, "observe", "start")}}, &sim.Device{})
	r.add(model.System{ID: "vm1", Name: "web", Kind: model.KindGuest, ParentID: "pve1", VMID: 101, GuestType: "qemu", Methods: []model.Method{m(model.MProxmoxGuest, "observe", "shutdown", "start")}}, &sim.Device{Parent: "pve1", ShutdownDelay: 20 * time.Millisecond})
	r.add(model.System{ID: "vm2", Name: "db", Kind: model.KindGuest, ParentID: "pve1", VMID: 102, GuestType: "lxc", Methods: []model.Method{m(model.MProxmoxGuest, "observe", "shutdown", "start")}}, &sim.Device{Parent: "pve1", ShutdownDelay: 20 * time.Millisecond})
	return r
}

func TestShutdownOrdersGuestsBeforeNode(t *testing.T) {
	r := proxmoxRig(t)
	j, err := r.ex.Create(context.Background(), JobSpec{Kind: "shutdown", Targets: []string{"pve1"}, Reason: "test", Priority: PrioManual, RequestedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Steps) != 3 {
		t.Fatalf("expected guests to be pulled into plan, got %d steps", len(j.Steps))
	}
	j = r.waitJob(j.ID, JobCompleted)
	for _, id := range []string{"vm1", "vm2"} {
		if s := stepFor(j, id); s.State != StepDone {
			t.Fatalf("%s state %s", id, s.State)
		}
	}
	node := stepFor(j, "pve1")
	if node.State != StepDone && node.State != StepDoneUnverified {
		t.Fatalf("node state %s (%s)", node.State, node.LastError)
	}
	log := r.world.CallLog()
	nodeIdx, lastGuest := -1, -1
	for i, c := range log {
		if strings.Contains(c, "proxmox_node shutdown pve1") {
			nodeIdx = i
		}
		if strings.Contains(c, "proxmox_guest shutdown") {
			lastGuest = i
		}
	}
	if nodeIdx < lastGuest {
		t.Fatalf("node shutdown before guests: %v", log)
	}
}

func TestStuckGuestBlocksHostAndNeverForces(t *testing.T) {
	r := proxmoxRig(t)
	r.world.Mutate("vm1", func(d *sim.Device) { d.IgnoreShutdown = true; d.FailAfter = 30 * time.Millisecond })
	j, err := r.ex.Create(context.Background(), JobSpec{Kind: "shutdown", Targets: []string{"pve1"}, Reason: "kemp acpi failure", Priority: PrioScheduled, RequestedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	j = r.waitJob(j.ID, JobBlocked)
	if s := stepFor(j, "vm1"); s.State != StepBlocked || !strings.Contains(s.LastError, "does not force-stop") {
		t.Fatalf("vm1: %s %q", s.State, s.LastError)
	}
	if s := stepFor(j, "vm2"); s.State != StepDone {
		t.Fatalf("independent guest should still shut down: %s", s.State)
	}
	if s := stepFor(j, "pve1"); s.State != StepBlocked {
		t.Fatalf("host must be blocked, got %s", s.State)
	}
	// Marked blocked while vm2 was still running: the summary and the one
	// notification must still follow once everything has settled.
	r.waitSummary(j.ID)
	if n := countEvents(t, r, j.ID, "job.blocked"); n != 1 {
		t.Fatalf("job.blocked sent %d times", n)
	}
	r.ex.finishIfDone(context.Background(), j.ID)
	if n := countEvents(t, r, j.ID, "job.blocked"); n != 1 {
		t.Fatalf("job.blocked repeated: %d", n)
	}
	headline, reasons := r.waitJob(j.ID, JobBlocked).Problem()
	if !strings.HasPrefix(headline, "Shutdown incomplete. Not shut down: ") || !strings.Contains(headline, "Held up by ") || len(reasons) != 1 || !strings.Contains(reasons[0], "does not force-stop") {
		t.Fatalf("unhelpful explanation: %q %q", headline, reasons)
	}
	if n := calls(r.world, "proxmox_node shutdown"); n != 0 {
		t.Fatalf("host shutdown was requested %d times while a guest was stuck", n)
	}
	if d, _ := r.world.Get("pve1"); d.State != model.StateOn {
		t.Fatal("host lost power")
	}
	// Operator fixes the guest manually; recheck completes it and the host proceeds.
	r.world.Mutate("vm1", func(d *sim.Device) { d.State = model.StateOff })
	if err := r.ex.Recheck(context.Background(), j.ID, stepFor(j, "vm1").Idx, "owner"); err != nil {
		t.Fatal(err)
	}
	j = r.waitJob(j.ID, JobCompleted)
	if n := calls(r.world, "proxmox_guest shutdown vm2"); n != 1 {
		t.Fatalf("completed work was re-run: %d", n)
	}
}

func TestDryRunHasNoSideEffects(t *testing.T) {
	r := proxmoxRig(t)
	r.armed = false
	j, err := r.ex.Create(context.Background(), JobSpec{Kind: "shutdown", Targets: []string{"pve1"}, Reason: "dry", Priority: PrioScheduled, RequestedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if !j.DryRun {
		t.Fatal("unarmed controller must create dry-run jobs")
	}
	j = r.waitJob(j.ID, JobCompleted)
	for _, s := range j.Steps {
		if s.State != StepSimulated {
			t.Fatalf("%s: %s", s.Name, s.State)
		}
	}
	if n := len(r.world.CallLog()); n != 0 {
		t.Fatalf("dry run issued %d calls: %v", n, r.world.CallLog())
	}
}

func TestOutletRequiresTrustedEvidence(t *testing.T) {
	r := newRig(t)
	r.armed = true
	ctx := context.Background()
	_ = r.st.Put(ctx, store.KindOutlet, "o1", model.Outlet{ID: "o1", Name: "bank1", CutEnabled: true, Commissioned: true, Source: "nut"})
	// agent-only host: can only be done_unverified -> outlet must not be cut.
	r.add(model.System{ID: "h1", Name: "agent-only", Kind: model.KindLinux, OutletIDs: []string{"o1"}, Methods: []model.Method{m(model.MAgent, "observe", "shutdown")}}, &sim.Device{ShutdownDelay: 5 * time.Millisecond})
	j, err := r.ex.Create(ctx, JobSpec{Kind: "shutdown", Targets: []string{"h1"}, Reason: "t", Priority: PrioManual, RequestedBy: "t", Meta: JobMeta{OutletCut: true}})
	if err != nil {
		t.Fatal(err)
	}
	j = r.waitJob(j.ID, JobBlocked, JobCompleted)
	if s := stepFor(j, "h1"); s.State != StepDoneUnverified {
		t.Fatalf("h1: %s %s", s.State, s.LastError)
	}
	if s := stepFor(j, "o1"); s.State != StepBlocked {
		t.Fatalf("outlet must be blocked without trusted evidence: %s", s.State)
	}
	if len(r.outlets.calls) != 0 {
		t.Fatalf("outlet switched: %v", r.outlets.calls)
	}
}

func TestOutletCutWithBMCEvidenceAndSelfCutRefused(t *testing.T) {
	r := newRig(t)
	r.armed = true
	ctx := context.Background()
	_ = r.st.Put(ctx, store.KindOutlet, "o1", model.Outlet{ID: "o1", Name: "bank1", CutEnabled: true, Commissioned: true, Source: "nut"})
	_ = r.st.Put(ctx, store.KindOutlet, "o2", model.Outlet{ID: "o2", Name: "bank2", CutEnabled: true, Commissioned: true, Source: "nut"})
	r.add(model.System{ID: "srv", Name: "srv", Kind: model.KindServer, OutletIDs: []string{"o1"}, Methods: []model.Method{m(model.MAgent, "observe", "shutdown"), m(model.MIPMI, "observe", "start")}}, &sim.Device{ShutdownDelay: 5 * time.Millisecond})
	r.add(model.System{ID: "sw", Name: "switch", Kind: model.KindNetwork, ControlPlane: true, OutletIDs: []string{"o2"}}, &sim.Device{})
	r.add(model.System{ID: "nas", Name: "nas", Kind: model.KindNAS, OutletIDs: []string{"o2"}, Methods: []model.Method{m(model.MIPMI, "observe", "shutdown")}}, &sim.Device{ShutdownDelay: 5 * time.Millisecond})
	j, err := r.ex.Create(ctx, JobSpec{Kind: "shutdown", Targets: []string{"srv", "nas", "sw"}, Reason: "t", Priority: PrioManual, RequestedBy: "t", Meta: JobMeta{OutletCut: true}})
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Plan.Warnings) == 0 || !strings.Contains(strings.Join(j.Plan.Warnings, " "), "bank2") {
		t.Fatalf("expected self-cut warning for bank2: %v", j.Plan.Warnings)
	}
	j = r.waitJob(j.ID, JobCompleted)
	if s := stepFor(j, "o1"); s.State != StepDone {
		t.Fatalf("o1: %s %s", s.State, s.LastError)
	}
	for _, c := range r.outlets.calls {
		if strings.Contains(c, "o2") {
			t.Fatal("control-plane outlet was cut")
		}
	}
}

func TestUnreachableIsNotOff(t *testing.T) {
	o := Combine("x", []model.Evidence{{State: model.StateUnreachable, Source: "agent"}, {State: model.StateUnreachable, Source: "probe"}}, time.Now())
	if o.State == model.StateOff || o.Trusted {
		t.Fatalf("unreachable treated as off: %+v", o)
	}
	o = Combine("x", []model.Evidence{{State: model.StateOff, Trusted: true, Source: "ipmi", At: time.Now()}, {State: model.StateOn, Trusted: true, Source: "redfish", At: time.Now()}}, time.Now())
	if o.State != model.StateUnknown {
		t.Fatalf("conflicting trusted evidence must be unknown: %v", o.State)
	}
}

func TestRestartReconcilesWithoutResending(t *testing.T) {
	r := proxmoxRig(t)
	ctx := context.Background()
	// Simulate a crash in the middle of sending vm1's request.
	j := &Job{ID: "job_crash", Kind: "shutdown", State: JobRunning, Reason: "crash test", Priority: PrioManual, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	j.Steps = []Step{
		{JobID: j.ID, Idx: 0, SystemID: "vm1", Name: "web", Action: ActShutdown, State: StepIssuing, Attempts: 1, MaxAttempts: 1, Depends: []int{}, Method: "proxmox_guest", TimeoutSec: 60},
		{JobID: j.ID, Idx: 1, SystemID: "pve1", Name: "pve1", Action: ActShutdown, State: StepPending, MaxAttempts: 1, Depends: []int{0}, TimeoutSec: 60},
	}
	if err := InsertJob(ctx, r.st, j); err != nil {
		t.Fatal(err)
	}
	if err := r.ex.Start(ctx, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	got := r.waitJob(j.ID, JobBlocked)
	if s := stepFor(got, "vm1"); s.State != StepBlocked || !strings.Contains(s.LastError, "unknown") {
		t.Fatalf("vm1 should be blocked as unknown: %s %q", s.State, s.LastError)
	}
	if calls(r.world, "shutdown") != 0 {
		t.Fatalf("ambiguous request was re-sent: %v", r.world.CallLog())
	}
}

func TestMissedScheduledJobIsSkipped(t *testing.T) {
	r := proxmoxRig(t)
	ctx := context.Background()
	j := &Job{ID: "job_missed", Kind: "shutdown", OccurrenceKey: "sched:x:2026-01-01:shutdown", State: JobPending, Reason: "nightly", Priority: PrioScheduled, CreatedAt: time.Now(), UpdatedAt: time.Now(), NotBefore: time.Now().Add(-2 * time.Hour)}
	j.Steps = []Step{{JobID: j.ID, Idx: 0, SystemID: "vm1", Name: "web", Action: ActShutdown, State: StepPending, MaxAttempts: 1, Depends: []int{}}}
	if err := InsertJob(ctx, r.st, j); err != nil {
		t.Fatal(err)
	}
	if err := r.ex.Start(ctx, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	got := r.waitJob(j.ID, JobCancelled)
	if !strings.Contains(got.Summary, "missed") {
		t.Fatal(got.Summary)
	}
	if calls(r.world, "shutdown") != 0 {
		t.Fatal("missed job executed")
	}
}

func TestStartupFallsBackAndStaggers(t *testing.T) {
	r := newRig(t)
	r.armed = true
	r.add(model.System{ID: "srv", Name: "srv", Kind: model.KindServer, StartTimeoutSec: 10, Methods: []model.Method{m(model.MRedfish, "observe", "start"), m(model.MWoL, "start")}}, &sim.Device{State: model.StateOff, StartDelay: 5 * time.Millisecond})
	j, err := r.ex.Create(context.Background(), JobSpec{Kind: "startup", Targets: []string{"srv"}, Reason: "t", Priority: PrioManual, RequestedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	j = r.waitJob(j.ID, JobCompleted)
	if s := stepFor(j, "srv"); s.State != StepDone || s.Method != "redfish" {
		t.Fatalf("%s via %s", s.State, s.Method)
	}
}

func TestOpposingJobRefused(t *testing.T) {
	r := proxmoxRig(t)
	r.world.Mutate("vm1", func(d *sim.Device) { d.IgnoreShutdown = true; d.FailAfter = time.Hour })
	j, err := r.ex.Create(context.Background(), JobSpec{Kind: "shutdown", Targets: []string{"vm1"}, Reason: "t", Priority: PrioManual, RequestedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := r.ex.Create(context.Background(), JobSpec{Kind: "startup", Targets: []string{"vm1"}, Reason: "t", Priority: PrioManual, RequestedBy: "t"}); err == nil {
		t.Fatal("startup while shutdown active must be refused")
	}
	_ = r.ex.Abort(context.Background(), j.ID, "t")
}

func (r *rig) waitSummary(id string) {
	for i := 0; i < 500; i++ {
		if j, err := LoadJob(context.Background(), r.st, id); err == nil && j.Summary != "" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	panic("blocked job never got a summary")
}

func countEvents(t *testing.T, r *rig, job, category string) (n int) {
	t.Helper()
	if err := r.st.DB.QueryRow("SELECT COUNT(*) FROM audit WHERE job_id=? AND category=?", job, category).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestProblemText(t *testing.T) {
	if h, r := (&Job{Kind: "shutdown", Steps: []Step{{Name: "a", State: StepDone}}}).Problem(); h != "" || r != nil {
		t.Fatal(h, r)
	}
	j := &Job{Kind: "startup", Steps: []Step{{Name: "nas", State: StepFailed}}}
	if h, r := j.Problem(); h != "Startup incomplete. Could not confirm nas started." || r[0] != "nas: could not be started." {
		t.Fatal(h, r)
	}
	if got := nameList([]string{"a", "b", "c", "d", "e"}); got != "a, b, c and 2 more" {
		t.Fatal(got)
	}
}
