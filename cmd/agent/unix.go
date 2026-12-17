// SPDX-License-Identifier: Apache-2.0
//go:build linux || darwin

package main

import (
	"context"

	"github.com/palermostest25/RackPilot/internal/fleet/wire"
	"golang.org/x/sys/unix"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
)

func serve(c config) error {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	loop(ctx, c)
	return nil
}
func identityPath() string {
	if runtime.GOOS == "darwin" {
		return "/Library/RackPilotAgent/identity"
	}
	if d := os.Getenv("CREDENTIALS_DIRECTORY"); d != "" {
		return filepath.Join(d, "identity")
	}
	return "/etc/rackpilot-agent/identity"
}
func platformInfo(i *wire.Info) {
	var u unix.Utsname
	if unix.Uname(&u) == nil {
		i.Release = unix.ByteSliceToString(u.Release[:])
	}

	i.Uptime = uptime()
}
func poweroff(ctx context.Context) error {
	if runtime.GOOS == "darwin" {
		return invoke(ctx, "/sbin/shutdown", "-h", "now")
	}
	return invoke(ctx, "/usr/bin/systemctl", "--no-ask-password", "poweroff")
}
