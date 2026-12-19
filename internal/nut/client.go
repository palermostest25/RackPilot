// SPDX-License-Identifier: Apache-2.0

// Package nut implements a client for the Network UPS Tools protocol
// (RFC 9271) independently of NUT's C sources. NUT itself remains the
// authoritative driver layer; this client only talks to upsd.
package nut

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxLine      = 4096
	maxListLines = 5000
)

// Error is an ERR response from upsd.
type Error struct{ Code string }

func (e *Error) Error() string { return "upsd: ERR " + e.Code }

// IsErr reports whether err is a specific upsd error code.
func IsErr(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// Config for a client.
type Config struct {
	Addr       string // host:port
	TLS        bool   // require STARTTLS
	PinSHA256  string // optional hex SHA-256 of leaf certificate
	ServerName string
	Username   string
	Password   string
	Timeout    time.Duration
}

// Client is a serialised connection with automatic reconnect.
type Client struct {
	cfg    Config
	mu     sync.Mutex
	conn   net.Conn
	rd     *bufio.Reader
	authed bool
}

// NewClient creates a client; it connects lazily.
func NewClient(cfg Config) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	return &Client{cfg: cfg}
}

// Close logs out and closes.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeLocked()
}

func (c *Client) closeLocked() error {
	if c.conn == nil {
		return nil
	}
	_ = c.conn.SetDeadline(time.Now().Add(time.Second))
	_, _ = c.conn.Write([]byte("LOGOUT\n"))
	err := c.conn.Close()
	c.conn, c.rd, c.authed = nil, nil, false
	return err
}

func (c *Client) connectLocked(ctx context.Context) error {
	if c.conn != nil {
		return nil
	}
	d := net.Dialer{Timeout: c.cfg.Timeout}
	conn, err := d.DialContext(ctx, "tcp", c.cfg.Addr)
	if err != nil {
		return err
	}
	c.conn = conn
	c.rd = bufio.NewReaderSize(conn, maxLine)
	if c.cfg.TLS {
		if _, err := c.cmdLocked(ctx, "STARTTLS"); err != nil {
			c.dropLocked()
			return fmt.Errorf("STARTTLS refused: %w", err)
		}
		host, _, _ := net.SplitHostPort(c.cfg.Addr)
		tcfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
		if c.cfg.ServerName != "" {
			tcfg.ServerName = c.cfg.ServerName
		}
		if c.cfg.PinSHA256 != "" {
			pin := strings.ToLower(strings.ReplaceAll(c.cfg.PinSHA256, ":", ""))
			// Pinning replaces CA validation; the pin itself is the trust anchor.
			tcfg.InsecureSkipVerify = true //nolint:gosec // verified by VerifyPeerCertificate below
			tcfg.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) == 0 {
					return errors.New("no certificate")
				}
				sum := sha256.Sum256(raw[0])
				if hex.EncodeToString(sum[:]) != pin {
					return fmt.Errorf("certificate pin mismatch: got %s", hex.EncodeToString(sum[:]))
				}
				return nil
			}
		}
		tc := tls.Client(conn, tcfg)
		_ = tc.SetDeadline(time.Now().Add(c.cfg.Timeout))
		if err := tc.HandshakeContext(ctx); err != nil {
			c.dropLocked()
			return err
		}
		c.conn = tc
		c.rd = bufio.NewReaderSize(tc, maxLine)
	}
	if c.cfg.Username != "" {
		if _, err := c.cmdLocked(ctx, "USERNAME "+Quote(c.cfg.Username)); err != nil {
			c.dropLocked()
			return err
		}
		if _, err := c.cmdLocked(ctx, "PASSWORD "+Quote(c.cfg.Password)); err != nil {
			c.dropLocked()
			return err
		}
		c.authed = true
	}
	return nil
}

func (c *Client) dropLocked() {
	if c.conn != nil {
		c.conn.Close()
	}
	c.conn, c.rd, c.authed = nil, nil, false
}

