// SPDX-License-Identifier: Apache-2.0

// Package model defines the persisted domain types shared by the engine,
// adapters and API. Types are plain data; behaviour lives elsewhere.
package model

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"
)

// SystemKind classifies an inventory entry.
type SystemKind string

const (
	KindLinux       SystemKind = "linux"
	KindWindows     SystemKind = "windows"
	KindMacOS       SystemKind = "macos"
	KindProxmoxNode SystemKind = "proxmox_node"
	KindGuest       SystemKind = "guest"
	KindTrueNAS     SystemKind = "truenas"
	KindNAS         SystemKind = "nas"
	KindAppliance   SystemKind = "appliance"
	KindServer      SystemKind = "server" // physical server managed via BMC
	KindPiKVM       SystemKind = "pikvm"
	KindWoL         SystemKind = "wol_only"
	KindNetwork     SystemKind = "network"
	KindManual      SystemKind = "manual"
)

// AllKinds lists kinds in UI order.
var AllKinds = []SystemKind{KindLinux, KindWindows, KindMacOS, KindProxmoxNode, KindGuest, KindTrueNAS, KindNAS, KindAppliance, KindServer, KindPiKVM, KindWoL, KindNetwork, KindManual}

// PowerState is an observed state. unknown, unreachable, on and off are
// distinct: unreachable is never treated as off.
type PowerState string

const (
	StateUnknown     PowerState = "unknown"
	StateUnreachable PowerState = "unreachable"
	StateOn          PowerState = "on"
	StateOff         PowerState = "off"
	StateBooting     PowerState = "booting"
	StateStopping    PowerState = "stopping"
	StateReady       PowerState = "ready"
)

// Evidence binds an observation to its source, identity and age.
type Evidence struct {
	SystemID string     `json:"system_id"`
	State    PowerState `json:"state"`
	Source   string     `json:"source"` // method type that produced it
	// Trusted marks evidence that is independent and identity-bound enough to
	// justify cutting power (e.g. hypervisor reports guest stopped, BMC
	// reports chassis off, agent acknowledged poweroff AND BMC confirms).
	Trusted bool      `json:"trusted"`
	At      time.Time `json:"at"`
	Detail  string    `json:"detail,omitempty"`
}

// Fresh reports whether the evidence is younger than maxAge.
func (e Evidence) Fresh(now time.Time, maxAge time.Duration) bool {
	return !e.At.IsZero() && now.Sub(e.At) <= maxAge && now.Sub(e.At) >= -time.Minute
}

// MethodType names an adapter.
type MethodType string

const (
	MAgent        MethodType = "agent"
	MProxmoxGuest MethodType = "proxmox_guest"
	MProxmoxNode  MethodType = "proxmox_node"
	MRedfish      MethodType = "redfish"
	MIPMI         MethodType = "ipmi"
	MRelay        MethodType = "arduino_relay"
	MWoL          MethodType = "wol"
	MPiKVM        MethodType = "pikvm_atx"
	MNUTOutlet    MethodType = "nut_outlet"
	MTrueNAS      MethodType = "truenas"
	MKemp         MethodType = "kemp"
	MManual       MethodType = "manual"
	MProbe        MethodType = "probe"
	MDemo         MethodType = "demo"
)

// Role of a method.
const (
	RoleObserve  = "observe"
	RoleShutdown = "shutdown"
	RoleStart    = "start"
)

// Method is one way of observing or controlling a system. One physical
// system may have several (agent + BMC + WoL) instead of duplicate entries.
type Method struct {
	Type          MethodType        `json:"type"`
	Roles         []string          `json:"roles"`
	IntegrationID string            `json:"integration_id,omitempty"`
	Params        map[string]string `json:"params,omitempty"`
	Commissioned  bool              `json:"commissioned"`
}

// HasRole reports whether the method provides a role.
func (m Method) HasRole(r string) bool {
	for _, x := range m.Roles {
		if x == r {
			return true
		}
	}
	return false
}

