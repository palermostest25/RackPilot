// SPDX-License-Identifier: Apache-2.0

// The agent has no listener or scheduler. Commands can arrive only in a
// response to a fresh, locally initiated, authenticated HTTPS exchange.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/wol"
	"github.com/palermostest25/RackPilot/internal/fleet/wire"
)

var version = "dev"

type config struct {
	Base, ID       string
	Seed           []byte
	ControllerCert []byte
}

var client = &http.Client{Timeout: 12 * time.Second, Transport: &http.Transport{MaxIdleConns: 2, IdleConnTimeout: 45 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func post(ctx context.Context, base, path string, q, v any) error {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("expected trusted HTTPS origin")
	}
	b, err := json.Marshal(q)
	if err != nil {
		return err
	}
	r, err := http.NewRequestWithContext(ctx, "POST", base+"/api/v1/enroll/"+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("controller returned HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(v)
}
func info() wire.Info {
	h, _ := os.Hostname()
	i := wire.Info{Hostname: h, OS: runtime.GOOS, Arch: runtime.GOARCH, Version: version}
	interfaces, _ := net.Interfaces()
	for _, n := range interfaces {
		if len(n.HardwareAddr) == 6 && len(i.MACs) < 16 {
			i.MACs = append(i.MACs, n.HardwareAddr.String())
		}
	}
	platformInfo(&i)
	return i
}
func trustController(cert []byte) error {
	if len(cert) == 0 {
		return nil
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(cert) {
		return errors.New("invalid controller certificate")
	}
	client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return nil
}
func enroll(base string, cert []byte) error {
	if err := trustController(cert); err != nil {
		return err
	}
	var token string
	if _, err := fmt.Fscan(io.LimitReader(os.Stdin, 128), &token); err != nil {
		return errors.New("missing token")
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(identityPath(), os.O_WRONLY|os.O_EXCL|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	var id wire.Identity
	if err = post(context.Background(), base, "claim", wire.Claim{Token: token, Key: pub, Info: info()}, &id); err != nil || id.ID == "" {
		file.Close()
		os.Remove(identityPath())
		return fmt.Errorf("enrollment failed: %v", err)
	}
	if err = json.NewEncoder(file).Encode(config{base, id.ID, key.Seed(), cert}); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	fmt.Println("Compare this SHA-256 fingerprint with the controller before approval:", wire.Fingerprint(pub))
	return nil
}
func load() (config, error) {
	var cfg config
	b, err := os.ReadFile(identityPath())
	if err != nil {
		return cfg, err
	}
	if json.Unmarshal(b, &cfg) != nil || len(cfg.Seed) != ed25519.SeedSize || cfg.ID == "" {
		return cfg, errors.New("invalid identity")
	}
	return cfg, nil
}
func heartbeat(ctx context.Context, c config, i wire.Info, accept string) (wire.Reply, error) {
	var challenge wire.Challenge
	var reply wire.Reply
	if err := post(ctx, c.Base, "challenge", wire.Identity{ID: c.ID}, &challenge); err != nil {
		return reply, err
	}
	if len(challenge.Nonce) < 26 {
		return reply, errors.New("invalid challenge")
	}
	r := wire.Report{Accept: accept, ID: c.ID, Nonce: challenge.Nonce, Info: i}
	hb := wire.Heartbeat{Report: r, Signature: ed25519.Sign(ed25519.NewKeyFromSeed(c.Seed), r.Bytes())}
	if err := post(ctx, c.Base, "report", hb, &reply); err != nil {
		return reply, err
	}
	if reply.Nonce != r.Nonce || ctx.Err() != nil {
		return wire.Reply{}, errors.New("stale response")
	}
	return reply, nil
}

// wake relays a Wake-on-LAN request from the controller onto this LAN. The
// request is validated locally; it can only send magic packets to private
// subnets, never run commands.
func wake(w *wire.Wake) string {
	if w == nil {
		return ""
	}
	if err := wol.Send(w.MAC, w.Broadcast, w.Port, w.Repeats); err != nil {
		return "Wake-on-LAN relay failed: " + err.Error()
	}
	return "Magic packet sent to " + w.Broadcast + " for " + w.MAC
}
func loop(ctx context.Context, c config) {
	var last, result, lastWake, wakeResult string
	delay := 10 * time.Second
	for ctx.Err() == nil {
		i := info()
		i.LastResult, i.LastOperation = result, last
		i.LastWake, i.WakeResult = lastWake, wakeResult
		reply, err := heartbeat(ctx, c, i, "")
		if err == nil && reply.Status == "approved" && reply.Wake != nil && reply.Wake.ID != lastWake {
			lastWake, wakeResult = reply.Wake.ID, wake(reply.Wake)
		}
		if err == nil && reply.Status == "approved" && reply.Action == "prepare" && reply.Operation != "" && reply.Operation != last {
			op := reply.Operation
			reply, err = heartbeat(ctx, c, i, op)
			if err == nil && reply.Status == "approved" && reply.Wake != nil && reply.Wake.ID != lastWake {
				lastWake, wakeResult = reply.Wake.ID, wake(reply.Wake)
			}
			if reply.Operation != op {
				reply = wire.Reply{}
			}
		} else {
			reply = wire.Reply{}
		}
		if err != nil {
			if delay < 2*time.Minute {
				delay *= 2
			}
		} else {
			delay = 10 * time.Second
			if reply.Status == "approved" && reply.Action == "shutdown" && reply.Operation != "" && reply.Operation != last && ctx.Err() == nil {
				last = reply.Operation
				result = "OS accepted shutdown request"
				if i.Warning != "" {
					result = "Shutdown deferred: " + i.Warning
				} else if err = poweroff(ctx); err != nil {
					result = "Shutdown request failed. Check OS privileges and inhibitors."
				}
			}
		}
		jitter, _ := rand.Int(rand.Reader, big.NewInt(int64(delay/4)))
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay + time.Duration(jitter.Int64())):
		}
	}
}
func invoke(ctx context.Context, bin string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, bin, args...).Run()
}
func run() error {
	if (len(os.Args) == 3 || len(os.Args) == 4) && os.Args[1] == "enroll" {
		var cert []byte
		if len(os.Args) == 4 && os.Args[3] != "" {
			var err error
			cert, err = os.ReadFile(os.Args[3])
			if err != nil || len(cert) == 0 {
				return errors.New("missing controller certificate")
			}
		}
		return enroll(strings.TrimSuffix(os.Args[2], "/"), cert)
	}
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println(version)
		return nil
	}
	if len(os.Args) != 2 || os.Args[1] != "run" {
		return errors.New("usage: rackpilot-agent enroll HTTPS_ORIGIN | run | version")
	}
	c, err := load()
	if err != nil {
		return err
	}
	if err := trustController(c.ControllerCert); err != nil {
		return err
	}
	return serve(c)
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