func (c *Client) deadline(ctx context.Context) time.Time {
	dl := time.Now().Add(c.cfg.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(dl) {
		dl = d
	}
	return dl
}

func (c *Client) readLine() (string, error) {
	line, isPrefix, err := c.rd.ReadLine()
	if err != nil {
		return "", err
	}
	if isPrefix {
		return "", errors.New("upsd response line too long")
	}
	return string(line), nil
}

func (c *Client) cmdLocked(ctx context.Context, cmd string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.ContainsAny(cmd, "\r\n") {
		return "", errors.New("invalid command")
	}
	_ = c.conn.SetDeadline(c.deadline(ctx))
	if _, err := c.conn.Write([]byte(cmd + "\n")); err != nil {
		return "", err
	}
	line, err := c.readLine()
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(line, "ERR ") {
		f := strings.Fields(line)
		if len(f) < 2 {
			return "", errors.New("missing upsd error code")
		}
		return "", &Error{Code: f[1]}
	}
	return line, nil
}

// do runs fn with a connected client, reconnecting once on transport errors.
func (c *Client) do(ctx context.Context, fn func() error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if err := c.connectLocked(ctx); err != nil {
			return err
		}
		err := fn()
		if err == nil {
			return nil
		}
		var nerr *Error
		if errors.As(err, &nerr) {
			return err // protocol error: connection is still fine
		}
		c.dropLocked()
		if ctx.Err() != nil || attempt == 1 {
			return err
		}
	}
	return nil
}

func (c *Client) list(ctx context.Context, query string) ([][]string, error) {
	var out [][]string
	err := c.do(ctx, func() error {
		out = nil
		line, err := c.cmdLocked(ctx, "LIST "+query)
		if err != nil {
			return err
		}
		if line != "BEGIN LIST "+query {
			return fmt.Errorf("unexpected response %q", truncate(line))
		}
		for i := 0; ; i++ {
			if i > maxListLines {
				return errors.New("upsd list response too large")
			}
			l, err := c.readLine()
			if err != nil {
				return err
			}
			if l == "END LIST "+query {
				return nil
			}
			f, err := Split(l)
			if err != nil {
				return err
			}
			out = append(out, f)
		}
	})
	return out, err
}

// UPSInfo is a LIST UPS entry.
type UPSInfo struct {
	Name string `json:"name"`
	Desc string `json:"desc"`
}

// ListUPS lists UPS names.
func (c *Client) ListUPS(ctx context.Context) ([]UPSInfo, error) {
	rows, err := c.list(ctx, "UPS")
	if err != nil {
		return nil, err
	}
	out := []UPSInfo{}
	for _, r := range rows {
		if len(r) >= 3 && r[0] == "UPS" {
			out = append(out, UPSInfo{Name: r[1], Desc: r[2]})
		}
	}
	return out, nil
}

// Vars returns all variables of a UPS.
func (c *Client) Vars(ctx context.Context, ups string) (map[string]string, error) {
	if !ValidName(ups) {
		return nil, errors.New("invalid UPS name")
	}
	rows, err := c.list(ctx, "VAR "+ups)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range rows {
		if len(r) < 4 || r[0] != "VAR" || r[1] != ups {
			return nil, errors.New("invalid or mismatched LIST VAR response")
		}
		out[r[2]] = r[3]
	}
	return out, nil
}

// Commands lists instant commands.
func (c *Client) Commands(ctx context.Context, ups string) ([]string, error) {
	if !ValidName(ups) {
		return nil, errors.New("invalid UPS name")
	}
	rows, err := c.list(ctx, "CMD "+ups)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, r := range rows {
		if len(r) < 3 || r[0] != "CMD" || r[1] != ups {
			return nil, errors.New("invalid or mismatched LIST CMD response")
		}
		out = append(out, r[2])
	}
	return out, nil
}

// RWVars lists writable variables (discovery only; RackPilot never SETs).
func (c *Client) RWVars(ctx context.Context, ups string) (map[string]string, error) {
	if !ValidName(ups) {
		return nil, errors.New("invalid UPS name")
	}
	rows, err := c.list(ctx, "RW "+ups)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range rows {
		if len(r) < 4 || r[0] != "RW" || r[1] != ups {
			return nil, errors.New("invalid or mismatched LIST RW response")
		}
		out[r[2]] = r[3]
	}
	return out, nil
}

// CmdDesc returns the description of an instant command.
func (c *Client) CmdDesc(ctx context.Context, ups, cmd string) (string, error) {
	if !ValidName(ups) || !ValidName(cmd) {
		return "", errors.New("invalid name")
	}
	var desc string
	err := c.do(ctx, func() error {
		line, err := c.cmdLocked(ctx, "GET CMDDESC "+ups+" "+cmd)
		if err != nil {
			return err
		}
		f, err := Split(line)
		if err != nil {
			return err
		}
		if len(f) >= 4 {
			desc = f[3]
		}
		return nil
	})
	return desc, err
}

