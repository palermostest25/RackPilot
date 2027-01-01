// SPDX-License-Identifier: Apache-2.0

// Package settings is the single schema for every operational setting. The
// API validates against it and the Settings screen is rendered from it, so no
// operational option exists only in a file. Installation-only options (data
// directory, bind address, port) are deliberately not here: they are flags /
// environment written by the installer (see docs/INSTALL-LINUX.md).
package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/store"
)

// Type of a setting value.
type Type string

const (
	Bool   Type = "bool"
	Int    Type = "int"
	Float  Type = "float"
	String Type = "string"
	Enum   Type = "enum"
	List   Type = "list" // list of strings
)

// Def describes one setting.
type Def struct {
	Key       string   `json:"key"`
	Section   string   `json:"section"`
	Label     string   `json:"label"`
	Help      string   `json:"help"`
	Type      Type     `json:"type"`
	Default   any      `json:"default"`
	Min       *float64 `json:"min,omitempty"`
	Max       *float64 `json:"max,omitempty"`
	Unit      string   `json:"unit,omitempty"`
	Options   []string `json:"options,omitempty"`
	Expert    bool     `json:"expert"`
	Dangerous bool     `json:"dangerous"`
	// Validate optionally performs extra checks.
	Validate func(v any) error `json:"-"`
}

func f(v float64) *float64 { return &v }

