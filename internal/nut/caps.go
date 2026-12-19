// SPDX-License-Identifier: Apache-2.0

package nut

import (
	"sort"
	"strings"
	"time"
)

// CommandClass groups instant commands by risk.
type CommandClass string

const (
	ClassHarmless    CommandClass = "harmless"    // beeper, panel test
	ClassTest        CommandClass = "test"        // battery tests: confirm + warnings
	ClassDestructive CommandClass = "destructive" // cuts or cycles output power
	ClassUnknown     CommandClass = "unknown"     // treated as destructive
)

// CommandInfo describes one advertised instant command.
type CommandInfo struct {
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	Class       CommandClass `json:"class"`
	Effect      string       `json:"effect"`
}

// Classify returns the risk class and a human explanation of the effect.
func Classify(cmd string) (CommandClass, string) {
	switch {
	case strings.HasPrefix(cmd, "beeper."):
		return ClassHarmless, "Changes the UPS audible alarm only."
	case strings.HasPrefix(cmd, "test.panel"):
		return ClassHarmless, "Front panel/LED test."
	case cmd == "test.battery.stop", cmd == "calibrate.stop", cmd == "shutdown.stop", cmd == "test.failure.stop":
		return ClassHarmless, "Stops a test or pending shutdown."
	case strings.HasPrefix(cmd, "test.battery.start"):
		return ClassTest, "Runs the battery test. Output stays on in normal operation, but a weak battery can fail under test and drop the load."
	case strings.HasPrefix(cmd, "calibrate."):
		return ClassTest, "Deep runtime calibration: discharges the battery heavily and reduces runtime available for a real outage until recharged."
	case strings.HasPrefix(cmd, "outlet.") && strings.Contains(cmd, ".load.on"):
		return ClassDestructive, "Turns an outlet ON: powers whatever is connected (inrush, unexpected boots)."
	case strings.HasPrefix(cmd, "outlet.") && (strings.Contains(cmd, ".load.off") || strings.Contains(cmd, ".load.cycle")):
		return ClassDestructive, "Cuts power to an outlet/bank. Every load on it loses power immediately."
	case cmd == "load.off", strings.HasPrefix(cmd, "load.off."):
		return ClassDestructive, "Cuts power to ALL UPS outputs immediately."
	case cmd == "load.on", strings.HasPrefix(cmd, "load.on."):
		return ClassDestructive, "Turns UPS output on."
	case cmd == "shutdown.return":
		return ClassDestructive, "Turns UPS output off after the driver's offdelay and back on when mains returns. Delay semantics are driver-specific (see nutdrv_qx ondelay/offdelay)."
	case cmd == "shutdown.stayoff":
		return ClassDestructive, "Turns UPS output off and keeps it off even when mains returns. Requires manual restart."
	case cmd == "shutdown.reboot", cmd == "shutdown.reboot.graceful":
		return ClassDestructive, "Power-cycles UPS output."
	case strings.HasPrefix(cmd, "bypass."):
		return ClassDestructive, "Switches the UPS bypass: loads may lose conditioning or power."
	}
	return ClassUnknown, "Not recognised by RackPilot: treated as destructive."
}

// OutletInfo is a NUT-reported outlet.
type OutletInfo struct {
	Index      string `json:"index"`
	Desc       string `json:"desc"`
	Switchable bool   `json:"switchable"`
	Status     string `json:"status"` // on | off | "" (not reported)
	HasOff     bool   `json:"has_off_cmd"`
	HasOn      bool   `json:"has_on_cmd"`
}

// Num is an optional number: Valid=false means not reported.
type Num struct {
	V     float64 `json:"v"`
	Valid bool    `json:"valid"`
}

func num(vars map[string]string, k string) Num {
	f, ok := Float(vars, k)
	return Num{V: f, Valid: ok}
}

