// SPDX-License-Identifier: Apache-2.0
package wol

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
)

func TestMagicPacketLayout(t *testing.T) {
	p, err := MagicPacket("02:00:5e:10:00:01")
	if err != nil {
		t.Fatal(err)
	}
	if len(p) != 102 || !bytes.Equal(p[:6], bytes.Repeat([]byte{0xff}, 6)) {
		t.Fatalf("bad header: % x", p[:6])
	}
	mac := []byte{0x02, 0x00, 0x5e, 0x10, 0x00, 0x01}
	for i := 0; i < 16; i++ {
		if !bytes.Equal(p[6+i*6:12+i*6], mac) {
			t.Fatalf("repetition %d wrong", i)
		}
	}
	for _, bad := range []string{"", "zz:00:00:00:00:00", "01:00:5e:00:00:01", "00:00:00:00:00:00", "02:00:5e:10:00"} {
		if _, err := MagicPacket(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestValidateRefusesPublicTargets(t *testing.T) {
	for _, tc := range []struct {
		ip           string
		port, repeat int
		ok           bool
	}{
		{"192.168.50.255", 9, 3, true},
		{"255.255.255.255", 9, 3, true},
		{"8.8.8.8", 9, 3, false},
		{"192.168.50.255", 70000, 3, false},
		{"192.168.50.255", 9, 11, false},
	} {
		if err := Send("02:00:5e:10:00:01", tc.ip, tc.port, tc.repeat); (err == nil) != tc.ok && (tc.ok || err == nil) {
			// Valid targets may still fail to dial in a sandbox; only refusals matter.
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestStartUsesInjectedSenderAndRelay(t *testing.T) {
	var sent []string
	a := Adapter{SendFn: func(mac, bcast string, port, repeats int) error {
		sent = append(sent, mac+"@"+bcast)
		return nil
	}}
	target := adapters.Target{System: model.System{Name: "nas", MACs: []string{"02:00:5e:10:00:02"}}, Method: model.Method{Params: map[string]string{"broadcast": "192.168.50.255"}}}
	if _, err := a.Start(context.Background(), target); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || sent[0] != "02:00:5e:10:00:02@192.168.50.255" {
		t.Fatal(sent)
	}
	if _, err := a.Shutdown(context.Background(), target); !errors.Is(err, adapters.ErrUnsupported) {
		t.Fatal("WoL cannot shut down")
	}
	if ev, err := a.Observe(context.Background(), target); err == nil || ev.State == model.StateOff {
		t.Fatal("WoL must not claim a power state")
	}
	target.Method.Params["relay_agent"] = "agent-1"
	if _, err := a.Start(context.Background(), target); err == nil {
		t.Fatal("relay requested without relay support")
	}
	var relayed string
	a.Relay = func(_ context.Context, agent, mac, bcast string, _, _ int) error {
		relayed = agent + ":" + mac
		return nil
	}
	if _, err := a.Start(context.Background(), target); err != nil || relayed != "agent-1:02:00:5e:10:00:02" {
		t.Fatal(relayed, err)
	}
	if len(sent) != 1 {
		t.Fatal("relay path also sent locally")
	}
	res, _ := a.Test(context.Background(), target)
	if !res.OK || len(sent) != 1 {
		t.Fatal("test must not send a packet", res)
	}
}
