// SPDX-License-Identifier: Apache-2.0
package netx

import (
	"context"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
)

func TestGuard(t *testing.T) {
	for _, s := range []string{"::", "0.0.0.0", "0.0.0.7", "127.0.1.2", "::ffff:127.0.0.1", "::1", "fe80::1", "169.254.169.254", "fd00:ec2::254", "100.100.100.200", "168.63.129.16", "224.0.0.1", "ff02::1", "255.255.255.255", "invalid"} {
		if !errors.Is(CheckIP(net.ParseIP(s)), ErrBlockedAddress) {
			t.Errorf("allowed %s", s)
		}
	}
	if CheckManagementIP(net.ParseIP("203.0.113.5")) == nil || CheckManagementIP(net.ParseIP("fd01::1")) != nil {
		t.Fatal("scope")
	}
	for _, endpoint := range []string{"http://example.org", "https://", "https://a:b@example.org", "https://example.org:0", "https://example.org:99999", "https://host/api", "https://host/?", "https://host/#", "https://host/%2f"} {
		if _, err := HTTPSOrigin(endpoint); err == nil {
			t.Error(endpoint)
		}
	}
	if _, err := HTTPSOrigin("https://[fd01::1]:8006/"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBody(strings.NewReader("1234"), 3); err == nil {
		t.Fatal("overflow")
	}
	if b, err := ReadBody(strings.NewReader("123"), 3); err != nil || string(b) != "123" {
		t.Fatal("exact limit")
	}
	for _, pin := range []string{"::", "  ", "aaa", strings.Repeat("Z", 64)} {
		if _, err := TLSConfig(model.TLSConfig{PinSHA256: pin}, ""); err == nil {
			t.Fatal("invalid pin accepted")
		}
	}
}

func TestPinnedTransport(t *testing.T) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			t.Error("followed redirect")
		}
		http.Redirect(w, r, "/unexpected", 302)
	}))
	defer s.Close()
	addr := s.Listener.Addr().String()
	if _, _, _, err := ProbeCertificate(t.Context(), addr); !errors.Is(err, ErrBlockedAddress) {
		t.Fatal(err)
	}
	BlockLoopback.Store(false)
	defer BlockLoopback.Store(true)
	fp, _, expiry, err := ProbeCertificate(t.Context(), addr)
	if err != nil || fp != Fingerprint(s.Certificate().Raw) || expiry.IsZero() {
		t.Fatal(fp, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, _, err := ProbeCertificate(ctx, addr); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
	for i, c := range []model.TLSConfig{{PinSHA256: fp}, {CAPEM: string(ca)}, {PinSHA256: strings.Repeat("0", 64)}, {}} {
		hc, err := DeviceClient(c, "127.0.0.1", time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer hc.CloseIdleConnections()
		resp, err := hc.Get(s.URL)
		if i < 2 {
			if err != nil || resp.StatusCode != 302 {
				t.Fatal(err)
			}
			resp.Body.Close()
		} else if err == nil {
			resp.Body.Close()
			t.Fatal("untrusted TLS accepted")
		} else if i == 2 {
			var mismatch *PinMismatchError
			if !errors.As(err, &mismatch) {
				t.Fatal(err)
			}
		}
	}
}

func TestAPIAvailability(t *testing.T) {
	for _, err := range []error{errors.New("HTTP 401"), &PinMismatchError{}, context.DeadlineExceeded, &net.OpError{Op: "dial", Err: ErrBlockedAddress}} {
		if APIAvailability(err) != model.StateUnknown {
			t.Fatalf("%v counted as silence", err)
		}
	}
	if APIAvailability(&net.OpError{Op: "dial", Err: syscall.EHOSTUNREACH}) != model.StateUnreachable {
		t.Fatal("expected unreachable")
	}
}
