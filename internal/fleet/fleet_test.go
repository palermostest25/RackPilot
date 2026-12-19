// SPDX-License-Identifier: Apache-2.0
package fleet

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/fleet/wire"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/settings"
	"github.com/palermostest25/RackPilot/internal/store"
)

func newFleet(t *testing.T) (*Service, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := store.InitDataDir(dir); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, dir, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	key, _ := secrets.LoadOrCreateKey(dir, true)
	v, _ := secrets.New(st, key)
	cfg, err := settings.New(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Update(ctx, map[string]any{"general.base_url": "https://controller.example.test:8787"}); err != nil {
		t.Fatal(err)
	}
	art := t.TempDir()
	if err := os.WriteFile(filepath.Join(art, "rackpilot-agent-linux-amd64"), []byte("fake agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	sys := model.System{ID: "desk", Name: "Desk", Kind: model.KindLinux}
	sys.Defaults()
	if err := st.Put(ctx, store.KindSystem, sys.ID, sys); err != nil {
		t.Fatal(err)
	}
	return New(st, v, events.New(st), cfg, adapters.NewRegistry(), false, art), "desk"
}

type testAgent struct {
	id   string
	key  ed25519.PrivateKey
	info wire.Info
}

func (a *testAgent) beat(t *testing.T, f *Service, accept string) (wire.Reply, error) {
	t.Helper()
	ch, err := f.challenge(context.Background(), wire.Identity{ID: a.id})
	if err != nil {
		return wire.Reply{}, err
	}
	r := wire.Report{ID: a.id, Nonce: ch.(wire.Challenge).Nonce, Accept: accept, Info: a.info}
	res, err := f.report(context.Background(), wire.Heartbeat{Report: r, Signature: ed25519.Sign(a.key, r.Bytes())})
	if err != nil {
		return wire.Reply{}, err
	}
	return res.(wire.Reply), nil
}

func TestEnrollmentApprovalAndShutdownDelivery(t *testing.T) {
	f, sys := newFleet(t)
	ctx := context.Background()
	res, err := f.issue(ctx, request{SystemID: sys, OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	inst := res.(installer)
	if strings.Contains(inst.Command, inst.Token) {
		t.Fatal("enrollment token embedded in the copy-paste command")
	}
	if !strings.Contains(inst.Command, inst.ScriptHash) || !strings.Contains(inst.Command, inst.Checksum) {
		t.Fatal("command does not pin script and binary hashes")
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	info := wire.Info{Hostname: "desk", OS: "linux", Arch: "amd64", Version: "test"}
	if _, err := f.claim(ctx, wire.Claim{Token: "wrong" + inst.Token[5:], Key: pub, Info: info}); !errors.Is(err, denied) {
		t.Fatal("wrong token accepted")
	}
	id, err := f.claim(ctx, wire.Claim{Token: inst.Token, Key: pub, Info: info})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.claim(ctx, wire.Claim{Token: inst.Token, Key: pub, Info: info}); err == nil {
		t.Fatal("token reused")
	}
	a := &testAgent{id: id.(wire.Identity).ID, key: priv, info: info}

	// Forged signature is rejected.
	ch, _ := f.challenge(ctx, wire.Identity{ID: a.id})
	r := wire.Report{ID: a.id, Nonce: ch.(wire.Challenge).Nonce, Info: info}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := f.report(ctx, wire.Heartbeat{Report: r, Signature: ed25519.Sign(other, r.Bytes())}); !errors.Is(err, denied) {
		t.Fatal("forged heartbeat accepted")
	}
	reply, err := a.beat(t, f, "")
	if err != nil || reply.Status != "pending" {
		t.Fatal(reply, err)
	}
	fp := wire.Fingerprint(pub)
	if _, err := f.change(ctx, decision{ID: a.id, Fingerprint: strings.Repeat("0", 64), Action: "approve"}); err == nil {
		t.Fatal("approved with wrong fingerprint")
	}
	if _, err := f.change(ctx, decision{ID: a.id, Fingerprint: fp, Action: "approve"}); err != nil {
		t.Fatal(err)
	}
	stored, _ := store.Get[model.System](ctx, f.st, store.KindSystem, sys)
	var method model.Method
	for _, m := range stored.Methods {
		if m.Type == model.MAgent {
			method = m
		}
	}
	if method.Params["agent_id"] != a.id {
		t.Fatalf("agent method not attached: %+v", stored.Methods)
	}
	target := adapters.Target{System: stored, Method: method}
	if _, err := a.beat(t, f, ""); err != nil {
		t.Fatal(err)
	}
	ev, err := f.Observe(ctx, target)
	if err != nil || ev.State != model.StateOn || ev.Trusted {
		t.Fatal("agent evidence must be on but untrusted", ev, err)
	}

	// Shutdown waits for the agent to collect it with a two-phase accept.
	done := make(chan adapters.OpRef, 1)
	go func() {
		op, err := f.Shutdown(ctx, target)
		if err != nil {
			t.Error(err)
		}
		done <- op
	}()
	var prepare wire.Reply
	for i := 0; i < 50; i++ {
		if prepare, err = a.beat(t, f, ""); err == nil && prepare.Action == "prepare" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if prepare.Action != "prepare" {
		t.Fatal("prepare not offered", prepare)
	}
	wake := &wakeCommand{req: wire.Wake{ID: random()}, ctx: ctx, delivered: make(chan struct{})}
	f.mu.Lock()
	f.sessions[a.id].wake = wake
	f.mu.Unlock()
	if _, err := a.beat(t, f, "not-the-operation"); !errors.Is(err, denied) {
		t.Fatal("mismatched accept released the command")
	}
	select {
	case <-wake.delivered:
		t.Fatal("rejected heartbeat consumed relay request")
	default:
	}
	final, err := a.beat(t, f, prepare.Operation)
	if err != nil || final.Action != "shutdown" || final.Wake == nil || final.Wake.ID != wake.req.ID {
		t.Fatal(final, err)
	}
	op := <-done
	if !op.NoRetry || op.Ref != prepare.Operation {
		t.Fatal(op)
	}
	a.info.LastOperation, a.info.LastResult = op.Ref, "OS accepted shutdown request"
	if _, err := a.beat(t, f, ""); err != nil {
		t.Fatal(err)
	}
	if st, err := f.Poll(ctx, target, op); err != nil || !st.Done || st.Failed {
		t.Fatal(st, err)
	}

	// Revocation ends the session.
	if _, err := f.change(ctx, decision{ID: a.id, Fingerprint: fp, Action: "revoke"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.beat(t, f, ""); !errors.Is(err, denied) {
		t.Fatal("revoked agent still reporting")
	}
}

func TestInhibitorBlocksShutdown(t *testing.T) {
	f, sys := newFleet(t)
	ctx := context.Background()
	res, _ := f.issue(ctx, request{SystemID: sys, OS: "linux", Arch: "amd64"})
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	info := wire.Info{Hostname: "desk", OS: "linux", Arch: "amd64"}
	id, err := f.claim(ctx, wire.Claim{Token: res.(installer).Token, Key: pub, Info: info})
	if err != nil {
		t.Fatal(err)
	}
	a := &testAgent{id: id.(wire.Identity).ID, key: priv, info: info}
	a.beat(t, f, "")
	if _, err := f.change(ctx, decision{ID: a.id, Fingerprint: wire.Fingerprint(pub), Action: "approve"}); err != nil {
		t.Fatal(err)
	}
	a.info.Warning = "2 users logged in"
	a.beat(t, f, "")
	stored, _ := store.Get[model.System](ctx, f.st, store.KindSystem, sys)
	target := adapters.Target{System: stored, Method: stored.Methods[len(stored.Methods)-1]}
	if _, err := f.Shutdown(ctx, target); err == nil || !strings.Contains(err.Error(), "inhibitor") {
		t.Fatalf("want inhibitor refusal, got %v", err)
	}
}

func TestIssueValidation(t *testing.T) {
	f, sys := newFleet(t)
	ctx := context.Background()
	for _, q := range []request{
		{SystemID: "missing", OS: "linux", Arch: "amd64"},
		{SystemID: sys, OS: "linux", Arch: "mips"},
		{SystemID: sys, OS: "linux-x", Arch: "amd64"},
		{SystemID: sys, OS: "darwin", Arch: "arm64"}, // binary absent
	} {
		if _, err := f.issue(ctx, q); err == nil {
			t.Errorf("accepted %+v", q)
		}
	}
	if _, err := f.settings.Update(ctx, map[string]any{"general.base_url": "http://controller.example.test"}); err == nil {
		if _, err := f.issue(ctx, request{SystemID: sys, OS: "linux", Arch: "amd64"}); err == nil {
			t.Fatal("plain HTTP controller URL accepted for enrollment")
		}
	}
}

func TestInstallScriptsParse(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	f, sys := newFleet(t)
	res, err := f.issue(context.Background(), request{SystemID: sys, OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	inst := res.(installer)
	dir := t.TempDir()
	for name, body := range map[string]string{"unix.sh": inst.Source, "command.sh": inst.Command, "inspect.sh": inst.Inspect} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("sh", "-n", p).CombinedOutput(); err != nil {
			t.Errorf("%s does not parse: %v %s", name, err, out)
		}
		if sc, err := exec.LookPath("shellcheck"); err == nil && name == "unix.sh" {
			if out, err := exec.Command(sc, "-s", "sh", p).CombinedOutput(); err != nil {
				t.Errorf("shellcheck %s: %s", name, out)
			}
		}
	}
}

func TestWakeRelayDeliveredOnlyToApprovedAgent(t *testing.T) {
	f, sys := newFleet(t)
	ctx := context.Background()
	res, _ := f.issue(ctx, request{SystemID: sys, OS: "linux", Arch: "amd64"})
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	info := wire.Info{Hostname: "relay", OS: "linux", Arch: "amd64"}
	id, err := f.claim(ctx, wire.Claim{Token: res.(installer).Token, Key: pub, Info: info})
	if err != nil {
		t.Fatal(err)
	}
	a := &testAgent{id: id.(wire.Identity).ID, key: priv, info: info}
	a.beat(t, f, "")
	if err := f.Relay(ctx, a.id, "02:00:5e:10:00:03", "192.168.50.255", 9, 3); err == nil {
		t.Fatal("pending (unapproved) agent used as relay")
	}
	if _, err := f.change(ctx, decision{ID: a.id, Fingerprint: wire.Fingerprint(pub), Action: "approve"}); err != nil {
		t.Fatal(err)
	}
	a.beat(t, f, "")
	if err := f.Relay(ctx, a.id, "02:00:5e:10:00:03", "8.8.8.8", 9, 3); err == nil {
		t.Fatal("public broadcast target accepted")
	}
	if err := f.Relay(ctx, a.id, "ff:ff:ff:ff:ff:ff", "192.168.50.255", 9, 3); err == nil {
		t.Fatal("broadcast MAC accepted")
	}
	done := make(chan error, 1)
	go func() { done <- f.Relay(ctx, a.id, "02:00:5e:10:00:03", "192.168.50.255", 9, 3) }()
	var got *wire.Wake
	for i := 0; i < 50 && got == nil; i++ {
		r, err := a.beat(t, f, "")
		if err != nil {
			t.Fatal(err)
		}
		got = r.Wake
		time.Sleep(20 * time.Millisecond)
	}
	if got == nil || got.MAC != "02:00:5e:10:00:03" || got.Broadcast != "192.168.50.255" || got.ID == "" {
		t.Fatalf("wake not delivered: %+v", got)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if r, _ := a.beat(t, f, ""); r.Wake != nil {
		t.Fatal("wake delivered twice")
	}
}

func TestSelfSignedInstaller(t *testing.T) {
	f, id := newFleet(t)
	if _, err := f.settings.Update(t.Context(), map[string]any{"general.base_url": ""}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	f.Register(mux)
	ts := httptest.NewTLSServer(mux)
	defer ts.Close()
	f.DirectTLS("https://bad.example.invalid", ts.Certificate().Raw)
	if f.ControllerURL() != "" {
		t.Fatal("wrong identity accepted")
	}
	f.DirectTLS(ts.URL, ts.Certificate().Raw)
	v, err := f.issue(t.Context(), request{SystemID: id, OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	in := v.(installer)
	if strings.Contains(in.Command, in.Token) || !strings.Contains(in.Command, "--cacert") {
		t.Fatal("installer trust or secret handling")
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl unavailable")
	}
	cmd := exec.Command("sh", "-c", in.Inspect)
	cmd.Env = append(os.Environ(), "NO_PROXY=*")
	if out, err := cmd.Output(); err != nil || string(out) != in.Source {
		t.Fatalf("failed verified download: %v", err)
	}
}
