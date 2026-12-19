// SPDX-License-Identifier: Apache-2.0
package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/palermostest25/RackPilot/internal/nut"
	"github.com/palermostest25/RackPilot/internal/nutmanage"
)

func helper(t *testing.T, idle bool, reloadErr error) (manager, *[]string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "nut")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	var calls []string
	return manager{dir: dir, gid: os.Getgid(), idle: func() bool { return idle }, reload: func(name string, stop bool) error {
		calls = append(calls, name+map[bool]string{true: ":stop", false: ":restart"}[stop])
		return reloadErr
	}}, &calls
}

func request() nutmanage.Request {
	return nutmanage.Request{Device: nut.ManagedDevice{Name: "rack", Driver: "nutdrv_qx", Port: "auto", VendorID: "0665", ProductID: "5161"}, Poll: 5, Alert: 5}
}

func TestPreviewThenApplyWithMatchingConfirmation(t *testing.T) {
	m, calls := helper(t, true, nil)
	r := request()
	prev := m.handle(r)
	if !prev.Available || prev.Revision == "" || len(prev.Files) != 5 {
		t.Fatalf("%+v", prev)
	}
	for name, body := range prev.Files {
		if strings.Contains(body, "PASSWORD") && !strings.Contains(body, "<secret>") && name == "upsd.users" {
			t.Fatal("preview leaks a generated password")
		}
	}
	if entries, _ := os.ReadDir(m.dir); len(entries) != 0 {
		t.Fatal("preview wrote files")
	}
	r.Confirm, r.Revision = "APPLY other", prev.Revision
	if res := m.handle(r); res.Error == "" {
		t.Fatal("wrong confirmation accepted")
	}
	r.Confirm = "APPLY rack"
	res := m.handle(r)
	if res.Error != "" {
		t.Fatal(res.Error)
	}
	for _, name := range names {
		info, err := os.Stat(filepath.Join(m.dir, name))
		if err != nil || info.Mode().Perm() != 0o640 {
			t.Fatalf("%s: %v %v", name, err, info)
		}
	}
	users, _ := os.ReadFile(filepath.Join(m.dir, "upsd.users"))
	if strings.Contains(string(users), "<secret>") {
		t.Fatal("redacted placeholder written instead of a generated password")
	}
	if len(*calls) != 1 || (*calls)[0] != "rack:restart" {
		t.Fatal(*calls)
	}
	// A second preview of the now-managed install works and reports previous files.
	again := m.handle(request())
	if !again.Available || len(again.Previous) != 5 {
		t.Fatalf("%+v", again)
	}
	// Stale revision is refused.
	r.Revision = prev.Revision
	if res := m.handle(r); res.Error == "" {
		t.Fatal("stale revision accepted")
	}
}

func TestRefusesUnmanagedOrModifiedFiles(t *testing.T) {
	m, _ := helper(t, true, nil)
	if err := os.WriteFile(filepath.Join(m.dir, "ups.conf"), []byte("[existing]\n driver=usbhid-ups\n port=auto\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if res := m.handle(request()); res.Available || !strings.Contains(res.Error, "unmanaged") {
		t.Fatalf("%+v", res)
	}
	m2, _ := helper(t, false, nil)
	if res := m2.handle(request()); res.Available || !strings.Contains(res.Error, "existing driver") {
		t.Fatalf("running NUT services must block takeover: %+v", res)
	}
	m3, _ := helper(t, true, nil)
	r := request()
	r.Revision, r.Confirm = m3.handle(r).Revision, "APPLY rack"
	if res := m3.handle(r); res.Error != "" {
		t.Fatal(res.Error)
	}
	f, _ := os.OpenFile(filepath.Join(m3.dir, "upsmon.conf"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("\n# hand edit\n")
	f.Close()
	if res := m3.handle(request()); !strings.Contains(res.Error, "modified") {
		t.Fatalf("hand edit not detected: %+v", res)
	}
}

func TestRefusesSymlinkAndWritableDir(t *testing.T) {
	m, _ := helper(t, true, nil)
	if err := os.Symlink("/etc/passwd", filepath.Join(m.dir, "ups.conf")); err != nil {
		t.Fatal(err)
	}
	if res := m.handle(request()); res.Available {
		t.Fatal("symlink accepted")
	}
	m2, _ := helper(t, true, nil)
	os.Chmod(m2.dir, 0o777)
	if res := m2.handle(request()); res.Available {
		t.Fatal("world-writable directory accepted")
	}
}

func TestFailedRestartRollsBack(t *testing.T) {
	m, calls := helper(t, true, errors.New("no telemetry"))
	r := request()
	r.Revision, r.Confirm = m.handle(r).Revision, "APPLY rack"
	res := m.handle(r)
	if res.Error == "" {
		t.Fatal("failure not reported")
	}
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(m.dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s left behind after rollback", name)
		}
	}
	if len(*calls) != 2 || (*calls)[1] != "rack:stop" {
		t.Fatal(*calls)
	}
}

func TestRequestValidation(t *testing.T) {
	for _, mut := range []func(*nutmanage.Request){
		func(r *nutmanage.Request) { r.Device.Driver = "dummy-ups" },
		func(r *nutmanage.Request) { r.Device.Port = "/etc/shadow" },
		func(r *nutmanage.Request) { r.LAN = "8.8.8.8" },
		func(r *nutmanage.Request) { r.Device.Driver, r.Device.Port = "snmp-ups", "1.1.1.1" },
		func(r *nutmanage.Request) { r.Dead = 6 },
		func(r *nutmanage.Request) { r.Poll = 10 },
		func(r *nutmanage.Request) { r.Alert = 10 },
		func(r *nutmanage.Request) { r.Device.Desc = "x\nSHUTDOWNCMD evil" },
	} {
		r := request()
		mut(&r)
		if _, err := r.Config(); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	r := request()
	r.LAN = "192.168.10.5"
	if c, err := r.Config(); err != nil || c.Mode != "netserver" {
		t.Fatal(c.Mode, err)
	}
}