// Version returns the server version string.
func (c *Client) Version(ctx context.Context) (string, error) {
	var v string
	err := c.do(ctx, func() error {
		l, err := c.cmdLocked(ctx, "VER")
		v = l
		return err
	})
	return v, err
}

// InstCmd issues an instant command. Callers must have passed the policy
// layer; this method does no safety checks of its own.
func (c *Client) InstCmd(ctx context.Context, ups, cmd, value string) error {
	if !ValidName(ups) || !ValidName(cmd) {
		return errors.New("invalid name")
	}
	if !c.authedOrConfigured() {
		return errors.New("instant commands require NUT credentials with instcmds permission")
	}
	line := "INSTCMD " + ups + " " + cmd
	if value != "" {
		line += " " + Quote(value)
	}
	// A lost reply is ambiguous. Retrying a write can repeat a power command.
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.connectLocked(ctx); err != nil {
		return err
	}
	resp, err := c.cmdLocked(ctx, line)
	if err != nil {
		c.dropLocked()
		return err
	}
	if resp != "OK" && !strings.HasPrefix(resp, "OK ") {
		return errors.New("instant command not acknowledged")
	}
	return nil
}

func (c *Client) authedOrConfigured() bool { return c.cfg.Username != "" }

// ---- quoting -----------------------------------------------------------------

// Quote quotes a value per RFC 9271 (backslash-escape \ and ").
func Quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		if r == '"' || r == '\\' {
			b.WriteByte('\\')
		}
		if r == '\n' || r == '\r' {
			continue
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String()
}

// Split tokenises a response line honouring quotes and escapes.
func Split(line string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inQ, esc, have := false, false, false
	for _, r := range line {
		switch {
		case esc:
			cur.WriteRune(r)
			esc = false
		case r == '\\' && inQ:
			esc = true
		case r == '"':
			inQ = !inQ
			have = true
		case r == ' ' && !inQ:
			if have || cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteRune(r)
		}
	}
	if inQ || esc {
		return nil, errors.New("unterminated quote in upsd response")
	}
	if have || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out, nil
}

// ValidName validates UPS / variable / command names.
func ValidName(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func truncate(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}

// ---- status ------------------------------------------------------------------

// Status is a decoded ups.status.
type Status struct {
	Raw         string `json:"raw"`
	Online      bool   `json:"online"`
	OnBattery   bool   `json:"on_battery"`
	LowBattery  bool   `json:"low_battery"`
	FSD         bool   `json:"fsd"`
	Charging    bool   `json:"charging"`
	Discharging bool   `json:"discharging"`
	ReplaceBatt bool   `json:"replace_battery"`
	Overload    bool   `json:"overload"`
	Bypass      bool   `json:"bypass"`
	Off         bool   `json:"off"`
	Calibrating bool   `json:"calibrating"`
	Trim        bool   `json:"trim"`
	Boost       bool   `json:"boost"`
	Alarm       bool   `json:"alarm"`
	Known       bool   `json:"known"`
}

// ParseStatus decodes ups.status flags (combinations are common, e.g. "OB LB").
func ParseStatus(s string) Status {
	st := Status{Raw: s}
	for _, t := range strings.Fields(s) {
		st.Known = true
		switch t {
		case "OL":
			st.Online = true
		case "OB":
			st.OnBattery = true
		case "LB":
			st.LowBattery = true
		case "FSD":
			st.FSD = true
		case "CHRG":
			st.Charging = true
		case "DISCHRG":
			st.Discharging = true
		case "RB":
			st.ReplaceBatt = true
		case "OVER":
			st.Overload = true
		case "BYPASS":
			st.Bypass = true
		case "OFF":
			st.Off = true
		case "CAL":
			st.Calibrating = true
		case "TRIM":
			st.Trim = true
		case "BOOST":
			st.Boost = true
		case "ALARM":
			st.Alarm = true
		}
	}
	return st
}

// Float parses a numeric variable; ok is false when missing or invalid.
// Missing values are never reported as zero.
func Float(vars map[string]string, key string) (float64, bool) {
	v, ok := vars[key]
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}
