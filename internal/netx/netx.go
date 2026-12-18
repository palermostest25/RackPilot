// SPDX-License-Identifier: Apache-2.0

// Package netx builds hardened outbound HTTP clients for integrations:
// TLS verification is always on (CA or SHA-256 leaf pin), redirects are not
// followed, bodies are size-limited and the dialer refuses link-local /
// metadata addresses (SSRF guard). Private LAN addresses are allowed because
// homelab devices live there.
package netx

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
)

// MaxBody is the default response size limit.
const MaxBody = 4 << 20

// BlockLinkLocal toggles the SSRF guard (settings net.block_link_local).
var BlockLinkLocal atomic.Bool

// BlockLoopback refuses loopback targets (the controller's own services).
// Tests and demo mode disable it.
var BlockLoopback atomic.Bool

func init() {
	BlockLinkLocal.Store(true)
	BlockLoopback.Store(true)
}

// ErrBlockedAddress is returned when the SSRF guard refuses a target.
var ErrBlockedAddress = errors.New("destination address is blocked (link-local/metadata or controller loopback)")

// CheckIP applies the SSRF policy to a resolved address.
func CheckIP(ip net.IP) error {
	if ip.To16() == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(net.IPv4bcast) ||
		ip.Equal(net.ParseIP("100.100.100.200")) || ip.Equal(net.ParseIP("fd00:ec2::254")) || ip.Equal(net.ParseIP("168.63.129.16")) ||
		(ip.To4() != nil && ip.To4()[0] == 0) {
		return ErrBlockedAddress
	}
	if BlockLinkLocal.Load() && ip.IsLinkLocalUnicast() {
		return ErrBlockedAddress
	}
	if BlockLoopback.Load() {
		if ip.IsLoopback() {
			return ErrBlockedAddress
		}
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			return ErrBlockedAddress
		}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && ip.Equal(n.IP) {
				return ErrBlockedAddress
			}
		}
	}
	return nil
}

func control(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	return CheckIP(net.ParseIP(host))
}

// Dialer returns a guarded dialer.
func Dialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second, Control: control}
}

// TLSConfig builds a tls.Config from a model.TLSConfig.
func TLSConfig(c model.TLSConfig, host string) (*tls.Config, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	if c.ServerName != "" {
		tc.ServerName = c.ServerName
	}
	if c.CAPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(c.CAPEM)) {
			return nil, errors.New("CA certificate is not valid PEM")
		}
		tc.RootCAs = pool
	}
	if pin := NormalisePin(c.PinSHA256); c.PinSHA256 != "" {
		if b, err := hex.DecodeString(pin); err != nil || len(b) != sha256.Size {
			return nil, errors.New("invalid SHA-256 certificate pin")
		}
		// The pin is the trust anchor (typical for BMC / Proxmox self-signed
		// certificates). Chain validation is replaced, not disabled: a
		// mismatching certificate is always rejected.
		tc.InsecureSkipVerify = true //nolint:gosec // verified by VerifyPeerCertificate
		tc.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("no peer certificate")
			}
			got := Fingerprint(raw[0])
			if got != pin {
				return &PinMismatchError{Got: got, Want: pin}
			}
			return nil
		}
	}
	return tc, nil
}

// PinMismatchError reports a certificate change.
type PinMismatchError struct{ Got, Want string }

func (e *PinMismatchError) Error() string {
	return fmt.Sprintf("TLS certificate changed: fingerprint %s does not match pinned %s (review and re-pin in the integration settings if the change is expected)", e.Got, e.Want)
}

// NormalisePin lower-cases and strips colons.
func NormalisePin(p string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), ":", ""))
}

// Fingerprint returns the hex SHA-256 of a DER certificate.
func Fingerprint(der []byte) string {
	s := sha256.Sum256(der)
	return hex.EncodeToString(s[:])
}

// Client builds an HTTP client for an integration endpoint.
func Client(c model.TLSConfig, host string, timeout time.Duration) (*http.Client, error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	tc, err := TLSConfig(c, host)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		DialContext:            Dialer(timeout).DialContext,
		TLSClientConfig:        tc,
		TLSHandshakeTimeout:    timeout,
		ResponseHeaderTimeout:  timeout,
		MaxResponseHeaderBytes: 64 << 10,
		MaxIdleConns:           4,
		MaxIdleConnsPerHost:    2,
		IdleConnTimeout:        60 * time.Second,
		Proxy:                  nil, // never route device traffic through an environment proxy
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout + 5*time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

// ReadBody reads at most limit bytes.
func ReadBody(r io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = MaxBody
	}
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("response too large")
	}
	return b, nil
}

// ProbeCertificate connects and returns the leaf certificate fingerprint and
// subject, without trusting it. Used by "fetch fingerprint" in wizards so the
// owner can compare it with the device's console before pinning.
func ProbeCertificate(ctx context.Context, hostport string) (fp, subject string, notAfter time.Time, err error) {
	d := Dialer(8 * time.Second)
	host, _, _ := net.SplitHostPort(hostport)
	td := tls.Dialer{NetDialer: d, Config: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12, ServerName: host}}
	raw, err := td.DialContext(ctx, "tcp", hostport) //nolint:gosec // fingerprint display only, nothing is sent
	if err != nil {
		return "", "", time.Time{}, err
	}
	conn := raw.(*tls.Conn)
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", "", time.Time{}, errors.New("no certificate presented")
	}
	return Fingerprint(certs[0].Raw), certs[0].Subject.String(), certs[0].NotAfter, nil
}

// HTTPSOrigin validates a device origin before appending fixed API paths.
func HTTPSOrigin(endpoint string) (*url.URL, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || !model.ValidHost(u.Hostname()) || u.User != nil || strings.ContainsAny(endpoint, "?#") || (u.EscapedPath() != "" && u.EscapedPath() != "/") || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("expected an HTTPS device origin without credentials, path, query or fragment")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return nil, errors.New("invalid device port")
		}
	}
	return u, nil
}

// CheckManagementIP restricts device control to private networks. Tests can
// explicitly allow isolated loopback fixtures via BlockLoopback.
func CheckManagementIP(ip net.IP) error {
	if err := CheckIP(ip); err != nil {
		return err
	}
	if !ip.IsPrivate() && !ip.IsLoopback() {
		return ErrBlockedAddress
	}
	return nil
}

// DeviceClient checks the actual address of every connection after DNS resolution.
func DeviceClient(c model.TLSConfig, host string, timeout time.Duration) (*http.Client, error) {
	hc, err := Client(c, host, timeout)
	if err != nil {
		return nil, err
	}
	d := Dialer(hc.Timeout)
	d.Control = func(_, addr string, _ syscall.RawConn) error {
		h, _, err := net.SplitHostPort(addr)
		if err != nil {
			return err
		}
		return CheckManagementIP(net.ParseIP(h))
	}
	hc.Transport.(*http.Transport).DialContext = d.DialContext
	return hc, nil
}

// APIAvailability distinguishes connection failure from an API that replied
// with an error. Authentication, identity and malformed responses must never
// count as silence during an outlet grace period.
func APIAvailability(err error) model.PowerState {
	var op *net.OpError
	var dns *net.DNSError
	if errors.As(err, &op) && op.Op == "dial" && !errors.As(err, &dns) && !errors.Is(err, ErrBlockedAddress) &&
		(op.Timeout() || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH)) {
		return model.StateUnreachable
	}
	return model.StateUnknown
}
