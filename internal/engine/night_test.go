// SPDX-License-Identifier: Apache-2.0
package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/adapters/proxmox"
	"github.com/palermostest25/RackPilot/internal/adapters/sim"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

// nightRig is a host with a NAS behind it, a nightly schedule and a clock.
func nightRig(t *testing.T) (*rig, *Scheduler, func(time.Time), time.Time, model.Schedule) {
	t.Helper()
	loc, _ := time.LoadLocation("Australia/Perth")
	day := time.Now().In(loc).AddDate(0, 0, 1)
	down := time.Date(day.Year(), day.Month(), day.Day(), 22, 0, 0, 0, loc)
	r, s, setNow := schedRig(t, down.Add(-30*time.Minute))
	cfg := r.ex.Cfg()
	cfg.GuestBootGrace, cfg.SilentAfterAck = 0, 0
	cfg.IndependentHosts, cfg.RecoverBlockedGuests = true, true
	r.ex.Cfg = func() Config { return cfg }
	sc := nightly()
	sc.Armed, sc.ShutdownAt, sc.StartAt = true, "22:00", "06:00"
	sc.Targets.Systems = []string{"pve1", "storage"}
	since := down.Add(-12 * time.Hour)
	sc.ActiveSince = &since
	if err := r.st.Put(t.Context(), store.KindSchedule, sc.ID, sc); err != nil {
		t.Fatal(err)
	}
	relay := m(model.MRelay, "start")
	relay.Commissioned = true
	r.add(model.System{ID: "storage", Kind: model.KindTrueNAS, Name: "Storage", Methods: []model.Method{m(model.MTrueNAS, "observe", "shutdown"), relay}}, &sim.Device{})
	inv, _ := LoadInventory(t.Context(), r.st)
	node := inv.Systems["pve1"]
	node.DependsOn = []string{"storage"}
	r.add(node, nil)
	r.observeAll()
	return r, s, setNow, down, sc
}

func (r *rig) observeAll() {
	inv, _ := LoadInventory(context.Background(), r.st)
	for _, sys := range inv.Systems {
		r.ex.Obs.Observe(context.Background(), inv, sys)
	}
}

func (r *rig) guest(id, name string, vmid int, typ string, d *sim.Device) {
	d.Parent = "pve1"
	r.add(model.System{ID: id, Name: name, Kind: model.KindGuest, ParentID: "pve1", VMID: vmid, GuestType: typ, MaxAttempts: 2, Methods: []model.Method{m(model.MProxmoxGuest, "observe", "shutdown", "start")}}, d)
}

