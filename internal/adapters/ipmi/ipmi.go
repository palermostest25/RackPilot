// SPDX-License-Identifier: Apache-2.0

// Package ipmi drives BMCs through the ipmitool binary over IPMI v2.0
// LANPlus. The password is passed via the IPMI_PASSWORD environment variable
// (-E), never on the command line; arguments are typed and validated, no
// shell is involved. Only "chassis power status", "on" and "soft" are used.
// "off", "cycle" and "reset" are unsafe and intentionally unreachable.
package ipmi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

// Adapter implements adapters.Adapter for IPMI.
type Adapter struct {
	// Binary is the ipmitool path (tests inject a fake).
	Binary string
}

// Type implements adapters.Adapter.
func (Adapter) Type() model.MethodType { return model.MIPMI }

var userRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)

type op string

const (
	opStatus op = "status"
	opOn     op = "on"
	opSoft   op = "soft"
)

// Resolve once so a DNS change cannot move a button press to another chassis
// between the status check and the command.
type session struct {
	bin, pass string
	args      []string
}

func (a Adapter) connect(ctx context.Context, t adapters.Target) (*session, error) {
	if t.Integration == nil {
		return nil, adapters.ErrNotConfigured
	}
	u, err := url.Parse("ipmi://" + strings.TrimPrefix(strings.TrimPrefix(t.Integration.Endpoint, "ipmi://"), "lanplus://"))
	if err != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !model.ValidHost(u.Hostname()) {
		return nil, errors.New("invalid BMC host")
	}
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = "623"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return nil, errors.New("invalid BMC port")
	}
	if !userRe.MatchString(t.Integration.Username) {
		return nil, errors.New("invalid IPMI username")
	}
	cipher := t.Integration.Params["cipher_suite"]
	if cipher == "" {
		cipher = "3"
	}
	if cipher != "3" && cipher != "17" {
		return nil, errors.New("invalid cipher suite")
	}
	priv := strings.ToUpper(t.Integration.Params["privilege"])
	if priv == "" {
		priv = "OPERATOR"
	}
	if priv != "OPERATOR" && priv != "ADMINISTRATOR" && priv != "USER" {
		return nil, errors.New("privilege must be USER, OPERATOR or ADMINISTRATOR")
	}
	pass, err := t.Credential(ctx)
	if err != nil {
		return nil, err
	}
	bin := a.Binary
	if bin == "" {
		bin = "ipmitool"
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(cctx, "ip", host)
	if err != nil || len(ips) != 1 {
		return nil, errors.New("BMC must resolve to one address")
	}
	if err := netx.CheckManagementIP(ips[0]); err != nil {
		return nil, err
	}
	host = ips[0].String()
	args := []string{"-I", "lanplus", "-H", host, "-p", port, "-U", t.Integration.Username, "-E", "-C", cipher, "-L", priv, "-N", "5", "-R", "1", "chassis", "power"}
	if pin := strings.TrimSpace(t.Integration.Params["guid_sha256"]); pin != "" {
		// Read-only controller identity check. Never treat a different BMC
		// at the same IP as evidence that this host is off.
		argv := append([]string{}, args[:len(args)-2]...)
		cmd := exec.CommandContext(cctx, bin, append(argv, "mc", "guid")...)
		cmd.Env = append(minimalEnv(), "IPMI_PASSWORD="+pass)
		cmd.WaitDelay = time.Second
		out, err := cmd.Output()
		if err != nil || len(bytes.TrimSpace(out)) == 0 || !strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256(out)), pin) {
			return nil, errors.New("IPMI controller identity could not be verified")
		}
	}
	return &session{bin, pass, args}, nil
}
func (s *session) run(ctx context.Context, o op) (string, error) {
	switch o {
	case opStatus, opOn, opSoft:
	default:
		return "", errors.New("operation not allowed")
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, s.bin, append(s.args, string(o))...)
	cmd.Env = append(minimalEnv(), "IPMI_PASSWORD="+s.pass)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("ipmitool %s: %w", o, err)
	}
	if o != opStatus {
		return "", nil
	}
	res := strings.TrimSpace(out.String())
	if parse(res) == model.StateUnknown {
		return "", errors.New("unrecognized chassis power status")
	}
	return res, nil
}

