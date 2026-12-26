// SPDX-License-Identifier: Apache-2.0

// Package tapo talks to TP-Link Tapo smart plugs (P100, P105, P110, P110M,
// P115) on the local network. Only four typed operations exist: read device
// info, read energy, and switch the relay on or off.
//
// KLAP, which most firmware speaks, follows python-kasa's KLAP v2 and is
// implemented here so every request has a deadline, goes through the
// SSRF-guarded dialer, never uses an environment proxy and never logs
// plaintext or credentials. Plugs on newer firmware that only offer the
// SPAKE2+ "TPAP" login fall back to github.com/insomniacslk/tapo (MIT), which
// never retries a rejected login because the plug counts it toward lockout.
package tapo

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // mandated by the KLAP handshake, not used for integrity
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	upstream "github.com/insomniacslk/tapo"

	"github.com/palermostest25/RackPilot/internal/netx"
)

// Errors callers can match.
var (
	ErrAuth        = errors.New("the plug rejected the Tapo account email or password")
	ErrUnsupported = errors.New("this plug firmware does not offer the KLAP local protocol")
	ErrIdentity    = errors.New("a different device answered at this address")
)

// Info is the subset of get_device_info RackPilot uses.
type Info struct {
	DeviceID string `json:"device_id"`
	Model    string `json:"model"`
	Nickname string `json:"nickname"` // decoded from base64
	MAC      string `json:"mac"`
	Firmware string `json:"fw_ver"`
	Hardware string `json:"hw_ver"`
	On       bool   `json:"device_on"`
	OnTime   int64  `json:"on_time"`
	RSSI     int    `json:"rssi"`
}

// Energy is the subset of get_energy_usage RackPilot uses.
type Energy struct {
	PowerW        float64 `json:"power_w"`
	TodayWh       float64 `json:"today_wh"`
	MonthWh       float64 `json:"month_wh"`
	TodayRuntimeM int     `json:"today_runtime_min"`
}

// Client is one authenticated connection to one plug. It is safe for
// concurrent use; requests are serialised because KLAP sequence numbers must
// be strictly increasing.
type Client struct {
	addr     string // checked ip:port
	user     []byte
	pass     []byte
	hc       *http.Client
	timeout  time.Duration
	mu       sync.Mutex
	session  string
	expires  time.Time
	key, sig []byte
	iv       []byte
	seq      int32
	tpap     *upstream.TpapSession
	isTPAP   bool
}

// Resolve checks a plug address and returns ip:port. The plug must live on a
// private LAN address. Loopback is accepted only where the SSRF guard allows
// it (tests and demo).
func Resolve(ctx context.Context, host string) (string, error) {
	host = strings.TrimSpace(host)
	port := "80"
	if h, p, err := net.SplitHostPort(host); err == nil {
		host, port = h, p
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", errors.New("invalid plug port")
	}
	if host == "" || len(host) > 253 || strings.ContainsAny(host, " /@%?#\\\r\n\x00") {
		return "", errors.New("enter the plug's IP address or DNS name")
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return "", errors.New("plug address could not be resolved")
	}
	for _, ip := range ips {
		if netx.CheckIP(ip) != nil || (!ip.IsPrivate() && !ip.IsLoopback()) {
			continue
		}
		return net.JoinHostPort(ip.String(), port), nil
	}
	return "", errors.New("use the plug's private LAN address")
}

