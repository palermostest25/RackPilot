// SPDX-License-Identifier: Apache-2.0

package fleet

import (
	"context"
	"errors"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/adapters/wol"
	"github.com/palermostest25/RackPilot/internal/fleet/wire"
	"github.com/palermostest25/RackPilot/internal/model"
)

func (f *Service) Type() model.MethodType { return model.MAgent }
func fresh(s *session) bool {
	return s != nil && time.Since(s.seen) >= 0 && time.Since(s.seen) < 35*time.Second
}
func (f *Service) lookup(ctx context.Context, t adapters.Target) (*session, error) {
	id := t.Param("agent_id")
	var stored string
	if f.st.DB.QueryRowContext(ctx, "SELECT id FROM agents WHERE id=? AND system_id=? AND status='approved'", id, t.System.ID).Scan(&stored) != nil {
		return nil, adapters.ErrNotConfigured
	}
	s := f.sessions[id]
	if !fresh(s) {
		return nil, errors.New("no recent signed heartbeat")
	}
	return s, nil
}
func (f *Service) Observe(ctx context.Context, t adapters.Target) (model.Evidence, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.lookup(ctx, t)
	if errors.Is(err, adapters.ErrNotConfigured) {
		return adapters.Ev(t, model.StateUnknown, false, err.Error()), err
	}
	if err != nil {
		return adapters.Ev(t, model.StateUnreachable, false, err.Error()), err
	}
	ev := adapters.Ev(t, model.StateOn, false, "authenticated outbound heartbeat")
	ev.At = s.seen
	return ev, nil
}
func (f *Service) Test(ctx context.Context, t adapters.Target) (adapters.TestResult, error) {
	ev, err := f.Observe(ctx, t)
	return adapters.TestResult{OK: err == nil, Message: ev.Detail, Identity: t.Param("agent_id"), Capabilities: []model.Capability{adapters.Cap("observe", err == nil, true, "agent", ev.Detail), adapters.Cap("shutdown", err == nil, true, "agent", "OS request only; independent verification required")}}, err
}
func (f *Service) Shutdown(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	var op adapters.OpRef
	f.mu.Lock()
	s, err := f.lookup(ctx, t)
	if err != nil {
		f.mu.Unlock()
		return op, err
	}
	if s.info.Warning != "" {
		f.mu.Unlock()
		return op, errors.New("agent reports a shutdown inhibitor: " + s.info.Warning)
	}
	if s.pending != nil {
		f.mu.Unlock()
		return op, adapters.ErrAmbiguous
	}
	wait, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	c := &command{random(), wait, make(chan struct{})}
	s.pending = c
	f.mu.Unlock()
	select {
	case <-wait.Done():
	case <-c.delivered:
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.pending == c {
		s.pending = nil
		return op, errors.New("agent did not collect request")
	}
	return adapters.OpRef{Ref: c.id, NoRetry: true, Detail: "graceful request released to agent; verify independently"}, nil
}
func (f *Service) Start(context.Context, adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, adapters.ErrUnsupported
}
func (f *Service) Poll(ctx context.Context, t adapters.Target, op adapters.OpRef) (adapters.OpStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.lookup(ctx, t)
	if err != nil {
		return adapters.OpStatus{}, err
	}
	if op.Ref == "" || s.info.LastOperation != op.Ref {
		return adapters.OpStatus{}, nil
	}
	return adapters.OpStatus{Done: true, Failed: s.info.LastResult != "OS accepted shutdown request", Detail: s.info.LastResult}, nil
}

// Relay asks an approved, recently seen agent to send a Wake-on-LAN packet on
// its own LAN segment. It returns once the agent collected the request.
// Delivery of the packet itself can never be confirmed; verify with another method.
func (f *Service) Relay(ctx context.Context, agentID, mac, bcast string, port, repeats int) error {
	if _, err := wol.MagicPacket(mac); err != nil {
		return err
	}
	if err := wol.Validate(bcast, port, repeats); err != nil {
		return err
	}
	f.mu.Lock()
	var status string
	if f.st.DB.QueryRowContext(ctx, "SELECT status FROM agents WHERE id=?", agentID).Scan(&status) != nil || status != "approved" {
		f.mu.Unlock()
		return errors.New("relay agent is not an approved agent")
	}
	s := f.sessions[agentID]
	if !fresh(s) {
		f.mu.Unlock()
		return errors.New("relay agent has no recent signed heartbeat")
	}
	if s.wake != nil {
		f.mu.Unlock()
		return errors.New("relay agent already has a pending wake request")
	}
	wait, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	c := &wakeCommand{req: wire.Wake{ID: random(), MAC: mac, Broadcast: bcast, Port: port, Repeats: repeats}, ctx: wait, delivered: make(chan struct{})}
	s.wake = c
	f.mu.Unlock()
	select {
	case <-wait.Done():
	case <-c.delivered:
		f.audit(ctx, "wake", agentID, "Wake-on-LAN request collected by relay agent for "+mac)
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.wake == c {
		s.wake = nil
	}
	return errors.New("relay agent did not collect the wake request")
}