func minimalEnv() []string {
	var env []string
	for _, k := range []string{"PATH", "LANG", "HOME"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func parse(out string) model.PowerState {
	l := strings.ToLower(out)
	switch {
	case l == "chassis power is on":
		return model.StateOn
	case l == "chassis power is off":
		return model.StateOff
	}
	return model.StateUnknown
}

// Observe reads chassis power status. Off from the BMC is trusted.
func (a Adapter) Observe(ctx context.Context, t adapters.Target) (model.Evidence, error) {
	sess, err := a.connect(ctx, t)
	if err != nil {
		return adapters.Ev(t, model.StateUnknown, false, err.Error()), err
	}
	out, err := sess.run(ctx, opStatus)
	if err != nil {
		// An ipmitool failure can be an authentication or parsing error.
		// It cannot establish that the host has gone silent.
		return adapters.Ev(t, model.StateUnknown, false, err.Error()), err
	}
	st := parse(out)
	return adapters.Ev(t, st, st != model.StateUnknown, out), nil
}

// Shutdown sends ACPI soft-off when the chassis reports on.
func (a Adapter) Shutdown(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	sess, err := a.connect(ctx, t)
	if err != nil {
		return adapters.OpRef{}, err
	}
	out, err := sess.run(ctx, opStatus)
	if err != nil {
		return adapters.OpRef{}, err
	}
	switch parse(out) {
	case model.StateOff:
		return adapters.OpRef{Noop: true, Detail: "already off"}, nil
	case model.StateOn:
	default:
		return adapters.OpRef{}, fmt.Errorf("%w: chassis state unknown (%s)", adapters.ErrAmbiguous, out)
	}
	if _, err := sess.run(ctx, opSoft); err != nil {
		return adapters.OpRef{NoRetry: true}, fmt.Errorf("%w: %v", adapters.ErrAmbiguous, err)
	}
	// "soft" is an ACPI power-button event; repeating it is not harmful on
	// most boards but can be on some, so it is never retried automatically.
	return adapters.OpRef{Detail: "IPMI chassis power soft (ACPI) sent", NoRetry: true}, nil
}

// Start powers on when off.
func (a Adapter) Start(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	sess, err := a.connect(ctx, t)
	if err != nil {
		return adapters.OpRef{}, err
	}
	out, err := sess.run(ctx, opStatus)
	if err != nil {
		return adapters.OpRef{}, err
	}
	switch parse(out) {
	case model.StateOn:
		return adapters.OpRef{Noop: true, Detail: "already on"}, nil
	case model.StateOff:
	default:
		return adapters.OpRef{}, fmt.Errorf("%w: chassis state unknown", adapters.ErrAmbiguous)
	}
	if _, err := sess.run(ctx, opOn); err != nil {
		return adapters.OpRef{NoRetry: true}, fmt.Errorf("%w: %v", adapters.ErrAmbiguous, err)
	}
	return adapters.OpRef{Detail: "IPMI chassis power on sent"}, nil
}

// Poll is not used.
func (Adapter) Poll(context.Context, adapters.Target, adapters.OpRef) (adapters.OpStatus, error) {
	return adapters.OpStatus{}, adapters.ErrUnsupported
}

// Test reads status only.
func (a Adapter) Test(ctx context.Context, t adapters.Target) (adapters.TestResult, error) {
	sess, err := a.connect(ctx, t)
	if err != nil {
		return adapters.TestResult{Message: err.Error()}, nil
	}
	out, err := sess.run(ctx, opStatus)
	if err != nil {
		hint := ""
		if strings.Contains(err.Error(), "executable file not found") {
			hint = " (install ipmitool on the controller: apt install ipmitool / pacman -S ipmitool)"
		}
		return adapters.TestResult{Message: err.Error() + hint}, nil
	}
	return adapters.TestResult{OK: true, Message: out, Capabilities: []model.Capability{
		adapters.Cap("observe", true, true, "ipmi chassis status", ""),
		adapters.Cap("soft_shutdown", true, true, "ipmi chassis power soft", "ACPI request; verify the OS honours it during commissioning"),
		adapters.Cap("start", true, true, "ipmi chassis power on", ""),
		adapters.Cap("power_off_cycle_reset", false, false, "rackpilot policy", "never used"),
	}}, nil
}