// Defs is the authoritative schema.
var Defs = []Def{
	{Key: "general.display_name", Section: "General", Label: "Display name", Help: "Name shown in the header, page title and notifications.", Type: String, Default: "RackPilot"},
	{Key: "general.timezone", Section: "General", Label: "Timezone", Help: "IANA timezone for schedules and reports. Sites may override it.", Type: String, Default: "Australia/Perth", Validate: validTZ},
	{Key: "general.currency", Section: "General", Label: "Currency", Help: "ISO 4217 code used for cost estimates.", Type: String, Default: "AUD", Validate: func(v any) error {
		if s, _ := v.(string); len(s) != 3 {
			return fmt.Errorf("use a 3-letter code such as AUD")
		}
		return nil
	}},
	{Key: "general.base_url", Section: "General", Label: "Controller URL", Help: "URL phones and agents use to reach this controller (LAN/VPN address, e.g. https://pikvm.lan:8787). Used in enrollment commands and notification links. Must not be a public internet address unless you have put authentication in front of it.", Type: String, Default: "", Validate: validURLOrEmpty},
	{Key: "general.controller_watts", Section: "General", Label: "Controller power draw", Help: "Incremental draw of the always-on controller, included when comparing old vs new topology.", Type: Float, Default: 0.0, Min: f(0), Max: f(500), Unit: "W"},

	{Key: "automation.armed", Section: "Automation", Label: "Automation master switch", Help: "When off, every scheduled and outage job runs as a dry run and no power command is sent. Individual schedules and power domains must also be armed.", Type: Bool, Default: false, Dangerous: true},
	{Key: "automation.continue_independent", Section: "Automation", Label: "Continue independent branches", Help: "If one guest is blocked, continue shutting down systems that do not depend on it. The blocked guest's host, shared storage and outlets stay powered either way.", Type: Bool, Default: true},
	{Key: "automation.max_parallel", Section: "Automation", Label: "Parallel actions per site", Help: "Maximum simultaneous shutdown/start requests per site.", Type: Int, Default: 4.0, Min: f(1), Max: f(32)},
	{Key: "automation.verify_poll_sec", Section: "Automation", Label: "Verification poll interval", Help: "How often a pending shutdown/start is re-checked.", Type: Int, Default: 5.0, Min: f(2), Max: f(60), Unit: "s", Expert: true},
	{Key: "automation.evidence_max_age_sec", Section: "Automation", Label: "Maximum evidence age", Help: "Power-state evidence older than this is treated as unknown before cutting outlets or starting hosts.", Type: Int, Default: 60.0, Min: f(10), Max: f(600), Unit: "s", Expert: true},
	{Key: "automation.independent_host_start", Section: "Automation", Label: "Start hosts independently", Help: "Send each host its own startup request without waiting for another host to boot. Shutdown order, outlet checks and UPS recovery limits still apply.", Type: Bool, Default: false},
	{Key: "automation.recover_blocked_guests", Section: "Automation", Label: "Recover guests when host shutdown is blocked", Help: "With Proxmox managing boot, restore only guests RackPilot stopped if their host shutdown was blocked before dispatch. Failed tests recover immediately. Nightly schedules recover at wake time. Normal boots stay with Proxmox.", Type: Bool, Default: false},
	{Key: "automation.guest_boot_grace_sec", Section: "Automation", Label: "Let Proxmox start its own guests", Help: "On startup RackPilot waits this long for Proxmox to start guests by itself (start at boot) before it sends a start request for one that is still stopped. Set to 0 to leave all guest starts to Proxmox. Guests with Start at boot disabled will stay off.", Type: Int, Default: 300.0, Min: f(0), Max: f(3600), Unit: "s"},
	{Key: "automation.sync_guests", Section: "Automation", Label: "Keep Proxmox guests up to date", Help: "Every VM and container on a Proxmox host that RackPilot shuts down joins the shutdown by itself, and deleted ones leave it. Checked hourly, before the warning and again when the shutdown starts. To keep one out, edit it under Systems and turn on Exclude from schedules. Its host then stays on while it runs.", Type: Bool, Default: true},
	{Key: "automation.host_task_wait_min", Section: "Automation", Label: "Wait for running host tasks", Help: "If Proxmox is running a backup or another task when a scheduled shutdown is due, wait up to this long before giving up. No guest is stopped while waiting.", Type: Int, Default: 30.0, Min: f(0), Max: f(180), Unit: "min"},
	{Key: "automation.idle_nas_shutdown", Section: "Automation", Label: "Shut down an unused NAS on its own", Help: "If a Proxmox host has to stay on, still shut down TrueNAS when nothing uses it: no network storage in Proxmox, no SMB service, no NFS or iSCSI clients, no running jobs, apps or VMs. If any of that is true or cannot be checked, the NAS stays on.", Type: Bool, Default: false},
	{Key: "automation.startup_readiness_sec", Section: "Automation", Label: "Default readiness wait", Help: "Time to wait for a started system to become ready before reporting failure (no power cycling is attempted).", Type: Int, Default: 600.0, Min: f(30), Max: f(3600), Unit: "s", Expert: true},

	{Key: "scheduler.catch_up_min", Section: "Scheduler", Label: "Missed event catch-up window", Help: "If the controller was down when a shutdown was due, run it late only within this window. Otherwise it is recorded as missed and skipped.", Type: Int, Default: 10.0, Min: f(0), Max: f(240), Unit: "min"},
	{Key: "scheduler.warning_min", Section: "Scheduler", Label: "Default warning", Help: "Default advance notice before a scheduled shutdown.", Type: Int, Default: 30.0, Min: f(0), Max: f(240), Unit: "min"},
	{Key: "scheduler.check_min", Section: "Scheduler", Label: "Check before shutdown", Help: "How long before a scheduled shutdown RackPilot starts checking for problems and tells you about them. It checks every 10 minutes until the shutdown.", Type: Int, Default: 120.0, Min: f(15), Max: f(720), Unit: "min"},
	{Key: "scheduler.max_delay_min", Section: "Scheduler", Label: "Maximum total delay", Help: "Upper bound for delays requested from phones per occurrence.", Type: Int, Default: 360.0, Min: f(15), Max: f(1440), Unit: "min"},

	{Key: "telemetry.poll_sec", Section: "Telemetry", Label: "UPS poll interval", Help: "Default NUT polling interval (sources may override).", Type: Int, Default: 5.0, Min: f(2), Max: f(120), Unit: "s"},
	{Key: "telemetry.inventory_poll_sec", Section: "Telemetry", Label: "Inventory refresh", Help: "How often system power states are refreshed while idle.", Type: Int, Default: 60.0, Min: f(15), Max: f(3600), Unit: "s"},
	{Key: "telemetry.flush_sec", Section: "Telemetry", Label: "History write interval", Help: "Telemetry is aggregated in memory and written in batches to limit storage wear.", Type: Int, Default: 300.0, Min: f(60), Max: f(3600), Unit: "s", Expert: true},

	{Key: "retention.audit_days", Section: "Retention", Label: "Activity history", Help: "Audit/activity events older than this are pruned. Export first if you need longer history.", Type: Int, Default: 365.0, Min: f(30), Max: f(3650), Unit: "days"},
	{Key: "retention.minute_days", Section: "Retention", Label: "Minute telemetry", Help: "Per-minute UPS history kept for charts.", Type: Int, Default: 14.0, Min: f(1), Max: f(90), Unit: "days"},
	{Key: "retention.hour_days", Section: "Retention", Label: "Hourly telemetry", Help: "Hourly rollups kept for energy reports.", Type: Int, Default: 730.0, Min: f(30), Max: f(3650), Unit: "days"},
	{Key: "retention.jobs_days", Section: "Retention", Label: "Finished jobs", Help: "Completed job records kept for review.", Type: Int, Default: 180.0, Min: f(7), Max: f(3650), Unit: "days"},

	{Key: "notify.route_warning", Section: "Notifications", Label: "Before shutdown", Help: "Choose a destination in Phone app → Notifications. App uses ntfy until a phone is paired.", Type: Enum, Default: "app", Options: []string{"app", "ntfy", "off"}, Expert: true},
	{Key: "notify.route_shutdown", Section: "Notifications", Label: "Shutdown complete", Help: "Choose a destination in Phone app → Notifications. App uses ntfy until a phone is paired.", Type: Enum, Default: "app", Options: []string{"app", "ntfy", "off"}, Expert: true},
	{Key: "notify.route_startup", Section: "Notifications", Label: "Startup complete", Help: "Choose a destination in Phone app → Notifications. App uses ntfy until a phone is paired.", Type: Enum, Default: "app", Options: []string{"app", "ntfy", "off"}, Expert: true},
	{Key: "notify.route_failure", Section: "Notifications", Label: "Routine blocked or failed", Help: "Choose a destination in Phone app → Notifications. App uses ntfy until a phone is paired.", Type: Enum, Default: "ntfy", Options: []string{"app", "ntfy", "off"}, Expert: true},
	{Key: "notify.route_ups", Section: "Notifications", Label: "UPS and outlet events", Help: "Choose whether ntfy sends this alert in Phone app → Notifications.", Type: Enum, Default: "ntfy", Options: []string{"ntfy", "off"}, Expert: true},
	{Key: "notify.route_climate", Section: "Notifications", Label: "Cooler and climate events", Help: "Choose whether ntfy sends this alert in Phone app → Notifications.", Type: Enum, Default: "ntfy", Options: []string{"ntfy", "off"}, Expert: true},
	{Key: "notify.route_progress", Section: "Notifications", Label: "Job progress and step details", Help: "Choose whether ntfy sends this alert in Phone app → Notifications.", Type: Enum, Default: "off", Options: []string{"ntfy", "off"}, Expert: true},
	{Key: "notify.route_changes", Section: "Notifications", Label: "Schedule changes", Help: "Choose whether ntfy sends this alert in Phone app → Notifications.", Type: Enum, Default: "off", Options: []string{"ntfy", "off"}, Expert: true},
	{Key: "notify.route_activity", Section: "Notifications", Label: "Sign-ins and controller activity", Help: "Choose whether ntfy sends this alert in Phone app → Notifications.", Type: Enum, Default: "off", Options: []string{"ntfy", "off"}, Expert: true},
	{Key: "notify.daily_summary", Section: "Notifications", Label: "Daily summary", Help: "Send a short daily summary at 08:00 local time.", Type: Bool, Default: false},
	{Key: "notify.action_token_min", Section: "Notifications", Label: "Action link lifetime", Help: "Phone action buttons expire after this long or when the plan changes state.", Type: Int, Default: 120.0, Min: f(5), Max: f(720), Unit: "min"},
	{Key: "notify.retry_max", Section: "Notifications", Label: "Delivery retries", Help: "Retries for a failed notification with exponential backoff. Shutdown safety never depends on delivery.", Type: Int, Default: 3.0, Min: f(0), Max: f(10), Expert: true},

	{Key: "auth.session_idle_min", Section: "Security", Label: "Session idle timeout", Help: "Sign out after this much inactivity.", Type: Int, Default: 720.0, Min: f(5), Max: f(10080), Unit: "min"},
	{Key: "auth.session_max_hours", Section: "Security", Label: "Session maximum age", Help: "Sessions end after this regardless of activity.", Type: Int, Default: 168.0, Min: f(1), Max: f(2160), Unit: "h"},
	{Key: "auth.reauth_min", Section: "Security", Label: "Re-authentication window", Help: "Dangerous actions (arming, outlet control, backups with secrets, user changes) require your password again after this long.", Type: Int, Default: 5.0, Min: f(1), Max: f(60), Unit: "min"},
	{Key: "auth.login_attempts", Section: "Security", Label: "Login attempts per 15 min", Help: "Per-IP and per-user limit before temporary lockout.", Type: Int, Default: 10.0, Min: f(3), Max: f(100)},
	{Key: "auth.enrollment_enabled", Section: "Security", Label: "Allow agent enrollment", Help: "Agents can only enroll with a short-lived single-use token generated here, and still require your approval.", Type: Bool, Default: true},
	{Key: "net.allowed_origins", Section: "Security", Label: "Extra allowed origins", Help: "Additional browser origins (e.g. a reverse-proxy URL) accepted for state-changing requests. The controller URL is always allowed.", Type: List, Default: []any{}, Expert: true},
	{Key: "net.trusted_proxies", Section: "Security", Label: "Trusted reverse proxies", Help: "Proxy IPs/CIDRs whose X-Forwarded-For / X-Forwarded-Proto headers are honoured. Leave empty if you connect directly.", Type: List, Default: []any{}, Expert: true, Validate: validCIDRList},

	{Key: "backup.auto_enabled", Section: "Backups", Label: "Automatic backups", Help: "Consistent SQLite snapshots in the data directory's backups folder. Secrets stay encrypted with the master key — back that key up separately.", Type: Bool, Default: true},
	{Key: "backup.interval_hours", Section: "Backups", Label: "Backup interval", Help: "Time between automatic backups.", Type: Int, Default: 24.0, Min: f(1), Max: f(720), Unit: "h"},
	{Key: "backup.keep", Section: "Backups", Label: "Backups to keep", Help: "Older automatic backups are deleted.", Type: Int, Default: 14.0, Min: f(1), Max: f(365)},

	{Key: "energy.month_mode", Section: "Energy", Label: "Month length", Help: "Calendar months, or a fixed 30-day month for comparisons.", Type: Enum, Default: "calendar", Options: []string{"calendar", "30d"}},
	{Key: "energy.default_tariff", Section: "Energy", Label: "Default tariff", Help: "Tariff used by sites without their own.", Type: String, Default: "", Expert: true},

	{Key: "ui.default_theme", Section: "Interface", Label: "Default theme", Help: "Theme for new sessions; each browser can override it.", Type: Enum, Default: "system", Options: []string{"system", "light", "dark"}},
	{Key: "updates.check", Section: "Interface", Label: "Check for updates", Help: "Once a day ask GitHub for the latest release tag. No data about your installation is sent.", Type: Bool, Default: true},
	{Key: "updates.auto", Section: "Interface", Label: "Install updates automatically", Help: "When a newer release is out and no job is active, install it with the installer's upgrade: cold data snapshot, readiness check and automatic rollback. A release that fails is not retried automatically. Linux and PiKVM installs only.", Type: Bool, Default: true},
}