// Probe is a typed readiness check (no arbitrary shell).
type Probe struct {
	Type       string `json:"type"` // tcp | https | http
	Target     string `json:"target"`
	Path       string `json:"path,omitempty"`
	PinSHA256  string `json:"pin_sha256,omitempty"` // https: pinned leaf certificate
	TimeoutSec int    `json:"timeout_sec,omitempty"`
}

// System is an inventory entry.
type System struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Kind      SystemKind `json:"kind"`
	Tags      []string   `json:"tags"`
	SiteID    string     `json:"site_id"`
	GroupIDs  []string   `json:"group_ids"`
	Host      string     `json:"host"`
	MACs      []string   `json:"macs"`
	OS        string     `json:"os"`
	Notes     string     `json:"notes"`
	ParentID  string     `json:"parent_id,omitempty"` // guest -> proxmox node system
	VMID      int        `json:"vmid,omitempty"`
	GuestType string     `json:"guest_type,omitempty"` // qemu | lxc
	// Identity is what Proxmox keeps with this guest for life (creation time,
	// UUID) and its last known name. Set by the guest sync, never by clients.
	Identity  []string `json:"identity,omitempty"`
	DomainID  string   `json:"domain_id"`
	OutletIDs []string `json:"outlet_ids"`
	DependsOn []string `json:"depends_on"`
	Methods   []Method `json:"methods"`

	AlwaysOn     bool `json:"always_on"`
	Critical     bool `json:"critical"`
	ControlPlane bool `json:"control_plane"` // controller, its network path, NUT source

	WattsOn      float64 `json:"watts_on"`
	WattsStandby float64 `json:"watts_standby"`
	WattsSource  string  `json:"watts_source"` // manual | measured | device | estimate

	ShutdownTimeoutSec int `json:"shutdown_timeout_sec"`
	StartTimeoutSec    int `json:"start_timeout_sec"`
	MaxAttempts        int `json:"max_attempts"`
	StartStage         int `json:"start_stage"`
	StartDelaySec      int `json:"start_delay_sec"`
	Priority           int `json:"priority"` // lower sheds first during outages

	ScheduleExcluded bool       `json:"schedule_excluded"`
	Maintenance      bool       `json:"maintenance"`
	PausedUntil      *time.Time `json:"paused_until,omitempty"`
	RestorePolicy    string     `json:"restore_policy"` // previous | always | never
	Readiness        []Probe    `json:"readiness"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Paused reports whether the system is excluded from normal actions now.
func (s System) Paused(now time.Time) bool {
	return s.Maintenance || (s.PausedUntil != nil && now.Before(*s.PausedUntil))
}

// MethodsFor returns methods offering a role, in declared order.
func (s System) MethodsFor(role string) []Method {
	var out []Method
	for _, m := range s.Methods {
		if m.HasRole(role) {
			out = append(out, m)
		}
	}
	return out
}

// Defaults fills zero values with conservative defaults.
func (s *System) Defaults() {
	if s.ShutdownTimeoutSec <= 0 {
		s.ShutdownTimeoutSec = 180
	}
	if s.StartTimeoutSec <= 0 {
		s.StartTimeoutSec = 600
	}
	if s.MaxAttempts <= 0 {
		s.MaxAttempts = 1
	}
	if s.RestorePolicy == "" {
		s.RestorePolicy = "previous"
	}
	if s.WattsSource == "" {
		s.WattsSource = "manual"
	}
	if s.Tags == nil {
		s.Tags = []string{}
	}
	if s.GroupIDs == nil {
		s.GroupIDs = []string{}
	}
	if s.MACs == nil {
		s.MACs = []string{}
	}
	if s.OutletIDs == nil {
		s.OutletIDs = []string{}
	}
	if s.DependsOn == nil {
		s.DependsOn = []string{}
	}
	if s.Methods == nil {
		s.Methods = []Method{}
	}
	if s.Readiness == nil {
		s.Readiness = []Probe{}
	}
}

var macRe = regexp.MustCompile(`^([0-9a-fA-F]{2}[:-]){5}[0-9a-fA-F]{2}$`)
var hostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252})$`)

