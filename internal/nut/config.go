// SPDX-License-Identifier: Apache-2.0

package nut

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strings"
)

// ManagedConfig is the typed input for rendering NUT configuration on a host
// where the RackPilot helper is installed. It is the only way RackPilot
// writes NUT files; secrets are injected by the helper from the vault payload
// and never appear in previews.
type ManagedConfig struct {
	Mode    string          `json:"mode"` // standalone | netserver | netclient
	Devices []ManagedDevice `json:"devices"`
	Listen  []ListenAddr    `json:"listen"`
	Users   []ManagedUser   `json:"users"`
	Monitor []MonitorLine   `json:"monitor"`
	// upsmon timing (NUT defaults when zero)
	PollFreq      int    `json:"pollfreq"`
	PollFreqAlert int    `json:"pollfreqalert"`
	HostSync      int    `json:"hostsync"`
	DeadTime      int    `json:"deadtime"`
	FinalDelay    int    `json:"finaldelay"`
	ShutdownCmd   string `json:"shutdown_cmd"` // fixed allowlist
}

// ManagedDevice is one ups.conf section.
type ManagedDevice struct {
	Name         string `json:"name"`
	Driver       string `json:"driver"`
	Port         string `json:"port"`
	VendorID     string `json:"vendorid,omitempty"`
	ProductID    string `json:"productid,omitempty"`
	Desc         string `json:"desc,omitempty"`
	Subdriver    string `json:"subdriver,omitempty"`
	OnDelay      int    `json:"ondelay,omitempty"`
	OffDelay     int    `json:"offdelay,omitempty"`
	PollInterval int    `json:"pollinterval,omitempty"`
}

// ListenAddr is an upsd LISTEN line.
type ListenAddr struct {
	Addr string `json:"addr"`
	Port int    `json:"port"`
}

// ManagedUser is an upsd.users entry. Password comes from a secret.
type ManagedUser struct {
	Name     string   `json:"name"`
	SecretID string   `json:"secret_id"`
	Upsmon   string   `json:"upsmon,omitempty"` // primary | secondary | ""
	Instcmds []string `json:"instcmds,omitempty"`
}

// MonitorLine is an upsmon MONITOR line.
type MonitorLine struct {
	UPS        string `json:"ups"` // name@host[:port]
	PowerValue int    `json:"power_value"`
	User       string `json:"user"`
	SecretID   string `json:"secret_id"`
	Role       string `json:"role"` // primary | secondary
}