var byKey = func() map[string]*Def {
	m := map[string]*Def{}
	for i := range Defs {
		m[Defs[i].Key] = &Defs[i]
	}
	return m
}()

// Lookup returns a definition.
func Lookup(key string) (*Def, bool) {
	d, ok := byKey[key]
	return d, ok
}

func validTZ(v any) error {
	s, _ := v.(string)
	if _, err := time.LoadLocation(s); err != nil || s == "" {
		return fmt.Errorf("unknown timezone %q", s)
	}
	return nil
}

func validURLOrEmpty(v any) error {
	s, _ := v.(string)
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return fmt.Errorf("must be an http(s) URL without credentials")
	}
	return nil
}

func validCIDRList(v any) error {
	for _, e := range toStrings(v) {
		if _, _, err := net.ParseCIDR(e); err != nil && net.ParseIP(e) == nil {
			return fmt.Errorf("%q is not an IP or CIDR", e)
		}
	}
	return nil
}

func toStrings(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Coerce validates and normalises a value for a definition.
func Coerce(d *Def, v any) (any, error) {
	switch d.Type {
	case Bool:
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("%s: expected true/false", d.Label)
		}
		return b, nil
	case Int, Float:
		n, ok := v.(float64)
		if !ok {
			return nil, fmt.Errorf("%s: expected a number", d.Label)
		}
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, fmt.Errorf("%s: invalid number", d.Label)
		}
		if d.Type == Int && n != math.Trunc(n) {
			return nil, fmt.Errorf("%s: expected a whole number", d.Label)
		}
		if d.Min != nil && n < *d.Min {
			return nil, fmt.Errorf("%s: minimum is %v%s", d.Label, *d.Min, unitSuffix(d))
		}
		if d.Max != nil && n > *d.Max {
			return nil, fmt.Errorf("%s: maximum is %v%s", d.Label, *d.Max, unitSuffix(d))
		}
		v = n
	case String:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s: expected text", d.Label)
		}
		if len(s) > 2048 {
			return nil, fmt.Errorf("%s: too long", d.Label)
		}
		v = strings.TrimSpace(s)
	case Enum:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s: expected one of %v", d.Label, d.Options)
		}
		found := false
		for _, o := range d.Options {
			found = found || o == s
		}
		if !found {
			return nil, fmt.Errorf("%s: expected one of %v", d.Label, d.Options)
		}
	case List:
		l := toStrings(v)
		if l == nil {
			if _, ok := v.([]any); !ok {
				return nil, fmt.Errorf("%s: expected a list", d.Label)
			}
			l = []string{}
		}
		if len(l) > 64 {
			return nil, fmt.Errorf("%s: too many entries", d.Label)
		}
		out := make([]any, len(l))
		for i, s := range l {
			out[i] = strings.TrimSpace(s)
		}
		v = out
	}
	if d.Validate != nil {
		if err := d.Validate(v); err != nil {
			return nil, fmt.Errorf("%s: %w", d.Label, err)
		}
	}
	return v, nil
}

