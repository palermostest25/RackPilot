// SPDX-License-Identifier: Apache-2.0

// Package builtin registers the standalone hardware and appliance adapters.
// Stateful agent and optional relay transports are wired by the controller.
package builtin

import (
	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/adapters/ipmi"
	"github.com/palermostest25/RackPilot/internal/adapters/kemp"
	"github.com/palermostest25/RackPilot/internal/adapters/manual"
	"github.com/palermostest25/RackPilot/internal/adapters/pikvm"
	"github.com/palermostest25/RackPilot/internal/adapters/probe"
	"github.com/palermostest25/RackPilot/internal/adapters/proxmox"
	"github.com/palermostest25/RackPilot/internal/adapters/redfish"
	"github.com/palermostest25/RackPilot/internal/adapters/relay"
	"github.com/palermostest25/RackPilot/internal/adapters/truenas"
	"github.com/palermostest25/RackPilot/internal/adapters/wol"
)

func Register(r *adapters.Registry) {
	if r.Demo {
		return
	}
	pool := proxmox.NewPool()
	for _, a := range []adapters.Adapter{proxmox.GuestAdapter{Pool: pool}, proxmox.NodeAdapter{Pool: pool}, ipmi.Adapter{}, relay.Adapter{}, redfish.Adapter{}, pikvm.Adapter{}, kemp.Adapter{}, truenas.Adapter{}, wol.Adapter{}, manual.Adapter{}, probe.Adapter{}} {
		r.Register(a)
	}
}