// Snapshot is the decoded state of one UPS.
type Snapshot struct {
	SourceID        string            `json:"source_id"`
	UPS             string            `json:"ups"`
	At              time.Time         `json:"at"`
	Connected       bool              `json:"connected"`
	Error           string            `json:"error,omitempty"`
	LastGood        time.Time         `json:"last_good"`
	Stale           bool              `json:"stale"`
	Status          Status            `json:"status"`
	Charge          Num               `json:"charge"`
	Runtime         Num               `json:"runtime"`
	Load            Num               `json:"load"`
	RealPower       Num               `json:"real_power"`
	RealPowerSource string            `json:"real_power_source"` // reported | estimate_nominal_load | ""
	ApparentPower   Num               `json:"apparent_power"`
	InputVoltage    Num               `json:"input_voltage"`
	OutputVoltage   Num               `json:"output_voltage"`
	InputFrequency  Num               `json:"input_frequency"`
	BatteryVoltage  Num               `json:"battery_voltage"`
	Temperature     Num               `json:"temperature"`
	ChargeLow       Num               `json:"charge_low"`
	RuntimeLow      Num               `json:"runtime_low"`
	Model           string            `json:"model"`
	Manufacturer    string            `json:"manufacturer"`
	Firmware        string            `json:"firmware"`
	Driver          string            `json:"driver"`
	DriverVersion   string            `json:"driver_version"`
	Alarm           string            `json:"alarm,omitempty"`
	Vars            map[string]string `json:"vars"`
	Commands        []CommandInfo     `json:"commands"`
	Writable        map[string]string `json:"writable"`
	Outlets         []OutletInfo      `json:"outlets"`
}

// Decode fills typed fields from raw variables.
func Decode(sourceID, ups string, vars map[string]string, cmds []string, rw map[string]string, at time.Time) Snapshot {
	s := Snapshot{SourceID: sourceID, UPS: ups, At: at, Connected: true, LastGood: at, Vars: vars, Writable: rw}
	s.Status = ParseStatus(vars["ups.status"])
	s.Charge = num(vars, "battery.charge")
	s.Runtime = num(vars, "battery.runtime")
	s.Load = num(vars, "ups.load")
	s.ApparentPower = num(vars, "ups.power")
	s.InputVoltage = num(vars, "input.voltage")
	s.OutputVoltage = num(vars, "output.voltage")
	s.InputFrequency = num(vars, "input.frequency")
	s.BatteryVoltage = num(vars, "battery.voltage")
	s.Temperature = num(vars, "ups.temperature")
	s.ChargeLow = num(vars, "battery.charge.low")
	s.RuntimeLow = num(vars, "battery.runtime.low")
	if rp := num(vars, "ups.realpower"); rp.Valid {
		s.RealPower, s.RealPowerSource = rp, "reported"
	} else if nom := num(vars, "ups.realpower.nominal"); nom.Valid && s.Load.Valid {
		// Labelled estimate: nominal real power × load %. Never derived from VA.
		s.RealPower = Num{V: nom.V * s.Load.V / 100, Valid: true}
		s.RealPowerSource = "estimate_nominal_load"
	}
	s.Model = first(vars, "device.model", "ups.model")
	s.Manufacturer = first(vars, "device.mfr", "ups.mfr")
	s.Firmware = first(vars, "ups.firmware")
	s.Driver = vars["driver.name"]
	s.DriverVersion = first(vars, "driver.version.internal", "driver.version")
	s.Alarm = vars["ups.alarm"]
	for _, c := range cmds {
		cl, eff := Classify(c)
		s.Commands = append(s.Commands, CommandInfo{Name: c, Class: cl, Effect: eff})
	}
	if s.Commands == nil {
		s.Commands = []CommandInfo{}
	}
	idx := map[string]*OutletInfo{}
	for k, v := range vars {
		if !strings.HasPrefix(k, "outlet.") {
			continue
		}
		p := strings.SplitN(k, ".", 3)
		if len(p) < 3 || p[1] == "" || p[1][0] < '0' || p[1][0] > '9' {
			continue
		}
		o := idx[p[1]]
		if o == nil {
			o = &OutletInfo{Index: p[1]}
			idx[p[1]] = o
		}
		switch p[2] {
		case "desc":
			o.Desc = v
		case "switchable":
			o.Switchable = v == "yes" || v == "1" || v == "on"
		case "status":
			o.Status = v
		}
	}
	for _, c := range cmds {
		p := strings.Split(c, ".")
		if len(p) == 4 && p[0] == "outlet" && p[2] == "load" {
			o := idx[p[1]]
			if o == nil {
				o = &OutletInfo{Index: p[1]}
				idx[p[1]] = o
			}
			if p[3] == "off" {
				o.HasOff = true
			}
			if p[3] == "on" {
				o.HasOn = true
			}
		}
	}
	for _, o := range idx {
		s.Outlets = append(s.Outlets, *o)
	}
	sort.Slice(s.Outlets, func(i, j int) bool { return s.Outlets[i].Index < s.Outlets[j].Index })
	if s.Outlets == nil {
		s.Outlets = []OutletInfo{}
	}
	return s
}

func first(vars map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := vars[k]; v != "" {
			return v
		}
	}
	return ""
}
