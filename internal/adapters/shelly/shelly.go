// SPDX-License-Identifier: Apache-2.0

// Package shelly talks to Shelly Gen2 and later plugs and relays (Plus Plug,
// Plug S Gen3, Plus 1PM, Pro series) over the local JSON-RPC API. Only typed
// operations exist: device info, switch status and switch on/off. Optional
// device passwords use the RFC 7616 SHA-256 digest Shelly requires.
package shelly

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters/tapo"
	"github.com/palermostest25/RackPilot/internal/netx"
)

// ErrAuth means the device password was rejected or missing.
var ErrAuth = errors.New("the Shelly device rejected the password")

// Info is the subset of Shelly.GetDeviceInfo RackPilot uses.
type Info struct {
	ID       string `json:"id"`
	Model    string `json:"model"`
	MAC      string `json:"mac"`
	Gen      int    `json:"gen"`
	Firmware string `json:"ver"`
	Name     string `json:"name"`
	Auth     bool   `json:"auth_en"`
}

// Status is the subset of Switch.GetStatus RackPilot uses.
type Status struct {
	Output  bool    `json:"output"`
	Metered bool    `json:"-"`
	PowerW  float64 `json:"apower"`
	Energy  struct {
		TotalWh float64 `json:"total"`
	} `json:"aenergy"`
}

// Client talks to one device.
type Client struct {
	addr     string
	password string
	hc       *http.Client
	mu       sync.Mutex
	nc       int
	id       int
}

// New prepares a client. password may be empty when the device has no
// authentication enabled.
func New(ctx context.Context, host, password string) (*Client, error) {
	if len(password) > 256 {
		return nil, errors.New("password too long")
	}
	addr, err := tapo.Resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	timeout := 6 * time.Second
	tr := &http.Transport{DialContext: netx.Dialer(timeout).DialContext, ResponseHeaderTimeout: timeout, MaxResponseHeaderBytes: 16 << 10, MaxIdleConns: 2, IdleConnTimeout: 30 * time.Second, Proxy: nil}
	return &Client{addr: addr, password: password, hc: &http.Client{Transport: tr, Timeout: timeout + 2*time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// Close releases idle connections.
func (c *Client) Close() { c.hc.CloseIdleConnections() }

func h(s string) string {
	b := sha256.Sum256([]byte(s))
	return hex.EncodeToString(b[:])
}

func param(header, key string) string {
	for _, part := range strings.Split(strings.TrimPrefix(header, "Digest "), ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && strings.EqualFold(k, key) {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

func (c *Client) send(ctx context.Context, body []byte, auth string) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+c.addr+"/rpc", bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, nil, errors.New("Shelly device did not answer")
	}
	defer resp.Body.Close()
	b, err := netx.ReadBody(resp.Body, 64<<10)
	if err != nil {
		return nil, nil, errors.New("invalid Shelly response")
	}
	return resp, b, nil
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	c.id++
	body, _ := json.Marshal(map[string]any{"id": c.id, "method": method, "params": params})
	resp, b, err := c.send(ctx, body, "")
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		chal := resp.Header.Get("WWW-Authenticate")
		if c.password == "" || !strings.HasPrefix(chal, "Digest ") {
			return ErrAuth
		}
		realm, nonce := param(chal, "realm"), param(chal, "nonce")
		if realm == "" || nonce == "" {
			return ErrAuth
		}
		cb := make([]byte, 8)
		_, _ = rand.Read(cb)
		cnonce := hex.EncodeToString(cb)
		c.nc++
		nc := fmt.Sprintf("%08x", c.nc)
		ha1 := h("admin:" + realm + ":" + c.password)
		ha2 := h("POST:/rpc")
		response := h(ha1 + ":" + nonce + ":" + nc + ":" + cnonce + ":auth:" + ha2)
		auth := fmt.Sprintf(`Digest username="admin", realm="%s", nonce="%s", uri="/rpc", algorithm=SHA-256, qop=auth, nc=%s, cnonce="%s", response="%s"`, realm, nonce, nc, cnonce, response)
		if resp, b, err = c.send(ctx, body, auth); err != nil {
			return err
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return ErrAuth
		}
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Shelly request failed (HTTP %d)", resp.StatusCode)
	}
	var env struct {
		ID     int             `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &env) != nil {
		return errors.New("Shelly response is not JSON")
	}
	if env.Error != nil {
		return fmt.Errorf("Shelly refused %s (error %d)", method, env.Error.Code)
	}
	if env.ID != c.id || len(env.Result) == 0 || string(env.Result) == "null" {
		return errors.New("missing or mismatched Shelly response")
	}
	if out != nil {
		if json.Unmarshal(env.Result, out) != nil {
			return errors.New("unexpected Shelly response")
		}
	}
	return nil
}

// Info reads device identity.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var i Info
	if err := c.call(ctx, "Shelly.GetDeviceInfo", map[string]any{}, &i); err != nil {
		return i, err
	}
	if i.ID == "" {
		return i, errors.New("device did not report an ID")
	}
	if i.Gen < 2 {
		return i, errors.New("only Shelly Gen2 and later devices are supported")
	}
	return i, nil
}

// Status reads one switch channel.
func (c *Client) Status(ctx context.Context, channel int) (Status, error) {
	var r struct {
		ID     *int     `json:"id"`
		Output *bool    `json:"output"`
		PowerW *float64 `json:"apower"`
		Energy struct {
			TotalWh float64 `json:"total"`
		} `json:"aenergy"`
	}
	if err := c.call(ctx, "Switch.GetStatus", map[string]any{"id": channel}, &r); err != nil {
		return Status{}, err
	}
	if r.ID == nil || *r.ID != channel || r.Output == nil {
		return Status{}, errors.New("missing or mismatched Shelly switch status")
	}
	s := Status{Output: *r.Output, Energy: r.Energy}
	if r.PowerW != nil && *r.PowerW >= 0 {
		s.Metered, s.PowerW = true, *r.PowerW
	}
	return s, nil
}

// Switch turns one channel on or off.
func (c *Client) Switch(ctx context.Context, channel int, on bool) error {
	return c.call(ctx, "Switch.Set", map[string]any{"id": channel, "on": on}, nil)
}
