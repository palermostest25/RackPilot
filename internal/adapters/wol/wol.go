// SPDX-License-Identifier: Apache-2.0

// Package wol sends Wake-on-LAN magic packets, either directly from the
// controller (same L2 segment / broadcast) or through an enrolled agent on an
// always-on host acting as a site relay. It cannot observe or shut down.
package wol

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
)

// MagicPacket builds the 102-byte payload.
func MagicPacket(mac string) ([]byte, error) {
	if !model.ValidMAC(mac) {
		return nil, fmt.Errorf("invalid MAC %q", mac)
	}
	hw, err := hex.DecodeString(strings.NewReplacer(":", "", "-", "").Replace(mac))
	if err != nil || len(hw) != 6 {
		return nil, errors.New("invalid MAC")
	}
	if hw[0]&1 != 0 || bytes.Equal(hw, make([]byte, 6)) {
		return nil, errors.New("WoL requires a unicast MAC")
	}
	p := make([]byte, 0, 102)
	for i := 0; i < 6; i++ {
		p = append(p, 0xff)
	}
	for i := 0; i < 16; i++ {
		p = append(p, hw...)
	}
	return p, nil
}

// Send transmits the packet repeats times to bcast:port.
func Send(mac, bcast string, port, repeats int) error {
	p, err := MagicPacket(mac)
	if err != nil {
		return err
	}
	ip := net.ParseIP(bcast)
	if port == 0 {
		port = 9
	}
	if repeats == 0 {
		repeats = 3
	}
	if err := validate(ip, port, repeats); err != nil {
		return err
	}
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: ip, Port: port})
	if err != nil {
		return err
	}
	defer conn.Close()
	for i := 0; i < repeats; i++ {
		if _, err := conn.Write(p); err != nil {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// Validate checks a relay or local target: private IPv4 subnet broadcast or
// limited broadcast, UDP port and repeat count.
func Validate(bcast string, port, repeats int) error {
	return validate(net.ParseIP(bcast), port, repeats)
}

func validate(ip net.IP, port, repeats int) error {
	if ip.To4() == nil || (!ip.IsPrivate() && !ip.Equal(net.IPv4bcast)) {
		return errors.New("select a private IPv4 subnet or limited broadcast address")
	}
	if port < 1 || port > 65535 || repeats < 1 || repeats > 10 {
		return errors.New("invalid UDP port or repeat count (1-10)")
	}
	return nil
}

// Relay sends WoL through an agent.
type Relay func(ctx context.Context, agentID, mac, bcast string, port, repeats int) error

// Adapter implements adapters.Adapter for WoL.
type Adapter struct {
	Relay Relay
	// SendFn is overridable in tests.
	SendFn func(mac, bcast string, port, repeats int) error
}

// Type implements adapters.Adapter.
func (Adapter) Type() model.MethodType { return model.MWoL }

// Observe is unsupported: WoL gives no feedback.
func (Adapter) Observe(_ context.Context, t adapters.Target) (model.Evidence, error) {
	return adapters.Ev(t, model.StateUnknown, false, "Wake-on-LAN cannot observe state"), adapters.ErrUnsupported
}

// Shutdown is unsupported.
func (Adapter) Shutdown(context.Context, adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, adapters.ErrUnsupported
}

// Start sends the magic packet.
func (a Adapter) Start(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	mac, bcast, port, repeats, err := a.params(t)
	if err != nil {
		return adapters.OpRef{}, err
	}
	if err := ctx.Err(); err != nil {
		return adapters.OpRef{}, err
	}
	if relay := t.Param("relay_agent"); relay != "" {
		if a.Relay == nil {
			return adapters.OpRef{}, errors.New("relay not available")
		}
		if err := a.Relay(ctx, relay, mac, bcast, port, repeats); err != nil {
			return adapters.OpRef{}, err
		}
		return adapters.OpRef{Detail: "magic packet sent via relay agent to " + bcast}, nil
	}
	send := a.SendFn
	if send == nil {
		send = Send
	}
	if err := send(mac, bcast, port, repeats); err != nil {
		return adapters.OpRef{}, err
	}
	return adapters.OpRef{Detail: fmt.Sprintf("magic packet sent to %s for %s (no delivery confirmation exists)", bcast, mac)}, nil
}

// Poll is unsupported.
func (Adapter) Poll(context.Context, adapters.Target, adapters.OpRef) (adapters.OpStatus, error) {
	return adapters.OpStatus{}, adapters.ErrUnsupported
}

// Test validates parameters only (sending a packet would wake the machine).
func (a Adapter) Test(_ context.Context, t adapters.Target) (adapters.TestResult, error) {
	if _, _, _, _, err := a.params(t); err != nil {
		return adapters.TestResult{Message: err.Error()}, nil
	}
	return adapters.TestResult{OK: true, Message: "parameters valid. No packet was sent: a real test wakes the machine. WoL needs standby power, a NIC that supports wake from S5 and BIOS settings; test it during commissioning.", Capabilities: []model.Capability{
		adapters.Cap("start", true, true, "wake-on-lan", "unconfirmed delivery; verify with another method"),
	}}, nil
}

func (a Adapter) params(t adapters.Target) (mac, bcast string, port, repeats int, err error) {
	mac = t.Param("mac")
	if mac == "" && len(t.System.MACs) > 0 {
		mac = t.System.MACs[0]
	}
	if _, err = MagicPacket(mac); err != nil {
		return
	}
	bcast = t.Param("broadcast")
	port, repeats = 9, 3
	if s := t.Param("port"); s != "" {
		port, err = strconv.Atoi(s)
		if err != nil {
			return
		}
	}
	if s := t.Param("repeats"); s != "" {
		repeats, err = strconv.Atoi(s)
		if err != nil {
			return
		}
	}
	if t.Param("relay_agent") != "" && a.Relay == nil {
		err = errors.New("relay not available")
		return
	}
	err = validate(net.ParseIP(bcast), port, repeats)
	return
}