func (r *rig) messages(category string) (out []string) {
	rows, err := r.st.DB.Query("SELECT message FROM audit WHERE category=? ORDER BY rowid", category)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func (r *rig) noForce() {
	r.t.Helper()
	for _, c := range r.world.CallLog() {
		if f := strings.Fields(c); f[1] != "shutdown" && f[1] != "start" {
			r.t.Fatalf("unexpected command %q", c)
		}
	}
}

func downKey(sc model.Schedule, at time.Time) string {
	return OccKey(sc.ID, at.Format(time.DateOnly), "shutdown")
}

// Guests created after the plan, one of them on an ID that was used before,
// join the shutdown without anyone registering them.
func TestNightIncludesNewGuests(t *testing.T) {
	r, s, setNow, down, sc := nightRig(t)
	stage := 0
	r.ex.Guests = func(_ context.Context, guard func(func() error) error) (GuestReport, error) {
		err := guard(func() error {
			stage++
			switch stage {
			case 1: // before the warning
				r.guest("g203", "deploy", 203, "lxc", &sim.Device{})
				r.guest("g204", "wiki", 204, "lxc", &sim.Device{})
			case 2: // created during the warning period; 102 deleted and reused
				r.guest("g268", "zfs-lab", 268, "qemu", &sim.Device{})
				_ = r.st.Delete(context.Background(), store.KindSystem, "vm2")
				r.world.Mutate("vm2", func(d *sim.Device) { d.Parent = "" })
				r.guest("g102", "reused", 102, "qemu", &sim.Device{})
			}
			return nil
		})
		return GuestReport{}, err
	}
	s.CheckTick(t.Context())
	s.Tick(t.Context())
	j, _ := JobByOccurrence(t.Context(), r.st, downKey(sc, down))
	if j == nil || j.State != JobPending {
		t.Fatal("no pending shutdown")
	}
	setNow(down)
	r.ex.Poke(j.ID)
	j = r.waitJob(j.ID, JobCompleted, JobBlocked, JobAborted)
	if j.State != JobCompleted {
		t.Fatal(j.Problem())
	}
	for _, id := range []string{"vm1", "g102", "g203", "g204", "g268"} {
		if st := stepFor(j, id); st.State != StepDone {
			t.Fatalf("%s: %q", id, st.State)
		}
	}
	if stepFor(j, "vm2").SystemID != "" {
		t.Fatal("deleted guest still in the plan")
	}
	if calls(r.world, "proxmox_node shutdown pve1") != 1 || calls(r.world, "truenas shutdown storage") != 1 {
		t.Fatal(r.world.CallLog())
	}
	r.noForce()
	// Morning: only the hosts are started. Proxmox starts its own guests.
	setNow(down.Add(8 * time.Hour))
	s.Tick(t.Context())
	up, _ := JobByOccurrence(t.Context(), r.st, strings.Replace(j.OccurrenceKey, ":shutdown", ":startup", 1))
	if up == nil {
		t.Fatal("no morning start")
	}
	up = r.waitJob(up.ID, JobCompleted)
	if len(up.Steps) != 2 || calls(r.world, "proxmox_guest start") != 0 {
		t.Fatal(r.world.CallLog())
	}
}

// One unfinished night must not refuse every later one.
func TestStaleJobDoesNotBlockLaterNights(t *testing.T) {
	r, s, setNow, down, sc := nightRig(t)
	ctx := t.Context()
	r.world.Mutate("vm2", func(d *sim.Device) { d.IgnoreShutdown = true })
	s.Tick(ctx)
	first, _ := JobByOccurrence(ctx, r.st, downKey(sc, down))
	setNow(down)
	r.ex.Poke(first.ID)
	r.waitJob(first.ID, JobBlocked)
	r.waitSummary(first.ID)
	r.ex.Wait()
	// While its morning start is still due, it stays open.
	setNow(down.Add(2 * time.Hour))
	s.Tick(ctx)
	if j, _ := LoadJob(ctx, r.st, first.ID); j.State != JobBlocked {
		t.Fatal(j.State)
	}
	setNow(down.Add(8 * time.Hour))
	s.Tick(ctx)
	up, _ := JobByOccurrence(ctx, r.st, strings.Replace(first.OccurrenceKey, ":shutdown", ":startup", 1))
	r.waitJob(up.ID, JobCompleted)
	r.ex.Wait()
	before, _ := LoadJob(ctx, r.st, first.ID)
	setNow(down.Add(9 * time.Hour))
	s.Tick(ctx)
	closed, _ := LoadJob(ctx, r.st, first.ID)
	if closed.State != JobFailed || closed.Summary != before.Summary || stepFor(closed, "vm2").LastError != stepFor(before, "vm2").LastError || len(closed.Steps) != len(before.Steps) {
		t.Fatalf("history changed: %+v", closed)
	}
	if countEvents(t, r, first.ID, "job.closed") != 1 {
		t.Fatal("closing was not recorded")
	}
	r.world.Mutate("vm2", func(d *sim.Device) { d.IgnoreShutdown = false })
	r.observeAll()
	next := down.AddDate(0, 0, 1)
	setNow(next.Add(-30 * time.Minute))
	s.Tick(ctx)
	j, _ := JobByOccurrence(ctx, r.st, downKey(sc, next))
	if j == nil || len(r.messages("schedule.error")) != 0 {
		t.Fatal("next night refused", r.messages("schedule.error"))
	}
	setNow(next)
	r.ex.Poke(j.ID)
	r.waitJob(j.ID, JobCompleted)
	r.noForce()
}

// openJob stores a live job on vm1 whose single step is in the given state.
func openJob(t *testing.T, r *rig, id, state, step string) {
	t.Helper()
	now := r.ex.Now()
	j := &Job{ID: id, Kind: "shutdown", State: state, Priority: PrioManual, CreatedAt: now, UpdatedAt: now, Steps: []Step{{JobID: id, SystemID: "vm1", Name: "web", Action: ActShutdown, State: step}}}
	if err := InsertJob(t.Context(), r.st, j); err != nil {
		t.Fatal(err)
	}
}

// A job with a command in flight still wins, and is reported once per night
// with the reason, not every 15 seconds.
func TestActiveJobStillConflictsAndAlertsOnce(t *testing.T) {
	for _, step := range []string{StepIssued, StepIssuing, StepUnknown, StepPending, StepManual} {
		t.Run(step, func(t *testing.T) {
			r, s, setNow, down, sc := nightRig(t)
			openJob(t, r, "job_open", JobBlocked, step)
			for i := range 20 {
				setNow(down.Add(time.Duration(i-30) * time.Minute))
				s.Tick(t.Context())
			}
			if j, _ := JobByOccurrence(t.Context(), r.st, downKey(sc, down)); j != nil {
				t.Fatal("conflicting job admitted")
			}
			if got := r.messages("schedule.error"); len(got) != 1 || !strings.Contains(got[0], "job_open") {
				t.Fatal(got)
			}
			setNow(down.Add(11 * time.Minute))
			s.Tick(t.Context())
			if got := r.messages("schedule.missed"); len(got) != 1 || !strings.Contains(got[0], "job_open") || strings.Contains(got[0], "not running at that time") {
				t.Fatal(got)
			}
		})
	}
	r, s, _, down, sc := nightRig(t)
	openJob(t, r, "job_over", JobBlocked, StepBlocked)
	s.Tick(t.Context())
	if j, _ := JobByOccurrence(t.Context(), r.st, downKey(sc, down)); j == nil {
		t.Fatal("a finished job blocked the night")
	}
	if old, _ := LoadJob(t.Context(), r.st, "job_over"); old.State != JobFailed {
		t.Fatal(old.State)
	}
}

func TestInventoryOnlyChangesWhileIdle(t *testing.T) {
	r, s, setNow, down, _ := nightRig(t)
	guard := r.ex.whenIdle(t.Context())
	run := func() error { return guard(func() error { return nil }) }
	if err := run(); err != nil {
		t.Fatal(err)
	}
	s.Tick(t.Context()) // pending nightly job: planned again when it starts
	if err := run(); err != nil {
		t.Fatal(err)
	}
	openJob(t, r, "job_a", JobRunning, StepIssued)
	if err := run(); !errors.Is(err, errBusy) {
		t.Fatal(err)
	}
	_ = SetJobState(t.Context(), r.st, "job_a", JobCompleted, "", nil, nil)
	r.world.Mutate("vm1", func(d *sim.Device) { d.IgnoreShutdown = true })
	j, _ := JobByOccurrence(t.Context(), r.st, downKey(model.Schedule{ID: "s1"}, down))
	setNow(down)
	r.ex.Poke(j.ID)
	r.waitJob(j.ID, JobBlocked)
	r.waitSummary(j.ID)
	r.ex.Wait()
	if err := run(); !errors.Is(err, errBusy) { // the morning recovery needs it unchanged
		t.Fatal(err)
	}
}

// A guest that outlasts its timeout holds the host. Once it stops by itself
// the rest finishes, and it is never forced.
func TestLateGuestFinishesTheNight(t *testing.T) {
	r, s, setNow, down, sc := nightRig(t)
	r.world.Mutate("vm1", func(d *sim.Device) { d.IgnoreShutdown = true })
	s.Tick(t.Context())
	j, _ := JobByOccurrence(t.Context(), r.st, downKey(sc, down))
	setNow(down)
	r.ex.Poke(j.ID)
	r.waitJob(j.ID, JobBlocked)
	r.waitSummary(j.ID)
	r.ex.Wait()
	s.CheckTick(t.Context())
	if j, _ = LoadJob(t.Context(), r.st, j.ID); j.State != JobBlocked || calls(r.world, "proxmox_node shutdown") != 0 {
		t.Fatal("host touched while a guest runs")
	}
	r.world.Mutate("vm1", func(d *sim.Device) { d.State = model.StateOff })
	setNow(down.Add(4 * time.Hour)) // too late to touch the host
	s.CheckTick(t.Context())
	if calls(r.world, "proxmox_node shutdown") != 0 {
		t.Fatal("finished outside its window")
	}
	setNow(down.Add(10 * time.Minute))
	s.CheckTick(t.Context())
	r.waitJob(j.ID, JobCompleted)
	if calls(r.world, "proxmox_guest shutdown vm1") != 1 || calls(r.world, "proxmox_node shutdown") != 1 {
		t.Fatal(r.world.CallLog())
	}
	r.noForce()
}

type gateNode struct {
	refuseNode
	ready *error
}

func (g gateNode) CheckShutdown(context.Context, adapters.Target) error { return *g.ready }
func (g gateNode) Shutdown(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	if *g.ready != nil {
		return adapters.OpRef{}, *g.ready
	}
	return g.Adapter.Shutdown(ctx, t)
}

func TestRefusedHostRetriedOnlyWhenReady(t *testing.T) {
	r, s, setNow, down, sc := nightRig(t)
	a, _ := r.ex.Reg.Get(model.MProxmoxNode)
	var hold error = &proxmox.BlockedError{Reason: "guests on pve1 are not stopped: late (ID 200, running)"}
	r.ex.Reg.Register(gateNode{refuseNode{a, nil}, &hold})
	s.Tick(t.Context())
	j, _ := JobByOccurrence(t.Context(), r.st, downKey(sc, down))
	setNow(down)
	r.ex.Poke(j.ID)
	r.waitJob(j.ID, JobBlocked)
	r.waitSummary(j.ID)
	r.ex.Wait()
	for range 3 {
		s.CheckTick(t.Context())
	}
	if n := countEvents(t, r, j.ID, "job.blocked"); n != 1 {
		t.Fatalf("%d alerts for one blocked night", n)
	}
	hold = nil
	s.CheckTick(t.Context())
	r.waitJob(j.ID, JobCompleted)
	if calls(r.world, "proxmox_node shutdown") != 1 {
		t.Fatal(r.world.CallLog())
	}
}

func TestShutdownWaitsForHostTask(t *testing.T) {
	r, s, setNow, down, sc := nightRig(t)
	cfg := r.ex.Cfg()
	cfg.HostTaskWait = 20 * time.Minute
	r.ex.Cfg = func() Config { return cfg }
	a, _ := r.ex.Reg.Get(model.MProxmoxNode)
	busy := make(chan error, 1)
	r.ex.Reg.Register(chanNode{a, busy})
	s.Tick(t.Context())
	j, _ := JobByOccurrence(t.Context(), r.st, downKey(sc, down))
	busy <- &proxmox.BlockedError{Reason: "active node task: vzdump"}
	setNow(down)
	r.ex.Poke(j.ID)
	r.waitJob(j.ID, JobCompleted)
	if got := r.messages("job.waiting"); len(got) != 1 || !strings.Contains(got[0], "vzdump") {
		t.Fatal(got)
	}
}

// chanNode is busy once for every queued error.
type chanNode struct {
	adapters.Adapter
	busy chan error
}

func (n chanNode) CheckNodeTasks(context.Context, adapters.Target) error {
	select {
	case err := <-n.busy:
		return err
	default:
		return nil
	}
}

type usedNAS struct {
	adapters.Adapter
	uses []string
	err  error
}

func (n usedNAS) InUse(context.Context, adapters.Target) ([]string, error) { return n.uses, n.err }

type storageNode struct {
	adapters.Adapter
	uses []string
	err  error
}

func (n storageNode) StorageUse(context.Context, adapters.Target, []string) ([]string, error) {
	return n.uses, n.err
}

// The NAS goes down without its host only when both sides prove it is idle.
func TestNASAloneOnlyWhenProvenIdle(t *testing.T) {
	for name, c := range map[string]struct {
		off              bool
		node             storageNode
		nas              usedNAS
		disabled, noInfo bool
		want             string
	}{
		"idle":            {off: true},
		"host storage":    {node: storageNode{uses: []string{"nfs-vms"}}, want: "uses network storage nfs-vms"},
		"host unknown":    {node: storageNode{err: errors.New("denied")}, want: "could not be checked"},
		"clients":         {nas: usedNAS{uses: []string{"2 NFS clients"}}, want: "2 NFS clients"},
		"clients unknown": {nas: usedNAS{err: errors.New("timeout")}, want: "could not be checked"},
		"no information":  {noInfo: true, want: "cannot be checked"},
		"disabled":        {disabled: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, s, setNow, down, sc := nightRig(t)
			cfg := r.ex.Cfg()
			cfg.IdleNAS = !c.disabled
			r.ex.Cfg = func() Config { return cfg }
			if !c.noInfo {
				c.node.Adapter, _ = r.ex.Reg.Get(model.MProxmoxNode)
				c.nas.Adapter, _ = r.ex.Reg.Get(model.MTrueNAS)
				r.ex.Reg.Register(c.node)
				r.ex.Reg.Register(c.nas)
			}
			r.world.Mutate("vm1", func(d *sim.Device) { d.IgnoreShutdown = true })
			s.Tick(t.Context())
			j, _ := JobByOccurrence(t.Context(), r.st, downKey(sc, down))
			setNow(down)
			r.ex.Poke(j.ID)
			r.waitJob(j.ID, JobBlocked)
			r.waitSummary(j.ID)
			r.ex.Wait()
			j, _ = LoadJob(t.Context(), r.st, j.ID)
			if got := calls(r.world, "truenas shutdown") == 1; got != c.off {
				t.Fatalf("NAS off=%v, want %v: %+v", got, c.off, stepFor(j, "storage"))
			}
			if _, why := j.Problem(); c.want != "" && !strings.Contains(strings.Join(why, " "), c.want) {
				t.Fatal(why)
			}
			if calls(r.world, "proxmox_node shutdown") != 0 {
				t.Fatal("host shut down with a running guest")
			}
		})
	}
}