// New prepares a client. Credentials are the Tapo app account email and
// password the plug was set up with.
func New(ctx context.Context, host, username, password string) (*Client, error) {
	if username == "" || password == "" || len(username) > 256 || len(password) > 256 {
		return nil, errors.New("Tapo account email and password required")
	}
	addr, err := Resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	timeout := 6 * time.Second
	tr := &http.Transport{
		DialContext:            netx.Dialer(timeout).DialContext,
		ResponseHeaderTimeout:  timeout,
		MaxResponseHeaderBytes: 16 << 10,
		MaxIdleConns:           2,
		MaxIdleConnsPerHost:    1,
		IdleConnTimeout:        30 * time.Second,
		DisableCompression:     true,
		Proxy:                  nil,
	}
	return &Client{
		addr: addr, user: []byte(username), pass: []byte(password), timeout: timeout,
		hc: &http.Client{Transport: tr, Timeout: timeout + 2*time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}, nil
}

// Addr is the checked ip:port.
func (c *Client) Addr() string { return c.addr }

// Close releases idle connections.
func (c *Client) Close() { c.hc.CloseIdleConnections() }

func authHash(user, pass []byte) []byte {
	u, p := sha1.Sum(user), sha1.Sum(pass) //nolint:gosec // protocol-defined
	h := sha256.Sum256(append(u[:], p[:]...))
	return h[:]
}

func sum(parts ...[]byte) []byte {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func (c *Client) post(ctx context.Context, path string, body []byte, session string) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+c.addr+path, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if session != "" {
		req.Header.Set("Cookie", "TP_SESSIONID="+session)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, nil, errors.New("plug did not answer")
	}
	defer resp.Body.Close()
	b, err := netx.ReadBody(resp.Body, 64<<10)
	if err != nil {
		return nil, nil, errors.New("invalid plug response")
	}
	return resp, b, nil
}

// cookies parses Tapo's non-standard Set-Cookie lines ("TP_SESSIONID=x;TIMEOUT=86400").
func cookies(h http.Header) (session string, timeout int) {
	for _, line := range h.Values("Set-Cookie") {
		for _, part := range strings.Split(line, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
			if !ok {
				continue
			}
			switch strings.ToUpper(k) {
			case "TP_SESSIONID":
				session = v
			case "TIMEOUT":
				timeout, _ = strconv.Atoi(v)
			}
		}
	}
	return session, timeout
}

func (c *Client) handshake(ctx context.Context) error {
	local := make([]byte, 16)
	if _, err := rand.Read(local); err != nil {
		return err
	}
	resp, b, err := c.post(ctx, "/app/handshake1", local, "")
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusForbidden {
		return ErrUnsupported
	}
	if resp.StatusCode != http.StatusOK || len(b) != 48 {
		return fmt.Errorf("plug handshake failed (HTTP %d)", resp.StatusCode)
	}
	session, timeout := cookies(resp.Header)
	if session == "" || len(session) > 256 || strings.ContainsAny(session, " ;,\r\n") {
		return errors.New("plug handshake returned no session")
	}
	remote, serverHash := b[:16], b[16:]
	auth := authHash(c.user, c.pass)
	if subtle.ConstantTimeCompare(sum(local, remote, auth), serverHash) != 1 {
		return ErrAuth
	}
	resp, _, err = c.post(ctx, "/app/handshake2", sum(remote, local, auth), session)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return ErrAuth
	}
	secret := append(append(append([]byte{}, local...), remote...), auth...)
	c.key = sum([]byte("lsk"), secret)[:16]
	c.sig = sum([]byte("ldk"), secret)[:28]
	ivh := sum([]byte("iv"), secret)
	c.iv = append(append([]byte{}, ivh[:12]...), ivh[28:]...)
	c.seq = int32(binary.BigEndian.Uint32(ivh[28:]))
	c.session = session
	if timeout <= 0 || timeout > 86400 {
		timeout = 3600
	}
	// Re-handshake well before the plug forgets the session.
	c.expires = time.Now().Add(time.Duration(timeout) * time.Second * 3 / 4)
	return nil
}

func (c *Client) ivFor(seq int32) []byte {
	iv := append([]byte{}, c.iv[:12]...)
	return binary.BigEndian.AppendUint32(iv, uint32(seq))
}

