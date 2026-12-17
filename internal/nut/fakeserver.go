// SPDX-License-Identifier: Apache-2.0

package nut

import (
	"bufio"
	"crypto/tls"
	"net"
	"sort"
	"strings"
	"sync"
)

// FakeUPS is the state of one simulated UPS.
type FakeUPS struct {
	Desc     string
	Vars     map[string]string
	Commands []string
	RW       map[string]string
}

// FakeServer is an in-process upsd used by tests and demo mode. It never
// touches hardware. Instant commands are recorded, not executed, except the
// simulated outlet switching used by the demo.
type FakeServer struct {
	mu       sync.Mutex
	ln       net.Listener
	UPS      map[string]*FakeUPS
	Users    map[string]string // username -> password
	Received []string          // INSTCMD lines received
	TLS      *tls.Config
	// Drop makes the server close every new connection (simulates outage of upsd).
	Drop bool
}

// NewFakeServer starts listening on addr (use "127.0.0.1:0").
func NewFakeServer(addr string) (*FakeServer, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := &FakeServer{ln: ln, UPS: map[string]*FakeUPS{}, Users: map[string]string{}}
	go s.serve()
	return s, nil
}

// Addr returns the listen address.
func (s *FakeServer) Addr() string { return s.ln.Addr().String() }

// Close stops the server.
func (s *FakeServer) Close() error { return s.ln.Close() }

// Set changes a variable.
func (s *FakeServer) Set(ups, key, val string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.UPS[ups]; ok {
		u.Vars[key] = val
	}
}

// Unset removes a variable.
func (s *FakeServer) Unset(ups, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.UPS[ups]; ok {
		delete(u.Vars, key)
	}
}

// Add registers a UPS.
func (s *FakeServer) Add(name string, u *FakeUPS) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u.Vars == nil {
		u.Vars = map[string]string{}
	}
	if u.RW == nil {
		u.RW = map[string]string{}
	}
	s.UPS[name] = u
}

// SetDrop toggles connection dropping.
func (s *FakeServer) SetDrop(v bool) {
	s.mu.Lock()
	s.Drop = v
	s.mu.Unlock()
}

// Commands returns the received INSTCMD lines.
func (s *FakeServer) CommandsReceived() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.Received...)
}

func (s *FakeServer) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		drop := s.Drop
		s.mu.Unlock()
		if drop {
			c.Close()
			continue
		}
		go s.handle(c)
	}
}

func (s *FakeServer) handle(conn net.Conn) {
	defer func() { conn.Close() }()
	rd := bufio.NewReader(conn)
	w := conn
	var user, pass string
	write := func(lines ...string) {
		for _, l := range lines {
			w.Write([]byte(l + "\n"))
		}
	}
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			return
		}
		f, err := Split(strings.TrimRight(line, "\r\n"))
		if err != nil || len(f) == 0 {
			write("ERR UNKNOWN-COMMAND")
			continue
		}
		s.mu.Lock()
		cmd := strings.ToUpper(f[0])
		switch {
		case cmd == "VER":
			write("Network UPS Tools upsd 2.8.1 - fake (RackPilot test double)")
		case cmd == "LOGOUT":
			write("OK Goodbye")
			s.mu.Unlock()
			return
		case cmd == "STARTTLS":
			if s.TLS == nil {
				write("ERR FEATURE-NOT-CONFIGURED")
			} else {
				write("OK STARTTLS")
				tc := tls.Server(conn, s.TLS)
				s.mu.Unlock()
				if err := tc.Handshake(); err != nil {
					return
				}
				conn, rd, w = tc, bufio.NewReader(tc), tc
				continue
			}
		case cmd == "USERNAME" && len(f) == 2:
			user = f[1]
			write("OK")
		case cmd == "PASSWORD" && len(f) == 2:
			pass = f[1]
			write("OK")
		case cmd == "LIST" && len(f) >= 2:
			s.list(write, f[1:])
		case cmd == "GET" && len(f) == 4 && strings.ToUpper(f[1]) == "CMDDESC":
			if _, ok := s.UPS[f[2]]; !ok {
				write("ERR UNKNOWN-UPS")
			} else {
				write("CMDDESC " + f[2] + " " + f[3] + " " + Quote(cmdDescriptions[f[3]]))
			}
		case cmd == "GET" && len(f) == 4 && strings.ToUpper(f[1]) == "VAR":
			u, ok := s.UPS[f[2]]
			if !ok {
				write("ERR UNKNOWN-UPS")
			} else if v, ok := u.Vars[f[3]]; !ok {
				write("ERR VAR-NOT-SUPPORTED")
			} else {
				write("VAR " + f[2] + " " + f[3] + " " + Quote(v))
			}
		case cmd == "INSTCMD" && len(f) >= 3:
			u, ok := s.UPS[f[1]]
			switch {
			case user == "" || s.Users[user] != pass || pass == "":
				write("ERR ACCESS-DENIED")
			case !ok:
				write("ERR UNKNOWN-UPS")
			case !contains(u.Commands, f[2]):
				write("ERR CMD-NOT-SUPPORTED")
			default:
				s.Received = append(s.Received, strings.Join(f[1:], " "))
				// Simulated outlet switching for demo / tests only.
				if strings.HasPrefix(f[2], "outlet.") && (strings.HasSuffix(f[2], ".load.off") || strings.HasSuffix(f[2], ".load.on")) {
					parts := strings.Split(f[2], ".")
					if len(parts) == 4 {
						st := "on"
						if parts[3] == "off" {
							st = "off"
						}
						u.Vars["outlet."+parts[1]+".status"] = st
					}
				}
				write("OK")
			}
		default:
			write("ERR UNKNOWN-COMMAND")
		}
		s.mu.Unlock()
	}
}

