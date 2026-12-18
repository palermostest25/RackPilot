// SPDX-License-Identifier: Apache-2.0

package fleet

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/store"
)

//go:embed install/*
var scripts embed.FS
var filename = regexp.MustCompile(`^rackpilot-agent-((linux|darwin)-(amd64|arm64)|linux-armv7|windows-(amd64|arm64)\.exe)$`)
var origin = regexp.MustCompile(`^https://[A-Za-z0-9.\[\]:_-]+$`)

func (f *Service) download(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !f.settings.Bool("auth.enrollment_enabled") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if name == "unix.sh" || name == "windows.ps1" {
		b, _ := scripts.ReadFile("install/" + name)
		w.Write(b)
		return
	}
	if f.dir == "" || !filename.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, filepath.Join(f.dir, name))
}

// DirectTLS uses only the configured origin and the public leaf of our own
// self-signed listener. Never trust a Host header or change OS trust stores.
func (f *Service) DirectTLS(base string, der []byte) {
	u, e := url.Parse(base)
	if e != nil || !origin.MatchString(base) {
		return
	}
	c, e := x509.ParseCertificate(der)
	if e != nil || c.VerifyHostname(u.Hostname()) != nil {
		return
	}
	f.directOrigin = base
	if c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) == nil {
		f.directCert = base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
}
func (f *Service) ControllerURL() string {
	if base := strings.TrimSuffix(f.settings.String("general.base_url"), "/"); base != "" {
		return base
	}
	return f.directOrigin
}

type request struct{ SystemID, OS, Arch string }
type installer struct {
	Token, Command, Inspect, Source, Uninstall, Logs, Checksum, ScriptHash, Artifact string
	Expires                                                                          time.Time
}

