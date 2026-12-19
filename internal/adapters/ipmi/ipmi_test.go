// SPDX-License-Identifier: Apache-2.0
package ipmi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

// fakeIPMI writes a stand-in ipmitool that records its argv and whether the
// password arrived through the environment, and reports state from a file.
func fakeIPMI(t *testing.T) (Adapter, adapters.Target, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fake")
	}
	netx.BlockLoopback.Store(false)
	t.Cleanup(func() { netx.BlockLoopback.Store(true) })
	dir := t.TempDir()
	script := `#!/bin/sh
dir="$(dirname "$0")"
echo "$*" >> "$dir/argv"
[ "$IPMI_PASSWORD" = "fixture-secret" ] || { echo "bad env" >&2; exit 9; }
last=""; for a in "$@"; do last="$a"; done
case "$last" in
  guid) echo "simulated identity" ;;
  status) echo "Chassis Power is $(cat "$dir/state")" ;;
  on) echo on > "$dir/state"; echo "Chassis Power Control: Up/On" ;;
  soft) echo off > "$dir/state"; echo "Chassis Power Control: Soft" ;;
  *) echo "forbidden $last" >&2; exit 3 ;;
esac
`
	bin := filepath.Join(dir, "ipmitool")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state"), []byte("on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := adapters.Target{
		System:      model.System{Name: "host"},
		Integration: &model.Integration{Endpoint: "127.0.0.1", Username: "operator"},
		Secret:      func(context.Context) (string, error) { return "fixture-secret", nil },
	}
	return Adapter{Binary: bin}, target, dir
}

func argv(t *testing.T, dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "argv"))
	return string(b)
}

func TestSoftShutdownAndStart(t *testing.T) {
	a, target, dir := fakeIPMI(t)
	ctx := context.Background()
	ev, err := a.Observe(ctx, target)
	if err != nil || ev.State != model.StateOn || !ev.Trusted {
		t.Fatal(ev, err)
	}
	op, err := a.Shutdown(ctx, target)
	if err != nil || !op.NoRetry {
		t.Fatal(op, err)
	}
	if op, err := a.Shutdown(ctx, target); err != nil || !op.Noop {
		t.Fatal("second shutdown must observe off and send nothing", op, err)
	}
	if _, err := a.Start(ctx, target); err != nil {
		t.Fatal(err)
	}
	log := argv(t, dir)
	if strings.Contains(log, "fixture-secret") {
		t.Fatal("password on the command line")
	}
	for _, bad := range []string{" off", " cycle", " reset"} {
		if strings.Contains(log, "power"+bad) {
			t.Fatalf("unsafe operation issued: %s", log)
		}
	}
	if strings.Count(log, "power soft") != 1 || strings.Count(log, "power on") != 1 {
		t.Fatalf("unexpected commands:\n%s", log)
	}
	if !strings.Contains(log, "-I lanplus") || !strings.Contains(log, "-E") || !strings.Contains(log, "-L OPERATOR") {
		t.Fatalf("missing safe defaults: %s", log)
	}
}

func TestUnsafeOperationUnreachable(t *testing.T) {
	s := &session{bin: "/bin/false"}
	for _, o := range []op{"off", "cycle", "reset", "diag"} {
		if _, err := s.run(context.Background(), o); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Fatalf("%s: %v", o, err)
		}
	}
}

func TestUnknownStatusIsAmbiguous(t *testing.T) {
	a, target, dir := fakeIPMI(t)
	_ = os.WriteFile(filepath.Join(dir, "state"), []byte("weird\n"), 0o600)
	ev, err := a.Observe(context.Background(), target)
	if err == nil || ev.State != model.StateUnknown {
		t.Fatal(ev, err)
	}
	if _, err := a.Shutdown(context.Background(), target); err == nil {
		t.Fatal("acted on unknown state")
	}
	if strings.Contains(argv(t, dir), "soft") {
		t.Fatal("soft sent while state unknown")
	}
}

func TestInputValidation(t *testing.T) {
	a, target, _ := fakeIPMI(t)
	for _, mut := range []func(*model.Integration){
		func(i *model.Integration) { i.Username = "op; rm -rf /" },
		func(i *model.Integration) { i.Endpoint = "user:pw@127.0.0.1" },
		func(i *model.Integration) { i.Params = map[string]string{"cipher_suite": "0"} },
		func(i *model.Integration) { i.Params = map[string]string{"privilege": "OEM"} },
		func(i *model.Integration) { i.Endpoint = "127.0.0.1:99999" },
	} {
		tg := target
		in := *target.Integration
		mut(&in)
		tg.Integration = &in
		if _, err := a.Shutdown(context.Background(), tg); err == nil {
			t.Fatalf("accepted %+v", in)
		}
	}
	tg := target
	tg.Integration = nil
	if _, err := a.Observe(context.Background(), tg); !errors.Is(err, adapters.ErrNotConfigured) {
		t.Fatal(err)
	}
}

func TestIdentityMismatch(t *testing.T) {
	a, target, dir := fakeIPMI(t)
	target.Integration.Params = map[string]string{"guid_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("simulated identity\n")))}
	if ev, err := a.Observe(t.Context(), target); err != nil || !ev.Trusted {
		t.Fatal(err)
	}
	target.Integration.Params["guid_sha256"] = strings.Repeat("0", 64)
	if _, err := a.Shutdown(t.Context(), target); err == nil || strings.Contains(argv(t, dir), "power soft") {
		t.Fatal("wrong controller accepted")
	}
}