func encrypt(key, iv, plain []byte) []byte {
	block, _ := aes.NewCipher(key)
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	buf := append(append([]byte{}, plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(buf, buf)
	return buf
}

func decrypt(key, iv, ct []byte) ([]byte, error) {
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return nil, errors.New("invalid ciphertext")
	}
	block, _ := aes.NewCipher(key)
	buf := append([]byte{}, ct...)
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(buf, buf)
	pad := int(buf[len(buf)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(buf) {
		return nil, errors.New("invalid padding")
	}
	for _, p := range buf[len(buf)-pad:] {
		if int(p) != pad {
			return nil, errors.New("invalid padding")
		}
	}
	return buf[:len(buf)-pad], nil
}

type envelope struct {
	ErrorCode int             `json:"error_code"`
	Result    json.RawMessage `json:"result"`
}

// call sends one typed method. A send that fails after the request may have
// reached the plug is reported as such; callers never replay switch commands.
func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.isTPAP {
		return c.callTPAP(ctx, method, params, out)
	}
	for attempt := 0; ; attempt++ {
		if c.session == "" || time.Now().After(c.expires) {
			if err := c.handshake(ctx); err != nil {
				c.session = ""
				if errors.Is(err, ErrUnsupported) {
					c.isTPAP = true
					return c.callTPAP(ctx, method, params, out)
				}
				return err
			}
		}
		body := map[string]any{"method": method, "requestTimeMils": time.Now().UnixMilli()}
		if params != nil {
			body["params"] = params
		}
		plain, _ := json.Marshal(body)
		c.seq++
		seq := c.seq
		iv := c.ivFor(seq)
		ct := encrypt(c.key, iv, plain)
		var sb [4]byte
		binary.BigEndian.PutUint32(sb[:], uint32(seq))
		msg := append(sum(c.sig, sb[:], ct), ct...)
		resp, b, err := c.post(ctx, "/app/request?seq="+strconv.FormatInt(int64(seq), 10), msg, c.session)
		if err != nil {
			c.session = ""
			return err
		}
		// Only reads may recover a dropped session transparently. Replaying
		// a switch after reauthentication would bypass the device ID check.
		retryRead := attempt == 0 && (method == "get_device_info" || method == "get_energy_usage")
		if resp.StatusCode == http.StatusForbidden && retryRead {
			c.session = ""
			continue
		}
		if resp.StatusCode != http.StatusOK || len(b) < 32+aes.BlockSize {
			c.session = ""
			return fmt.Errorf("plug request failed (HTTP %d)", resp.StatusCode)
		}
		pt, err := decrypt(c.key, iv, b[32:])
		if err != nil {
			c.session = ""
			return errors.New("plug response could not be decrypted")
		}
		var env envelope
		if err := json.Unmarshal(pt, &env); err != nil {
			return errors.New("plug response is not JSON")
		}
		if env.ErrorCode != 0 {
			if env.ErrorCode == 9999 { // session timeout
				c.session = ""
				if retryRead {
					continue
				}
			}
			return fmt.Errorf("plug refused %s (error %d)", method, env.ErrorCode)
		}
		if out != nil && len(env.Result) > 0 {
			if err := json.Unmarshal(env.Result, out); err != nil {
				return errors.New("unexpected plug response")
			}
		}
		return nil
	}
}

// within runs a blocking library call under ctx. The call itself is bounded
// by the library's own 10 s HTTP timeout.
func within[T any](ctx context.Context, f func() (T, error)) (T, error) {
	if err := ctx.Err(); err != nil {
		var zero T
		return zero, err
	}
	type res struct {
		v   T
		err error
	}
	ch := make(chan res, 1)
	go func() { v, err := f(); ch <- res{v, err} }()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		var zero T
		return zero, errors.New("plug did not answer in time")
	}
}

func (c *Client) tpapHost() string {
	if h, p, err := net.SplitHostPort(c.addr); err == nil && p == "80" && !strings.Contains(h, ":") {
		return h
	}
	return c.addr
}

func (c *Client) callTPAP(ctx context.Context, method string, params any, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	if c.tpap == nil {
		ts := upstream.NewTpapSession(nil)
		host := c.tpapHost()
		_, err := within(ctx, func() (bool, error) { return true, ts.Handshake(host, string(c.user), string(c.pass)) })
		switch {
		case errors.Is(err, upstream.ErrNotTPAP):
			c.isTPAP = false
			return ErrUnsupported
		case errors.Is(err, upstream.ErrAuthRejected):
			return ErrAuth
		case err != nil:
			return errors.New("plug TPAP login failed")
		}
		c.tpap = ts
	}
	body := map[string]any{"method": method, "requestTimeMils": time.Now().UnixMilli()}
	if params != nil {
		body["params"] = params
	}
	plain, _ := json.Marshal(body)
	session := c.tpap
	r, err := within(ctx, func() (*upstream.UntypedResponse, error) { return session.Request(plain) })
	if err != nil {
		c.tpap = nil // log in again next time; a failed request is never replayed
		return errors.New("plug request failed")
	}
	if r.ErrorCode != 0 {
		if r.ErrorCode == upstream.StatusSessionTimeout {
			c.tpap = nil
		}
		return fmt.Errorf("plug refused %s (error %d)", method, int(r.ErrorCode))
	}
	if out != nil && r.Result != nil {
		if json.Unmarshal(*r.Result, out) != nil {
			return errors.New("unexpected plug response")
		}
	}
	return nil
}

// Info reads device identity and relay state.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var r struct {
		Info
		On *bool `json:"device_on"`
	}
	if err := c.call(ctx, "get_device_info", nil, &r); err != nil {
		return Info{}, err
	}
	if r.On == nil {
		return Info{}, errors.New("plug did not report relay state")
	}
	i := r.Info
	i.On = *r.On
	if b, err := base64.StdEncoding.DecodeString(i.Nickname); err == nil {
		i.Nickname = string(b)
	}
	if i.DeviceID == "" {
		return i, errors.New("plug did not report a device ID")
	}
	return i, nil
}

// Energy reads metering (P110, P110M, P115). Power is reported in mW.
func (c *Client) Energy(ctx context.Context) (Energy, error) {
	var r struct {
		CurrentPower *float64 `json:"current_power"`
		TodayEnergy  float64  `json:"today_energy"`
		MonthEnergy  float64  `json:"month_energy"`
		TodayRuntime int      `json:"today_runtime"`
	}
	if err := c.call(ctx, "get_energy_usage", nil, &r); err != nil {
		return Energy{}, err
	}
	if r.CurrentPower == nil || *r.CurrentPower < 0 {
		return Energy{}, errors.New("missing or invalid plug power reading")
	}
	return Energy{PowerW: *r.CurrentPower / 1000, TodayWh: r.TodayEnergy, MonthWh: r.MonthEnergy, TodayRuntimeM: r.TodayRuntime}, nil
}

// Switch turns the relay on or off.
func (c *Client) Switch(ctx context.Context, on bool) error {
	return c.call(ctx, "set_device_info", map[string]bool{"device_on": on}, nil)
}

// Credentials encodes the vault value for one plug.
func Credentials(username, password string) string {
	b, _ := json.Marshal(map[string]string{"username": username, "password": password})
	return string(b)
}

// ParseCredentials decodes a vault value written by Credentials.
func ParseCredentials(v string) (username, password string, err error) {
	var m map[string]string
	if json.Unmarshal([]byte(v), &m) != nil || m["username"] == "" || m["password"] == "" {
		return "", "", errors.New("Tapo credentials missing")
	}
	return m["username"], m["password"], nil
}