// ValidMAC validates a MAC address.
func ValidMAC(s string) bool { return macRe.MatchString(s) }

// ValidHost validates a hostname or IP literal (no scheme, no spaces).
func ValidHost(s string) bool {
	if s == "" {
		return false
	}
	if net.ParseIP(strings.Trim(s, "[]")) != nil {
		return true
	}
	return hostRe.MatchString(s) && !strings.Contains(s, "..")
}

// Validate checks a system for structural errors.
func (s *System) Validate() error {
	var errs []string
	if strings.TrimSpace(s.Name) == "" || len(s.Name) > 80 {
		errs = append(errs, "name is required (max 80 characters)")
	}
	known := false
	for _, k := range AllKinds {
		if k == s.Kind {
			known = true
		}
	}
	if !known {
		errs = append(errs, fmt.Sprintf("unknown kind %q", s.Kind))
	}
	if s.Host != "" && !ValidHost(s.Host) {
		errs = append(errs, "host must be a hostname or IP address")
	}
	for _, m := range s.MACs {
		if !ValidMAC(m) {
			errs = append(errs, fmt.Sprintf("invalid MAC %q", m))
		}
	}
	if s.WattsOn < 0 || s.WattsStandby < 0 || s.WattsOn > 20000 || s.WattsStandby > 20000 {
		errs = append(errs, "watts must be between 0 and 20000")
	}
	if s.WattsStandby > s.WattsOn && s.WattsOn > 0 {
		errs = append(errs, "standby watts cannot exceed on watts")
	}
	if s.ShutdownTimeoutSec < 10 || s.ShutdownTimeoutSec > 7200 {
		errs = append(errs, "shutdown timeout must be 10–7200 s")
	}
	if s.StartTimeoutSec < 10 || s.StartTimeoutSec > 7200 {
		errs = append(errs, "start timeout must be 10–7200 s")
	}
	if s.MaxAttempts < 1 || s.MaxAttempts > 5 {
		errs = append(errs, "max attempts must be 1–5 (no indefinite retries)")
	}
	if s.Kind == KindGuest {
		if s.ParentID == "" || s.VMID <= 0 {
			errs = append(errs, "guests need a parent Proxmox node and VMID")
		}
		if s.GuestType != "qemu" && s.GuestType != "lxc" {
			errs = append(errs, "guest type must be qemu or lxc")
		}
	}
	switch s.RestorePolicy {
	case "previous", "always", "never":
	default:
		errs = append(errs, "restore policy must be previous, always or never")
	}
	for _, d := range s.DependsOn {
		if d == s.ID {
			errs = append(errs, "a system cannot depend on itself")
		}
	}
	for _, p := range s.Readiness {
		if p.Type != "tcp" && p.Type != "http" && p.Type != "https" {
			errs = append(errs, "readiness probe type must be tcp, http or https")
		}
		h, _, err := net.SplitHostPort(p.Target)
		if err != nil || !ValidHost(h) {
			errs = append(errs, "readiness target must be host:port")
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Site is a physical location / independent power environment.
type Site struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Timezone     string `json:"timezone"`
	TariffID     string `json:"tariff_id"`
	Colocation   bool   `json:"colocation"`
	WoLBroadcast string `json:"wol_broadcast"` // e.g. 192.168.50.255
	WoLRelay     string `json:"wol_relay_agent_id"`
	MaxParallel  int    `json:"max_parallel"`
}

// Group is an ordering/scheduling group.
type Group struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	MaxParallel int    `json:"max_parallel"`
}

// UPSRef points at a UPS on a NUT source.
type UPSRef struct {
	SourceID string `json:"source_id"`
	UPS      string `json:"ups"`
}

// OutagePolicy holds per-domain outage knobs. Values are editable examples.
type OutagePolicy struct {
	DebounceSec          int      `json:"debounce_sec"`
	GraceSec             int      `json:"grace_sec"`
	MinChargePct         float64  `json:"min_charge_pct"`
	MinRuntimeSec        int      `json:"min_runtime_sec"`
	RuntimeReserveSec    int      `json:"runtime_reserve_sec"`
	CriticalChargePct    float64  `json:"critical_charge_pct"`
	MaxOutageSec         int      `json:"max_outage_sec"`
	ShedLowPriority      bool     `json:"shed_low_priority"`
	ShedPriorityBelow    int      `json:"shed_priority_below"`
	CancelIfMainsReturns bool     `json:"cancel_if_mains_returns"`
	StaleAfterSec        int      `json:"stale_after_sec"`
	StaleIsOutage        bool     `json:"stale_is_outage"` // separately opted-in failsafe
	RecoveryStableSec    int      `json:"recovery_stable_sec"`
	MinRechargePct       float64  `json:"min_recharge_pct"`
	StaggerSec           int      `json:"stagger_sec"`
	MaxParallelBoots     int      `json:"max_parallel_boots"`
	RecoveryMode         string   `json:"recovery_mode"` // previous | list | remain_off
	RecoveryList         []string `json:"recovery_list"`
	SuppressSchedules    bool     `json:"suppress_schedules"`
	ExpectedShutdownSec  int      `json:"expected_shutdown_sec"` // measured worst case + margin
	// OutletCut cuts this domain's commissioned, cut-enabled outlets once
	// the outage shutdown has finished, and switches them back on first
	// during recovery so loads set to "power on after AC loss" boot.
	OutletCut bool `json:"outlet_cut"`
}

// DefaultOutagePolicy returns editable starting values.
func DefaultOutagePolicy() OutagePolicy {
	return OutagePolicy{
		DebounceSec: 30, GraceSec: 120, MinChargePct: 50, MinRuntimeSec: 600, RuntimeReserveSec: 300,
		CriticalChargePct: 30, MaxOutageSec: 900, ShedLowPriority: false, ShedPriorityBelow: 0,
		CancelIfMainsReturns: true, StaleAfterSec: 60, StaleIsOutage: false, RecoveryStableSec: 300,
		MinRechargePct: 50, StaggerSec: 30, MaxParallelBoots: 2, RecoveryMode: "previous",
		RecoveryList: []string{}, SuppressSchedules: true, ExpectedShutdownSec: 420,
	}
}

// Validate checks bounds.
func (p OutagePolicy) Validate() error {
	var errs []string
	chk := func(ok bool, msg string) {
		if !ok {
			errs = append(errs, msg)
		}
	}
	chk(p.DebounceSec >= 0 && p.DebounceSec <= 600, "debounce 0–600 s")
	chk(p.GraceSec >= 0 && p.GraceSec <= 7200, "grace 0–7200 s")
	chk(p.MinChargePct >= 0 && p.MinChargePct <= 100, "minimum charge 0–100 %")
	chk(p.CriticalChargePct >= 0 && p.CriticalChargePct <= p.MinChargePct, "critical charge must be ≤ minimum charge")
	chk(p.MinRuntimeSec >= 0 && p.MinRuntimeSec <= 86400, "minimum runtime 0–86400 s")
	chk(p.RuntimeReserveSec >= 0 && p.RuntimeReserveSec <= 7200, "runtime reserve 0–7200 s")
	chk(p.MaxOutageSec >= 0 && p.MaxOutageSec <= 86400, "max outage 0–86400 s")
	chk(p.StaleAfterSec >= 10 && p.StaleAfterSec <= 3600, "stale after 10–3600 s")
	chk(p.RecoveryStableSec >= 0 && p.RecoveryStableSec <= 7200, "recovery stable 0–7200 s")
	chk(p.MinRechargePct >= 0 && p.MinRechargePct <= 100, "min recharge 0–100 %")
	chk(p.StaggerSec >= 0 && p.StaggerSec <= 3600, "stagger 0–3600 s")
	chk(p.MaxParallelBoots >= 1 && p.MaxParallelBoots <= 50, "max parallel boots 1–50")
	chk(p.ExpectedShutdownSec >= 30 && p.ExpectedShutdownSec <= 7200, "expected shutdown duration 30–7200 s")
	switch p.RecoveryMode {
	case "previous", "list", "remain_off":
	default:
		errs = append(errs, "recovery mode must be previous, list or remain_off")
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Domain is a power domain: the loads fed by one or more UPSs.
type Domain struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	SiteID      string       `json:"site_id"`
	UPS         []UPSRef     `json:"ups"`
	AlwaysOn    bool         `json:"always_on"`
	Policy      OutagePolicy `json:"policy"`
	OutageArmed bool         `json:"outage_armed"`
	// PolicyOwner documents who acts on power loss: "native" (NUT upsmon
	// only, RackPilot observes), "coexist" (RackPilot orchestrates graceful
	// shutdown earlier; native NUT remains the last line), "rackpilot".
	PolicyOwner string `json:"policy_owner"`
}

// Outlet is a physically switchable outlet or bank.
type Outlet struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	DomainID           string `json:"domain_id"`
	Source             string `json:"source"` // nut | manual | tapo | shelly
	NUTSourceID        string `json:"nut_source_id,omitempty"`
	UPS                string `json:"ups,omitempty"`
	Index              string `json:"index,omitempty"` // NUT outlet.N, or the Shelly switch channel
	ReportedSwitchable bool   `json:"reported_switchable"`
	Commissioned       bool   `json:"commissioned"`
	CutEnabled         bool   `json:"cut_enabled"` // off by default, separate from OS shutdown permission
	AlwaysOn           bool   `json:"always_on"`
	Notes              string `json:"notes"`
	// Smart plugs. Host is the plug's LAN address. DeviceID and Model are
	// set by the server when the plug is connected and bind the outlet to
	// that physical device: a different plug at the same address is refused.
	Host     string `json:"host,omitempty"`
	DeviceID string `json:"device_id,omitempty"`
	Model    string `json:"model,omitempty"`
	// UnverifiedGraceMin lets the owner cut this outlet after a load that
	// has no independent off evidence (no BMC or hypervisor) acknowledged
	// its shutdown and then stopped answering for this many minutes.
	// 0 keeps the strict rule: trusted off evidence for every load.
	UnverifiedGraceMin int `json:"unverified_grace_min"`
	// StandbyMaxW, when set on a metering plug, also requires the plug to
	// draw no more than this many watts before it is cut.
	StandbyMaxW float64 `json:"standby_max_w"`
}

// SmartPlug reports whether the outlet is a network smart plug.
func (o Outlet) SmartPlug() bool { return o.Source == "tapo" || o.Source == "shelly" }

// SecretID is the vault entry holding a smart plug's credentials.
func (o Outlet) SecretID() string { return "outlet:" + o.ID }

// TLSConfig pins or trusts a server certificate. Disabling verification is
// not offered.
type TLSConfig struct {
	PinSHA256  string `json:"pin_sha256,omitempty"` // hex SHA-256 of leaf certificate DER
	CAPEM      string `json:"ca_pem,omitempty"`
	ServerName string `json:"server_name,omitempty"`
}

// Capability is a typed, sourced capability statement.
type Capability struct {
	Name      string    `json:"name"`
	Supported bool      `json:"supported"`
	Safe      bool      `json:"safe"`
	Source    string    `json:"source"`
	CheckedAt time.Time `json:"checked_at"`
	Detail    string    `json:"detail,omitempty"`
}

// Integration is an API/BMC endpoint with its credentials.
type Integration struct {
	ID           string            `json:"id"`
	Type         MethodType        `json:"type"`
	Name         string            `json:"name"`
	Endpoint     string            `json:"endpoint"` // https://host:port or host
	Username     string            `json:"username,omitempty"`
	HasSecret    bool              `json:"has_secret"`
	TLS          TLSConfig         `json:"tls"`
	Params       map[string]string `json:"params,omitempty"`
	SiteID       string            `json:"site_id"`
	Status       string            `json:"status"`
	LastChecked  time.Time         `json:"last_checked"`
	LastError    string            `json:"last_error,omitempty"`
	Version      string            `json:"version,omitempty"`
	Capabilities []Capability      `json:"capabilities"`
}

// SecretID returns the vault key for the integration credential.
func (i Integration) SecretID() string { return "integration:" + i.ID }

// NUTSource is an upsd endpoint.
type NUTSource struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Host      string   `json:"host"`
	Port      int      `json:"port"`
	TLS       bool     `json:"tls"`
	PinSHA256 string   `json:"pin_sha256,omitempty"`
	Username  string   `json:"username,omitempty"`
	HasSecret bool     `json:"has_secret"`
	PollSec   int      `json:"poll_sec"`
	UPS       []string `json:"ups"`
	Managed   bool     `json:"managed"` // config managed by local helper
	SiteID    string   `json:"site_id"`
	AlwaysOn  bool     `json:"always_on_confirmed"`
}