func (f *Service) issue(ctx context.Context, q request) (any, error) {
	if f.demo || !f.settings.Bool("auth.enrollment_enabled") {
		return nil, errors.New("agent enrollment unavailable in demo or disabled in Settings")
	}
	if _, err := store.Get[model.System](ctx, f.st, store.KindSystem, q.SystemID); err != nil {
		return nil, errors.New("choose an existing system")
	}
	base := f.ControllerURL()
	u, err := url.Parse(base)
	if err != nil || !origin.MatchString(base) || u.Hostname() == "" {
		return nil, errors.New("set Controller URL to a trusted HTTPS origin in Settings first")
	}
	name := "rackpilot-agent-" + q.OS + "-" + q.Arch
	script := "unix.sh"
	if q.OS == "windows" {
		name += ".exe"
		script = "windows.ps1"
	}
	if !filename.MatchString(name) || strings.Contains(q.OS, "-") {
		return nil, errors.New("unsupported platform")
	}
	file, err := os.Open(filepath.Join(f.dir, name))
	if err != nil || f.dir == "" {
		if file != nil {
			file.Close()
		}
		return nil, errors.New("agent binary missing from controller artifact directory: " + name)
	}
	defer file.Close()
	h := sha256.New()
	if n, err := io.Copy(h, file); err != nil || n == 0 {
		return nil, errors.New("cannot checksum binary")
	}
	b, _ := scripts.ReadFile("install/" + script)
	now := time.Now()
	out := installer{Token: random(), Artifact: name, Checksum: hex.EncodeToString(h.Sum(nil)), ScriptHash: digest(string(b)), Source: string(b), Expires: now.Add(10 * time.Minute)}
	link := base + "/api/v1/enroll/download/" + script
	args := base + " " + name + " " + out.Checksum
	pinned := base == f.directOrigin && f.directCert != ""
	if q.OS == "windows" {
		out.Inspect = fmt.Sprintf(`$ErrorActionPreference='Stop'; $p=Join-Path $env:ProgramFiles (([guid]::NewGuid()).ToString()+'.ps1'); Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 -Uri '%s' -OutFile $p; if ((Get-FileHash $p).Hash -ne '%s') {throw 'Installer checksum mismatch'};`, link, out.ScriptHash)
		if pinned {
			out.Inspect = fmt.Sprintf(`$ErrorActionPreference='Stop'; $p=Join-Path $env:ProgramFiles (([guid]::NewGuid()).ToString()+'.ps1'); $ca=$p+'.pem'; [IO.File]::WriteAllBytes($ca,[Convert]::FromBase64String('%s')); try { curl.exe -fsS --cacert $ca --max-time 30 '%s' -o $p; if ($LASTEXITCODE -ne 0 -or (Get-FileHash $p).Hash -ne '%s') {throw 'Installer verification failed'};`, f.directCert, link, out.ScriptHash)
			out.Command = out.Inspect + " & $p " + args + " $ca } finally { Remove-Item $p,$ca -ErrorAction SilentlyContinue }"
			out.Inspect += " Get-Content $p } finally { Remove-Item $p,$ca -ErrorAction SilentlyContinue }"
		} else {
			out.Command = out.Inspect + " try { & $p " + args + " } finally { Remove-Item $p }"
			out.Inspect += " Get-Content $p; Remove-Item $p"
		}
	} else {
		check := "sha256sum"
		if q.OS == "darwin" {
			check = "shasum -a 256"
		}
		pre := fmt.Sprintf(`set -eu; p=$(mktemp); trap "rm -f \"\$p\"" EXIT; curl -fsS --max-time 30 "%s" -o "$p"; h=$(%s "$p"); test "${h%%%% *}" = "%s"; `, link, check, out.ScriptHash)
		if pinned {
			decode := "base64 -d"
			if q.OS == "darwin" {
				decode = "base64 -D"
			}
			pre = strings.Replace(pre, "curl -fsS", `trap "rm -f \"\$p\" \"\$p.pem\"" EXIT; echo `+f.directCert+" | "+decode+` > "$p.pem"; curl --cacert "$p.pem" -fsS`, 1)
			args += ` "$p.pem"`
		}
		out.Inspect = "sh -c '" + pre + `cat "$p"'`
		out.Command = "sudo sh -c '" + pre + `sh "$p" ` + args + "'"
	}
	out.Logs, out.Uninstall = maintenance(q.OS)
	arch := q.Arch
	if arch == "armv7" {
		arch = "arm"
	}
	_, err = f.st.DB.ExecContext(ctx, "INSERT INTO enroll_tokens(hash,os,label,system_id,created_by,created_at,expires_at) VALUES(?,?,?,?,?,?,?)", digest(out.Token), q.OS, arch, q.SystemID, "admin", now.Unix(), out.Expires.Unix())
	if err != nil {
		return nil, err
	}
	f.audit(ctx, "token", q.SystemID, "Single-use enrollment issued for "+name)
	return out, nil
}

func maintenance(platform string) (logs, uninstall string) {
	switch platform {
	case "windows":
		return "Event Viewer → System → Service Control Manager • check Windows Update, active sessions and System events 1074, 6008 and 41", `Stop-Service RackPilotAgent; sc.exe delete RackPilotAgent; Remove-Item "$env:ProgramFiles\RackPilotAgent\identity","$env:ProgramFiles\RackPilotAgent\rackpilot-agent.exe"; Remove-Item "$env:ProgramFiles\RackPilotAgent"`
	case "linux":
		return "journalctl -u rackpilot-agent • systemd-inhibit --list", "sudo systemctl disable --now rackpilot-agent; sudo rm -f /etc/systemd/system/rackpilot-agent.service /etc/polkit-1/rules.d/49-rackpilot-agent.rules /usr/local/sbin/rackpilot-agent /etc/rackpilot-agent/identity; sudo systemctl daemon-reload; sudo userdel rackpilot-agent; sudo rmdir /etc/rackpilot-agent"
	case "darwin":
		return "sudo launchctl print system/local.rackpilot.agent • check unsaved work, FileVault preboot and pmset -g assertions", "sudo launchctl bootout system/local.rackpilot.agent; sudo rm -f /Library/LaunchDaemons/local.rackpilot.agent.plist /Library/RackPilotAgent/identity /Library/RackPilotAgent/rackpilot-agent; sudo rmdir /Library/RackPilotAgent"
	}
	return "", ""
}