func unitSuffix(d *Def) string {
	if d.Unit == "" {
		return ""
	}
	return " " + d.Unit
}

// Service caches settings in memory.
type Service struct {
	st      *store.Store
	writers sync.Mutex
	mu      sync.RWMutex
	v       map[string]any
	// OnChange is called after a successful update with the changed keys.
	OnChange func(keys []string)
}

// New loads settings.
func New(ctx context.Context, st *store.Store) (*Service, error) {
	s := &Service{st: st, v: map[string]any{}}
	return s, s.Reload(ctx)
}

// Reload re-reads the store.
func (s *Service) Reload(ctx context.Context) error {
	s.writers.Lock()
	defer s.writers.Unlock()
	raw, err := s.st.AllSettings(ctx)
	if err != nil {
		return err
	}
	v := map[string]any{}
	for _, d := range Defs {
		v[d.Key] = d.Default
		if r, ok := raw[d.Key]; ok {
			var x any
			if json.Unmarshal([]byte(r), &x) == nil {
				if c, err := Coerce(byKey[d.Key], x); err == nil {
					v[d.Key] = c
				}
			}
		}
	}
	s.mu.Lock()
	s.v = v
	s.mu.Unlock()
	return nil
}

// All returns a copy of current values.
func (s *Service) All() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]any, len(s.v))
	for k, v := range s.v {
		out[k] = v
	}
	return out
}