// SecretID returns the vault key.
func (n NUTSource) SecretID() string { return "nut:" + n.ID }

// Targets selects systems.
type Targets struct {
	Groups  []string `json:"groups"`
	Systems []string `json:"systems"`
	Domains []string `json:"domains"`
	Sites   []string `json:"sites"`
}

// Empty reports whether nothing is selected.
func (t Targets) Empty() bool {
	return len(t.Groups)+len(t.Systems)+len(t.Domains)+len(t.Sites) == 0
}

// Schedule is a paired nightly shutdown/startup rule.
type Schedule struct {
	ID                        string     `json:"id"`
	Name                      string     `json:"name"`
	Enabled                   bool       `json:"enabled"`
	Armed                     bool       `json:"armed"` // false = monitor/dry-run
	Targets                   Targets    `json:"targets"`
	Days                      [7]bool    `json:"days"` // index 0 = Sunday, of the shutdown day
	ShutdownAt                string     `json:"shutdown_at"`
	StartAt                   string     `json:"start_at"`
	StartEnabled              bool       `json:"start_enabled"`
	WarningMin                int        `json:"warning_min"`
	Exceptions                []string   `json:"exceptions"` // YYYY-MM-DD shutdown dates to skip
	PauseUntil                *time.Time `json:"pause_until,omitempty"`
	CatchUpMin                int        `json:"catch_up_min"`
	Timezone                  string     `json:"timezone"` // empty = controller default
	BlockIfWarningUndelivered bool       `json:"block_if_warning_undelivered"`
	OutletCut                 bool       `json:"outlet_cut"`
	// ActiveSince is set by the controller when the schedule is created,
	// re-enabled or its timing changes. Occurrences before it are neither
	// run nor reported as missed.
	ActiveSince *time.Time `json:"active_since,omitempty"`
}

