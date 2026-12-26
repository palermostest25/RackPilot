// SPDX-License-Identifier: Apache-2.0

package climate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

const (
	// DefaultTempURL is the local Elitech reader on the controller host.
	DefaultTempURL = "http://127.0.0.1:7659/"
	// DefaultTempStaleSec is the default maximum age of observedAt before
	// automatic switching pauses. The Elitech RC-5 records every 900 s (15 min),
	// so 40 min allows for one missed sample without false positives while
	// catching a stuck or unplugged probe (matches RackLume).
	DefaultTempStaleSec = 2400
	maxTempBody         = 64 << 10
)

// TempReading is one observation from a local Elitech temperature reader.
type TempReading struct {
	TemperatureC *float64  `json:"temperature_c"`
	ObservedAt   time.Time `json:"observed_at"`
	IntervalSec  int       `json:"interval_sec"`
	OK           bool      `json:"ok"`
	Error        string    `json:"error,omitempty"`
	FetchedAt    time.Time `json:"fetched_at"`
}

// StaleWindow returns the effective freshness window for r. If the sensor
// reports an intervalSec, the window is at least 2*intervalSec + 10 minutes
// (40 min for a 15 min logger) so a healthy logger never looks stale.
func (r TempReading) StaleWindow(configStaleSec int) time.Duration {
	if configStaleSec <= 0 {
		configStaleSec = DefaultTempStaleSec
	}
	w := time.Duration(configStaleSec) * time.Second
	if r.IntervalSec > 0 {
		minW := time.Duration(2*r.IntervalSec+600) * time.Second
		if minW > w {
			w = minW
		}
	}
	return w
}

// FreshAt reports whether r has a usable, timely temperature based on its
// observedAt timestamp (never the HTTP fetch time).
func (r TempReading) FreshAt(now time.Time, configStaleSec int) bool {
	if !r.OK || r.TemperatureC == nil || r.ObservedAt.IsZero() {
		return false
	}
	age := now.Sub(r.ObservedAt)
	return age >= -5*time.Minute && age <= r.StaleWindow(configStaleSec)
}

// ValidateTempURL checks that a temperature reader URL targets loopback or a
// private LAN host over HTTP or HTTPS with no credentials, query, or fragment.
func ValidateTempURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("temperature sensor URL required")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || strings.ContainsAny(raw, "?#\r\n\x00") || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("enter an http:// or https:// sensor URL without credentials, query or fragment")
	}
	h := u.Hostname()
	if h == "" || (!model.ValidHost(h) && net.ParseIP(h) == nil) {
		return nil, errors.New("invalid sensor host")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return nil, errors.New("invalid sensor port")
		}
	}
	if u.Path != "" && u.Path != "/" && path.Clean(u.Path) != u.Path {
		return nil, errors.New("invalid sensor path")
	}
	return u, nil
}

// checkSensorIP allows loopback (local USB reader on the PiKVM) and private
// LAN addresses while refusing link-local/metadata, multicast, and public IPs.
func checkSensorIP(ip net.IP) error {
	if ip == nil || ip.To16() == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(net.IPv4bcast) ||
		ip.Equal(net.ParseIP("100.100.100.200")) || ip.Equal(net.ParseIP("fd00:ec2::254")) || ip.Equal(net.ParseIP("168.63.129.16")) ||
		(ip.To4() != nil && ip.To4()[0] == 0) || ip.IsLinkLocalUnicast() {
		return netx.ErrBlockedAddress
	}
	if !ip.IsLoopback() && !ip.IsPrivate() {
		return netx.ErrBlockedAddress
	}
	return nil
}

func newTempClient(timeout time.Duration) *http.Client {
	d := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
		Control: func(_, addr string, _ syscall.RawConn) error {
			h, _, err := net.SplitHostPort(addr)
			if err != nil {
				return err
			}
			return checkSensorIP(net.ParseIP(h))
		},
	}
	tr := &http.Transport{
		DialContext:            d.DialContext,
		ResponseHeaderTimeout:  timeout,
		MaxResponseHeaderBytes: 16 << 10,
		MaxIdleConns:           2,
		MaxIdleConnsPerHost:    1,
		IdleConnTimeout:        30 * time.Second,
		Proxy:                  nil,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout + time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// FetchTemp reads one JSON temperature observation from an Elitech reader.
func FetchTemp(ctx context.Context, rawURL string, now time.Time) (TempReading, error) {
	u, err := ValidateTempURL(rawURL)
	if err != nil {
		return TempReading{}, err
	}
	hc := newTempClient(5 * time.Second)
	defer hc.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return TempReading{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return TempReading{}, errors.New("temperature sensor did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return TempReading{}, fmt.Errorf("temperature sensor answered HTTP %d", resp.StatusCode)
	}
	body, err := netx.ReadBody(resp.Body, maxTempBody)
	if err != nil {
		return TempReading{}, errors.New("temperature sensor response too large")
	}
	var doc struct {
		Temperature *float64 `json:"temperature"`
		ObservedAt  string   `json:"observedAt"`
		IntervalSec int      `json:"intervalSec"`
		OK          *bool    `json:"ok"`
		Error       *string  `json:"error"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return TempReading{}, errors.New("temperature sensor response is not JSON")
	}
	r := TempReading{
		IntervalSec: doc.IntervalSec,
		OK:          doc.OK == nil || *doc.OK,
		FetchedAt:   now.UTC(),
	}
	if doc.Error != nil && strings.TrimSpace(*doc.Error) != "" {
		r.Error = strings.TrimSpace(*doc.Error)
	}
	if doc.ObservedAt != "" {
		if t, err := time.Parse(time.RFC3339Nano, doc.ObservedAt); err == nil {
			r.ObservedAt = t.UTC()
		}
	}
	if doc.Temperature != nil && !math.IsNaN(*doc.Temperature) && !math.IsInf(*doc.Temperature, 0) {
		v := math.Round(*doc.Temperature*10) / 10
		r.TemperatureC = &v
	}
	if !r.OK {
		msg := "temperature sensor reported an error"
		if r.Error != "" {
			msg = "temperature sensor error: " + r.Error
		}
		return r, errors.New(msg)
	}
	if r.TemperatureC == nil || r.ObservedAt.IsZero() {
		return r, errors.New("temperature sensor did not report temperature and observedAt")
	}
	return r, nil
}