// Update validates and stores values atomically. Unknown keys are rejected.
func (s *Service) Update(ctx context.Context, in map[string]any) ([]string, error) {
	raw := map[string]string{}
	norm := map[string]any{}
	for k, v := range in {
		d, ok := byKey[k]
		if !ok {
			return nil, fmt.Errorf("unknown setting %q", k)
		}
		c, err := Coerce(d, v)
		if err != nil {
			return nil, err
		}
		b, _ := json.Marshal(c)
		raw[k] = string(b)
		norm[k] = c
	}
	s.writers.Lock()
	if err := s.st.SetSettings(ctx, raw); err != nil {
		s.writers.Unlock()
		return nil, err
	}
	s.mu.Lock()
	for k, v := range norm {
		s.v[k] = v
	}
	s.mu.Unlock()
	s.writers.Unlock()
	keys := make([]string, 0, len(norm))
	for k := range norm {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if s.OnChange != nil {
		s.OnChange(keys)
	}
	return keys, nil
}

// Bool returns a bool setting.
func (s *Service) Bool(k string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, _ := s.v[k].(bool)
	return b
}

// Int returns an int setting.
func (s *Service) Int(k string) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n, _ := s.v[k].(float64)
	return int(n)
}

// Float returns a float setting.
func (s *Service) Float(k string) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n, _ := s.v[k].(float64)
	return n
}

// String returns a string setting.
func (s *Service) String(k string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, _ := s.v[k].(string)
	return v
}

// Strings returns a list setting.
func (s *Service) Strings(k string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return toStrings(s.v[k])
}

// Location returns the configured timezone.
func (s *Service) Location() *time.Location {
	loc, err := time.LoadLocation(s.String("general.timezone"))
	if err != nil {
		return time.UTC
	}
	return loc
}

// Duration returns an int setting multiplied by unit.
func (s *Service) Duration(k string, unit time.Duration) time.Duration {
	return time.Duration(s.Int(k)) * unit
}