// SupportedDrivers is the allowlist offered by the wizard. Additional NUT
// drivers exist; the list covers USB/serial/SNMP families seen in homelabs.
var SupportedDrivers = map[string]string{
	"usbhid-ups":    "USB HID power device class (APC, Eaton, CyberPower, many others)",
	"nutdrv_qx":     "Megatec/Q1 family over USB or serial (many PowerShield, Mecer, generic units). Successor to blazer_usb/blazer_ser.",
	"blazer_usb":    "Deprecated Megatec/Q1 USB driver; prefer nutdrv_qx",
	"blazer_ser":    "Deprecated Megatec/Q1 serial driver; prefer nutdrv_qx",
	"snmp-ups":      "Network management card via SNMP",
	"apc_modbus":    "APC Modbus (USB/serial/TCP)",
	"bcmxcp_usb":    "Eaton/Powerware BCM/XCP over USB",
	"riello_usb":    "Riello USB",
	"tripplite_usb": "Older Tripp Lite USB",
	"dummy-ups":     "Simulation / repeater (no hardware)",
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
var hexIDRe = regexp.MustCompile(`^[0-9a-fA-F]{4}$`)
var portRe = regexp.MustCompile(`^(auto|/dev/[A-Za-z0-9_./-]{1,64}|[A-Za-z0-9.-]{1,253})$`)
var monitorRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+@[A-Za-z0-9.:\[\]-]+$`)

// AllowedShutdownCmds are the only SHUTDOWNCMD values RackPilot will render.
var AllowedShutdownCmds = []string{"/sbin/shutdown -h +0", "/sbin/shutdown -h now", "/usr/sbin/shutdown -h now", "/usr/bin/systemctl poweroff"}

// Validate checks the config structurally.
func (c ManagedConfig) Validate() error {
	var errs []string
	switch c.Mode {
	case "standalone", "netserver", "netclient":
	default:
		errs = append(errs, "mode must be standalone, netserver or netclient")
	}
	seen := map[string]bool{}
	usb := map[string]string{}
	for _, d := range c.Devices {
		if !nameRe.MatchString(d.Name) {
			errs = append(errs, fmt.Sprintf("invalid device name %q", d.Name))
		}
		if seen[d.Name] {
			errs = append(errs, "duplicate device "+d.Name)
		}
		seen[d.Name] = true
		if _, ok := SupportedDrivers[d.Driver]; !ok {
			errs = append(errs, fmt.Sprintf("driver %q is not in the supported list", d.Driver))
		}
		if !portRe.MatchString(d.Port) {
			errs = append(errs, "invalid port for "+d.Name)
		}
		if (d.VendorID != "" && !hexIDRe.MatchString(d.VendorID)) || (d.ProductID != "" && !hexIDRe.MatchString(d.ProductID)) {
			errs = append(errs, "vendorid/productid must be 4 hex digits")
		}
		if d.VendorID != "" {
			k := strings.ToLower(d.VendorID + ":" + d.ProductID + ":" + d.Port)
			if other, ok := usb[k]; ok {
				errs = append(errs, fmt.Sprintf("devices %s and %s claim the same USB device: never run two drivers against one UPS", other, d.Name))
			}
			usb[k] = d.Name
		}
		if strings.ContainsAny(d.Desc, "\"\\\n") || len(d.Desc) > 100 {
			errs = append(errs, "description must not contain quotes, backslashes or newlines")
		}
		if d.Subdriver != "" && !nameRe.MatchString(strings.ReplaceAll(d.Subdriver, " ", "_")) {
			errs = append(errs, "invalid subdriver")
		}
		if d.OnDelay < 0 || d.OffDelay < 0 || d.OnDelay > 9999 || d.OffDelay > 9999 {
			errs = append(errs, "delays out of range")
		}
	}
	if c.Mode != "netclient" && len(c.Devices) == 0 {
		errs = append(errs, "at least one device is required unless mode is netclient")
	}
	for _, l := range c.Listen {
		if net.ParseIP(l.Addr) == nil {
			errs = append(errs, fmt.Sprintf("listen address %q must be an IP literal", l.Addr))
		}
		if l.Port < 1 || l.Port > 65535 {
			errs = append(errs, "listen port out of range")
		}
		if ip := net.ParseIP(l.Addr); ip != nil && ip.IsUnspecified() {
			errs = append(errs, "listening on all interfaces (0.0.0.0/::) is refused by the wizard; bind to the LAN address that the controller uses")
		}
	}
	for _, u := range c.Users {
		if !nameRe.MatchString(u.Name) || u.SecretID == "" {
			errs = append(errs, "user needs a valid name and a stored password")
		}
		if u.Upsmon != "" && u.Upsmon != "primary" && u.Upsmon != "secondary" {
			errs = append(errs, "upsmon role must be primary or secondary")
		}
		for _, ic := range u.Instcmds {
			if ic == "ALL" {
				errs = append(errs, "instcmds ALL is refused: list specific commands")
			} else if !ValidName(ic) {
				errs = append(errs, "invalid instcmd "+ic)
			}
		}
	}
	for _, m := range c.Monitor {
		if !monitorRe.MatchString(m.UPS) {
			errs = append(errs, "MONITOR target must be ups@host")
		}
		if m.Role != "primary" && m.Role != "secondary" {
			errs = append(errs, "MONITOR role must be primary or secondary")
		}
		if m.PowerValue < 0 || m.PowerValue > 10 {
			errs = append(errs, "power value 0–10")
		}
		if !nameRe.MatchString(m.User) || m.SecretID == "" {
			errs = append(errs, "MONITOR needs a user and stored password")
		}
	}
	if c.ShutdownCmd != "" {
		ok := false
		for _, a := range AllowedShutdownCmds {
			ok = ok || a == c.ShutdownCmd
		}
		if !ok {
			errs = append(errs, "SHUTDOWNCMD must be one of the allowlisted commands")
		}
	}
	for _, v := range []int{c.PollFreq, c.PollFreqAlert, c.HostSync, c.DeadTime, c.FinalDelay} {
		if v < 0 || v > 3600 {
			errs = append(errs, "upsmon timing values 0–3600 s")
			break
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

const managedHeader = "# Managed by RackPilot helper. Edits here are detected and the wizard will refuse to overwrite them.\n"

// Render produces file contents. resolve returns a secret by id; pass a
// redacting resolver for previews.
func (c ManagedConfig) Render(resolve func(id string) (string, error)) (map[string]string, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	files := map[string]string{}
	files["nut.conf"] = managedHeader + "MODE=" + c.Mode + "\n"

	var b strings.Builder
	b.WriteString(managedHeader)
	b.WriteString("maxretry = 3\n")
	devs := append([]ManagedDevice{}, c.Devices...)
	sort.Slice(devs, func(i, j int) bool { return devs[i].Name < devs[j].Name })
	for _, d := range devs {
		fmt.Fprintf(&b, "\n[%s]\n\tdriver = %s\n\tport = %s\n", d.Name, d.Driver, d.Port)
		if d.VendorID != "" {
			fmt.Fprintf(&b, "\tvendorid = %s\n", strings.ToLower(d.VendorID))
		}
		if d.ProductID != "" {
			fmt.Fprintf(&b, "\tproductid = %s\n", strings.ToLower(d.ProductID))
		}
		if d.Subdriver != "" {
			fmt.Fprintf(&b, "\tsubdriver = \"%s\"\n", d.Subdriver)
		}
		if d.OnDelay > 0 {
			fmt.Fprintf(&b, "\tondelay = %d\n", d.OnDelay)
		}
		if d.OffDelay > 0 {
			fmt.Fprintf(&b, "\toffdelay = %d\n", d.OffDelay)
		}
		if d.PollInterval > 0 {
			fmt.Fprintf(&b, "\tpollinterval = %d\n", d.PollInterval)
		}
		if d.Desc != "" {
			fmt.Fprintf(&b, "\tdesc = \"%s\"\n", d.Desc)
		}
	}
	if c.Mode != "netclient" {
		files["ups.conf"] = b.String()
		var u strings.Builder
		u.WriteString(managedHeader)
		if len(c.Listen) == 0 {
			u.WriteString("LISTEN 127.0.0.1 3493\nLISTEN ::1 3493\n")
		}
		for _, l := range c.Listen {
			fmt.Fprintf(&u, "LISTEN %s %d\n", l.Addr, l.Port)
		}
		files["upsd.conf"] = u.String()
		var us strings.Builder
		us.WriteString(managedHeader)
		users := append([]ManagedUser{}, c.Users...)
		sort.Slice(users, func(i, j int) bool { return users[i].Name < users[j].Name })
		for _, usr := range users {
			pw, err := resolve(usr.SecretID)
			if err != nil {
				return nil, fmt.Errorf("user %s: %w", usr.Name, err)
			}
			if strings.ContainsAny(pw, "\n\r\"") {
				return nil, errors.New("NUT passwords must not contain quotes or newlines")
			}
			fmt.Fprintf(&us, "\n[%s]\n\tpassword = \"%s\"\n", usr.Name, pw)
			if usr.Upsmon != "" {
				fmt.Fprintf(&us, "\tupsmon %s\n", usr.Upsmon)
			}
			if len(usr.Instcmds) > 0 {
				fmt.Fprintf(&us, "\tinstcmds = %s\n", strings.Join(usr.Instcmds, " "))
			}
		}
		files["upsd.users"] = us.String()
	}
	var m strings.Builder
	m.WriteString(managedHeader)
	for _, ml := range c.Monitor {
		pw, err := resolve(ml.SecretID)
		if err != nil {
			return nil, err
		}
		if strings.ContainsAny(pw, " \n\r\"") {
			return nil, errors.New("MONITOR passwords must not contain spaces, quotes or newlines")
		}
		fmt.Fprintf(&m, "MONITOR %s %d %s %s %s\n", ml.UPS, ml.PowerValue, ml.User, pw, ml.Role)
	}
	cmd := c.ShutdownCmd
	if cmd == "" {
		cmd = "/sbin/shutdown -h +0"
	}
	fmt.Fprintf(&m, "SHUTDOWNCMD \"%s\"\n", cmd)
	for _, kv := range []struct {
		k string
		v int
	}{{"POLLFREQ", c.PollFreq}, {"POLLFREQALERT", c.PollFreqAlert}, {"HOSTSYNC", c.HostSync}, {"DEADTIME", c.DeadTime}, {"FINALDELAY", c.FinalDelay}} {
		if kv.v > 0 {
			fmt.Fprintf(&m, "%s %d\n", kv.k, kv.v)
		}
	}
	m.WriteString("POWERDOWNFLAG /etc/killpower\n")
	files["upsmon.conf"] = m.String()
	return files, nil
}

// RedactedResolver is used for previews.
func RedactedResolver(string) (string, error) { return "<secret>", nil }

// IsManaged reports whether a file was written by RackPilot.
func IsManaged(content string) bool { return strings.HasPrefix(content, managedHeader) }

// ExistingDevice is a section parsed from an existing ups.conf.
type ExistingDevice struct {
	Name      string `json:"name"`
	Driver    string `json:"driver"`
	Port      string `json:"port"`
	VendorID  string `json:"vendorid,omitempty"`
	ProductID string `json:"productid,omitempty"`
	Desc      string `json:"desc,omitempty"`
}

// ParseUpsConf extracts non-secret device fields from ups.conf content. It
// ignores every key other than an allowlist so serials and SNMP communities
// never leave the host.
func ParseUpsConf(content string) []ExistingDevice {
	var out []ExistingDevice
	var cur *ExistingDevice
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			out = append(out, ExistingDevice{Name: strings.Trim(line, "[]")})
			cur = &out[len(out)-1]
			continue
		}
		if cur == nil {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), "\"")
		switch k {
		case "driver":
			cur.Driver = v
		case "port":
			cur.Port = v
		case "vendorid":
			cur.VendorID = strings.ToLower(v)
		case "productid":
			cur.ProductID = strings.ToLower(v)
		case "desc":
			cur.Desc = v
		}
	}
	return out
}

// ConflictsWith reports devices in existing that claim the same hardware as
// planned devices under a different section (two drivers, one UPS).
func ConflictsWith(existing []ExistingDevice, planned []ManagedDevice) []string {
	var out []string
	for _, p := range planned {
		for _, e := range existing {
			if e.Name == p.Name {
				continue
			}
			sameUSB := p.VendorID != "" && strings.EqualFold(p.VendorID, e.VendorID) && strings.EqualFold(p.ProductID, e.ProductID)
			samePort := p.Port != "auto" && p.Port != "" && p.Port == e.Port
			if sameUSB || samePort {
				out = append(out, fmt.Sprintf("%s (%s) would claim the same device as existing %s (%s)", p.Name, p.Driver, e.Name, e.Driver))
			}
		}
	}
	return out
}