var hhmm = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// ParseHHMM returns minutes after midnight.
func ParseHHMM(s string) (int, error) {
	if !hhmm.MatchString(s) {
		return 0, fmt.Errorf("time %q must be HH:MM (24h)", s)
	}
	return int(s[0]-'0')*600 + int(s[1]-'0')*60 + int(s[3]-'0')*10 + int(s[4]-'0'), nil
}

// Validate checks a schedule.
func (s Schedule) Validate() error {
	var errs []string
	if strings.TrimSpace(s.Name) == "" {
		errs = append(errs, "name required")
	}
	a, err := ParseHHMM(s.ShutdownAt)
	if err != nil {
		errs = append(errs, err.Error())
	}
	b, err2 := ParseHHMM(s.StartAt)
	if s.StartEnabled && err2 != nil {
		errs = append(errs, err2.Error())
	}
	if err == nil && err2 == nil && a == b {
		errs = append(errs, "shutdown and start times must differ")
	}
	if s.WarningMin < 0 || s.WarningMin > 240 {
		errs = append(errs, "warning must be 0–240 minutes")
	}
	if s.CatchUpMin < 0 || s.CatchUpMin > 240 {
		errs = append(errs, "catch-up window must be 0–240 minutes")
	}
	any := false
	for _, d := range s.Days {
		any = any || d
	}
	if !any {
		errs = append(errs, "select at least one day")
	}
	if s.Targets.Empty() {
		errs = append(errs, "select at least one target")
	}
	for _, e := range s.Exceptions {
		if _, err := time.Parse("2006-01-02", e); err != nil {
			errs = append(errs, fmt.Sprintf("exception %q must be YYYY-MM-DD", e))
		}
	}
	if s.Timezone != "" {
		if _, err := time.LoadLocation(s.Timezone); err != nil {
			errs = append(errs, "unknown timezone")
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// TOUPeriod is a time-of-use rate window.
type TOUPeriod struct {
	Name string  `json:"name"`
	Days [7]bool `json:"days"`
	From string  `json:"from"`
	To   string  `json:"to"` // exclusive; From > To crosses midnight
	Rate float64 `json:"rate"`
}

// Tariff is an electricity price.
type Tariff struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	Currency     string      `json:"currency"`
	FlatPerKWh   float64     `json:"flat_per_kwh"`
	TOU          []TOUPeriod `json:"tou"`
	FixedDaily   float64     `json:"fixed_daily"`
	TaxInclusive bool        `json:"tax_inclusive"`
	Free         bool        `json:"free"` // e.g. colocation included power
	Notes        string      `json:"notes"`
}

// Validate checks a tariff.
func (t Tariff) Validate() error {
	if t.FlatPerKWh < 0 || t.FlatPerKWh > 100 || t.FixedDaily < 0 {
		return errors.New("rates must be non-negative and below 100 per kWh")
	}
	if len(t.Currency) != 3 {
		return errors.New("currency must be an ISO 4217 code like AUD")
	}
	for _, p := range t.TOU {
		if _, err := ParseHHMM(p.From); err != nil {
			return err
		}
		if _, err := ParseHHMM(p.To); err != nil {
			return err
		}
		if p.Rate < 0 || p.Rate > 100 {
			return errors.New("TOU rate must be 0–100")
		}
	}
	return nil
}

// Severity of events/notifications.
type Severity string

const (
	SevInfo     Severity = "info"
	SevNotice   Severity = "notice"
	SevWarning  Severity = "warning"
	SevCritical Severity = "critical"
)

// SeverityRank orders severities.
func SeverityRank(s Severity) int {
	switch s {
	case SevNotice:
		return 1
	case SevWarning:
		return 2
	case SevCritical:
		return 3
	}
	return 0
}

// Notifier is a delivery channel.
type Notifier struct {
	ID          string            `json:"id"`
	Type        string            `json:"type"` // ntfy | webhook | smtp | gotify | telegram | discord
	Name        string            `json:"name"`
	Enabled     bool              `json:"enabled"`
	URL         string            `json:"url"`
	Topic       string            `json:"topic,omitempty"`
	Username    string            `json:"username,omitempty"`
	HasSecret   bool              `json:"has_secret"`
	Params      map[string]string `json:"params,omitempty"`
	MinSeverity Severity          `json:"min_severity"`
	Events      []string          `json:"events"` // empty = all
	QuietStart  string            `json:"quiet_start"`
	QuietEnd    string            `json:"quiet_end"`
	QuietBypass Severity          `json:"quiet_bypass"` // severity that ignores quiet hours
	Actions     bool              `json:"actions"`      // include action buttons
	CooldownSec int               `json:"cooldown_sec"`
	TLS         TLSConfig         `json:"tls"`
}

// SecretID returns the vault key.
func (n Notifier) SecretID() string { return "notifier:" + n.ID }
