// SPDX-License-Identifier: Apache-2.0

// rackpilot-nut-helper is a foreground maintenance tool for a dedicated,
// locally managed NUT installation. Stop it after commissioning.
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/nut"
	"github.com/palermostest25/RackPilot/internal/nutmanage"
)

func group(name string) int {
	g, e := user.LookupGroup(name)
	if e != nil {
		log.Fatal(e)
	}
	id, e := strconv.Atoi(g.Gid)
	if e != nil {
		log.Fatal(e)
	}
	return id
}
func main() {
	if os.Geteuid() != 0 {
		log.Fatal("run as root during a maintenance window")
	}
	gid, acl := group("nut"), group("rackpilot")
	ln, e := net.Listen("unix", nutmanage.Socket)
	if e != nil {
		log.Fatal(e)
	}
	defer ln.Close()
	if os.Chown(nutmanage.Socket, 0, acl) != nil || os.Chmod(nutmanage.Socket, 0660) != nil {
		log.Fatal("could not restrict maintenance socket")
	}
	log.Print("NUT helper ready. Stop with Ctrl+C after commissioning.")
	m := manager{dir: "/etc/nut", gid: gid, reload: reload, idle: idle}
	for {
		conn, e := ln.Accept()
		if e != nil {
			return
		}
		_ = conn.SetDeadline(time.Now().Add(55 * time.Second))
		var r nutmanage.Request
		dec := json.NewDecoder(io.LimitReader(conn, 16384))
		dec.DisallowUnknownFields()
		if dec.Decode(&r) == nil {
			_ = json.NewEncoder(conn).Encode(m.handle(r))
		}
		conn.Close()
	}
}

type manager struct {
	dir    string
	gid    int
	reload func(string, bool) error
	idle   func() bool
}

var names = []string{"nut.conf", "ups.conf", "upsd.conf", "upsd.users", "upsmon.conf"}

const manifest = ".rackpilot-managed"

type record struct {
	Request nutmanage.Request
	Digest  string
}