func TestChecksAlertEarlyOnceAndEscalate(t *testing.T) {
	r, s, setNow, down, sc := nightRig(t)
	ctx := t.Context()
	inv, _ := LoadInventory(ctx, r.st)
	left := inv.Systems["vm2"]
	left.ScheduleExcluded = true
	r.add(left, nil)
	r.ex.Guests = func(context.Context, func(func() error) error) (GuestReport, error) {
		return GuestReport{Blockers: []Blocker{{SystemID: "vm1", Name: "web", VMID: 101, Reason: "is locked by Proxmox (backup)", Action: "let the backup finish", Transient: true}}}, nil
	}
	setNow(down.Add(-5 * time.Hour))
	s.CheckTick(ctx)
	if c, ok := s.LastCheck(sc.ID); !ok || len(c.Blockers) != 2 || len(r.messages("schedule.blocker")) != 0 {
		t.Fatalf("%+v %v", c, r.messages("schedule.blocker"))
	}
	setNow(down.Add(-2 * time.Hour))
	s.CheckTick(ctx)
	got := r.messages("schedule.blocker")
	if len(got) != 1 || !strings.Contains(got[0], "db (ID 102)") || !strings.Contains(got[0], "pve1 and Storage") || !strings.Contains(got[0], "To fix:") {
		t.Fatal(got)
	}
	for i := 110; i >= 30; i -= 10 {
		setNow(down.Add(-time.Duration(i) * time.Minute))
		s.CheckTick(ctx)
	}
	// A restart must not repeat what was already sent.
	s = &Scheduler{St: s.St, Ex: s.Ex, Bus: s.Bus, Loc: s.Loc, CatchUp: s.CatchUp, Now: s.Now}
	s.CheckTick(ctx)
	if got = r.messages("schedule.blocker"); len(got) != 2 || !strings.Contains(got[1], "web (ID 101)") {
		t.Fatal(got)
	}
	if len(r.messages("schedule.unresolved")) != 0 {
		t.Fatal("escalated early")
	}
	for range 3 {
		setNow(down.Add(-time.Minute))
		s.CheckTick(ctx)
	}
	if got = r.messages("schedule.unresolved"); len(got) != 1 || !strings.Contains(got[0], "stay on") {
		t.Fatal(got)
	}
	if len(r.world.CallLog()) != 0 {
		t.Fatal("a check sent a command", r.world.CallLog())
	}
	if jobs, _ := ListJobs(ctx, r.st, false, 10); len(jobs) != 0 {
		t.Fatal("a check created a job")
	}
	// An excluded guest that is already off holds nothing up.
	r.world.Mutate("vm2", func(d *sim.Device) { d.State = model.StateOff })
	c, err := s.CheckNow(ctx, sc.ID)
	if err != nil || slices.ContainsFunc(c.Blockers, func(b Blocker) bool { return b.SystemID == "vm2" }) {
		t.Fatal(c.Blockers, err)
	}
}

