// SPDX-License-Identifier: Apache-2.0

// Package nutmanage defines the limited local helper protocol. Neither paths
// nor service names, arbitrary commands or file contents cross the socket.
package nutmanage

import (
	"errors"
	"github.com/palermostest25/RackPilot/internal/nut"
	"net"
	"regexp"
)

const Socket = "/run/rackpilot-nut.sock"

type Request struct {
	Device   nut.ManagedDevice `json:"device"`
	LAN      string            `json:"lan"`
	Poll     int               `json:"poll"`
	Alert    int               `json:"alert"`
	Dead     int               `json:"dead"`
	Sync     int               `json:"sync"`
	Final    int               `json:"final"`
	Revision string            `json:"revision"`
	Confirm  string            `json:"confirm"`
}
type Reply struct {
	Available bool              `json:"available"`
	Revision  string            `json:"revision,omitempty"`
	Files     map[string]string `json:"files,omitempty"`
	Previous  map[string]string `json:"previous,omitempty"`
	Message   string            `json:"message"`
	Error     string            `json:"error,omitempty"`
}

var serial = regexp.MustCompile(`^/dev/tty(USB|ACM|S)[0-9]{1,3}$`)

func (r Request) Config() (nut.ManagedConfig, error) {
	d := r.Device
	c := nut.ManagedConfig{Mode: "standalone", Listen: []nut.ListenAddr{{Addr: "127.0.0.1", Port: 3493}}, PollFreq: r.Poll, PollFreqAlert: r.Alert, DeadTime: r.Dead, HostSync: r.Sync, FinalDelay: r.Final}
	if d.Driver == "dummy-ups" || d.Desc != "" || d.Subdriver != "" || d.PollInterval != 0 {
		return c, errors.New("unsupported driver or device option")
	}
	if d.Driver == "snmp-ups" {
		if !net.ParseIP(d.Port).IsPrivate() {
			return c, errors.New("SNMP requires a private management IP")
		}
	} else if d.Port != "auto" && !serial.MatchString(d.Port) {
		return c, errors.New("use auto or a supported ttyUSB, ttyACM or ttyS device")
	}
	if r.LAN != "" {
		if !net.ParseIP(r.LAN).IsPrivate() {
			return c, errors.New("listener must be a private LAN IP")
		}
		c.Mode = "netserver"
		c.Listen = append(c.Listen, nut.ListenAddr{Addr: r.LAN, Port: 3493})
	}
	// Omitting DEADTIME uses upsmon's 15-second default.
	dead := r.Dead
	if dead == 0 {
		dead = 15
	}
	if dead < 3*max(r.Poll, r.Alert, 5) {
		return c, errors.New("dead time must cover at least three poll intervals")
	}
	c.Devices = []nut.ManagedDevice{d}
	c.Users = []nut.ManagedUser{{Name: "rackmonitor", SecretID: "monitor", Upsmon: "primary"}}
	c.Monitor = []nut.MonitorLine{{UPS: d.Name + "@127.0.0.1", PowerValue: 1, User: "rackmonitor", SecretID: "monitor", Role: "primary"}}
	return c, c.Validate()
}
