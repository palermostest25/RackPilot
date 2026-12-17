// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"github.com/palermostest25/RackPilot/internal/fleet/wire"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
)

func identityPath() string {
	return filepath.Join(os.Getenv("ProgramFiles"), "RackPilotAgent", "identity")
}
func serve(c config) error { return svc.Run("RackPilotAgent", c) }
func (c config) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { loop(ctx, c); close(done) }()
	current := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	status <- current
	for r := range requests {
		switch r.Cmd {
		case svc.Interrogate:
			status <- current
		case svc.Stop, svc.Shutdown:
			status <- svc.Status{State: svc.StopPending}
			cancel()
			<-done
			return false, 0
		}
	}
	return false, 0
}
func warning() string {
	for _, p := range []string{`SOFTWARE\Microsoft\Windows\CurrentVersion\WindowsUpdate\Auto Update\RebootRequired`, `SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending`} {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, p, registry.QUERY_VALUE)
		if err == nil {
			k.Close()
			return "Windows servicing or update restart pending"
		}
		if err != registry.ErrNotExist {
			return "Cannot verify Windows servicing status"
		}
	}
	var sessions *windows.WTS_SESSION_INFO
	var count uint32
	if windows.WTSEnumerateSessions(0, 0, 1, &sessions, &count) != nil {
		return "Cannot verify interactive sessions"
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(sessions)))
	for _, s := range unsafe.Slice(sessions, count) {
		if s.SessionID != 0 && (s.State == windows.WTSActive || s.State == windows.WTSDisconnected) {
			return "Active or disconnected user session. Save work and sign out."
		}
	}
	return ""
}
func platformInfo(i *wire.Info) {
	v := windows.RtlGetVersion()
	i.Release = fmt.Sprintf("%d.%d build %d", v.MajorVersion, v.MinorVersion, v.BuildNumber)
	i.Uptime = int64(windows.DurationSinceBoot() / time.Second)
	i.Warning = warning()
}
func poweroff(ctx context.Context) error {
	if w := warning(); w != "" {
		return fmt.Errorf("%s", w)
	}
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	return invoke(ctx, filepath.Join(dir, "shutdown.exe"), "/s", "/t", "0")
}