func (s *FakeServer) list(write func(...string), args []string) {
	kind := strings.ToUpper(args[0])
	if kind == "UPS" {
		names := make([]string, 0, len(s.UPS))
		for n := range s.UPS {
			names = append(names, n)
		}
		sort.Strings(names)
		write("BEGIN LIST UPS")
		for _, n := range names {
			write("UPS " + n + " " + Quote(s.UPS[n].Desc))
		}
		write("END LIST UPS")
		return
	}
	if len(args) < 2 {
		write("ERR INVALID-ARGUMENT")
		return
	}
	u, ok := s.UPS[args[1]]
	if !ok {
		write("ERR UNKNOWN-UPS")
		return
	}
	q := kind + " " + args[1]
	switch kind {
	case "VAR", "RW":
		m := u.Vars
		if kind == "RW" {
			m = u.RW
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		write("BEGIN LIST " + q)
		for _, k := range keys {
			write(kind + " " + args[1] + " " + k + " " + Quote(m[k]))
		}
		write("END LIST " + q)
	case "CMD":
		write("BEGIN LIST " + q)
		for _, c := range u.Commands {
			write("CMD " + args[1] + " " + c)
		}
		write("END LIST " + q)
	default:
		write("ERR INVALID-ARGUMENT")
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

var cmdDescriptions = map[string]string{
	"beeper.toggle":            "Toggle the UPS beeper",
	"beeper.disable":           "Disable the UPS beeper",
	"beeper.enable":            "Enable the UPS beeper",
	"test.battery.start.quick": "Start a quick battery test",
	"test.battery.stop":        "Stop the battery test",
	"load.off":                 "Turn off the load immediately",
	"load.on":                  "Turn on the load immediately",
	"shutdown.return":          "Turn off the load and return when power is back",
	"shutdown.stayoff":         "Turn off the load and remain off",
	"shutdown.stop":            "Stop a shutdown in progress",
}

// DemoUPS returns a plausible, clearly fictional UPS for demo/tests.
func DemoUPS(name string, outlets int) *FakeUPS {
	u := &FakeUPS{
		Desc: "Demo UPS (simulated)",
		Vars: map[string]string{
			"device.mfr": "Example", "device.model": "Demo 2000 (simulated)", "device.type": "ups",
			"driver.name": "dummy-ups", "driver.version": "2.8.1",
			"ups.status": "OL CHRG", "battery.charge": "100", "battery.runtime": "1800",
			"battery.voltage": "27.2", "input.voltage": "240.1", "input.frequency": "50.0",
			"output.voltage": "240.0", "ups.load": "31", "ups.realpower": "420", "ups.power": "560",
			"ups.realpower.nominal": "1200", "ups.power.nominal": "2000", "ups.temperature": "29.5",
			"ups.firmware": "DEMO-1.0", "ups.beeper.status": "enabled", "battery.charge.low": "20",
			"battery.runtime.low": "300",
		},
		Commands: []string{"beeper.toggle", "test.battery.start.quick", "test.battery.stop", "load.off", "load.on", "shutdown.return", "shutdown.stayoff", "shutdown.stop"},
		RW:       map[string]string{"battery.charge.low": "20", "battery.runtime.low": "300", "ups.delay.shutdown": "20", "ups.delay.start": "30"},
	}
	for i := 1; i <= outlets; i++ {
		n := string(rune('0' + i))
		u.Vars["outlet."+n+".id"] = n
		u.Vars["outlet."+n+".desc"] = "Outlet bank " + n
		u.Vars["outlet."+n+".switchable"] = "yes"
		u.Vars["outlet."+n+".status"] = "on"
		u.Commands = append(u.Commands, "outlet."+n+".load.off", "outlet."+n+".load.on")
	}
	return u
}