func digest(files map[string]string) string {
	h := sha256.New()
	for _, name := range names {
		fmt.Fprintf(h, "%s\x00%s\x00", name, files[name])
	}
	return hex.EncodeToString(h.Sum(nil))
}
func (m manager) inspect() (map[string]string, record, error) {
	old := map[string]string{}
	var rec record
	info, e := os.Lstat(m.dir)
	if e != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return nil, rec, errors.New("requires a dedicated, protected /etc/nut directory")
	}
	for _, name := range append(names, manifest) {
		path := filepath.Join(m.dir, name)
		info, e = os.Lstat(path)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil || !info.Mode().IsRegular() || info.Size() > 65536 {
			return nil, rec, errors.New("unexpected NUT file or symlink")
		}
		data, e := os.ReadFile(path)
		if e != nil {
			return nil, rec, e
		}
		old[name] = string(data)
	}
	if len(old) == 0 {
		if !m.idle() {
			return nil, rec, errors.New("existing driver, server or monitor detected, or unavailable systemd. Keep external management")
		}
		return old, rec, nil
	}
	if len(old) != 6 || json.Unmarshal([]byte(old[manifest]), &rec) != nil || rec.Digest != digest(old) {
		return nil, rec, errors.New("unmanaged or modified NUT files detected. Existing protection will not be overwritten")
	}
	return old, rec, nil
}
func (m manager) write(name, value string) error {
	f, e := os.CreateTemp(m.dir, ".stage-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.WriteString(value); e == nil && name != manifest {
		e = f.Chown(-1, m.gid)
		if e == nil {
			e = f.Chmod(0640)
		}
	}
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(m.dir, name))
}
func (m manager) install(files map[string]string) error {
	for _, name := range append(names, manifest) {
		if value, ok := files[name]; ok {
			if e := m.write(name, value); e != nil {
				return e
			}
		} else if e := os.Remove(filepath.Join(m.dir, name)); e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	dir, e := os.Open(m.dir)
	if e != nil {
		return e
	}
	defer dir.Close()
	return dir.Sync()
}
func (m manager) handle(r nutmanage.Request) nutmanage.Reply {
	var out nutmanage.Reply
	fail := func(msg string) nutmanage.Reply { out.Error = msg; out.Available = false; return out }
	cfg, e := r.Config()
	if e != nil {
		return fail(e.Error())
	}
	out.Files, e = cfg.Render(nut.RedactedResolver)
	if e != nil {
		return fail(e.Error())
	}
	old, rec, e := m.inspect()
	if e != nil {
		return fail(e.Error())
	}
	if len(old) > 0 {
		previous, e := rec.Request.Config()
		if e != nil {
			return fail("cannot validate previous configuration")
		}
		out.Previous, _ = previous.Render(nut.RedactedResolver)
		if rec.Request.Device.Name != r.Device.Name {
			return fail("renaming a live driver is unsupported")
		}
	}
	key := sha256.Sum256([]byte(digest(old) + digest(out.Files)))
	out.Revision = hex.EncodeToString(key[:])
	if r.Confirm == "" {
		out.Available = true
		out.Message = "Review all five files. Apply restarts the local NUT driver, server and emergency monitor."
		return out
	}
	if r.Confirm != "APPLY "+r.Device.Name || r.Revision != out.Revision {
		return fail("preview changed or confirmation does not match")
	}
	var buf [24]byte
	rand.Read(buf[:])
	files, e := cfg.Render(func(string) (string, error) { return hex.EncodeToString(buf[:]), nil })
	if e != nil {
		return fail("render failed")
	}
	r.Confirm = ""
	r.Revision = ""
	b, e := json.Marshal(record{Request: r, Digest: digest(files)})
	if e != nil {
		return fail("manifest failed")
	}
	files[manifest] = string(b)
	dir, e := os.MkdirTemp(m.dir, ".backup-")
	if e != nil {
		return fail("cannot create backup")
	}
	for k, v := range old {
		if os.WriteFile(filepath.Join(dir, k), []byte(v), 0600) != nil {
			return fail("backup failed")
		}
	}
	if m.install(files) != nil || m.reload(r.Device.Name, false) != nil {
		if m.install(old) != nil || m.reload(r.Device.Name, len(old) == 0) != nil {
			return fail("apply and rollback failed. Recover locally from " + dir)
		}
		return fail("apply or post-restart check failed. Previous configuration restored")
	}
	out.Message = "Telemetry verified and NUT monitor active. Previous files backed up in " + dir
	return out
}
func system(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C"}
	b, e := cmd.Output()
	return string(b), e
}
func idle() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	active, e := system(ctx, "list-units", "--no-legend", "--state=active,activating", "nut-driver@*.service", "nut-server.service", "nut-monitor.service")
	return e == nil && strings.TrimSpace(active) == ""
}
func reload(name string, stop bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if stop {
		_, e := system(ctx, "stop", "nut-monitor.service", "nut-server.service", "nut-driver.target")
		return e
	}
	for _, unit := range []string{"nut-driver-enumerator.service", "nut-driver.target", "nut-server.service"} {
		if _, e := system(ctx, "restart", unit); e != nil {
			return e
		}
	}
	for ctx.Err() == nil {
		c := nut.NewClient(nut.Config{Addr: "127.0.0.1:3493", Timeout: 2 * time.Second})
		vars, e := c.Vars(ctx, name)
		c.Close()
		if e == nil {
			st := nut.ParseStatus(vars["ups.status"])
			if !st.Online || st.OnBattery || st.LowBattery || st.FSD || st.Off {
				return errors.New("healthy mains required")
			}
			if _, e = system(ctx, "restart", "nut-monitor.service"); e != nil {
				return e
			}
			_, e = system(ctx, "is-active", "--quiet", "nut-monitor.service")
			return e
		}
		time.Sleep(time.Second)
	}
	return ctx.Err()
}