func TestCheckReportsUnreadableInventory(t *testing.T) {
	r, s, _, _, sc := nightRig(t)
	r.ex.Guests = func(context.Context, func(func() error) error) (GuestReport, error) {
		return GuestReport{}, errors.New("the token needs VM.Audit")
	}
	was := syncRetry
	syncRetry = time.Millisecond
	defer func() { syncRetry = was }()
	c, err := s.CheckNow(t.Context(), sc.ID)
	if err != nil || len(c.Blockers) != 1 || c.Blockers[0].Transient || !strings.Contains(c.Blockers[0].Text(), "VM.Audit") {
		t.Fatal(c, err)
	}
}

// A sync that lands between planning and the start must not leave the job
// with an outdated inventory, which would block every step.
func TestSyncDuringStartPlansAgain(t *testing.T) {
	r, s, setNow, down, sc := nightRig(t)
	r.ex.Guests = func(_ context.Context, guard func(func() error) error) (GuestReport, error) {
		return GuestReport{}, guard(func() error { return nil })
	}
	s.Tick(t.Context())
	j, _ := JobByOccurrence(t.Context(), r.st, downKey(sc, down))
	r.guest("late", "late", 200, "lxc", &sim.Device{})
	setNow(down)
	r.ex.Poke(j.ID)
	j = r.waitJob(j.ID, JobCompleted, JobBlocked)
	if j.State != JobCompleted || stepFor(j, "late").State != StepDone {
		t.Fatal(j.Problem())
	}
	// The plan is checked again under the lock that starts the job.
	if r.ex.planCurrent(t.Context(), j) != true {
		t.Fatal("finished plan is outdated")
	}
	r.guest("later", "later", 201, "lxc", &sim.Device{})
	if r.ex.planCurrent(t.Context(), j) {
		t.Fatal("a new guest was not noticed")
	}
}
