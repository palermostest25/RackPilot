// SPDX-License-Identifier: Apache-2.0

// Package relay supports a local Relay Console attached to an Arduino Uno.
// Only the loopback service and one short, identity-checked pulse are allowed.
package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/adapters"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

type Adapter struct{ transport http.RoundTripper }

func (Adapter) Type() model.MethodType { return model.MRelay }
func (Adapter) Observe(context.Context, adapters.Target) (model.Evidence, error) {
	return model.Evidence{}, adapters.ErrUnsupported
}
func (Adapter) Shutdown(context.Context, adapters.Target) (adapters.OpRef, error) {
	return adapters.OpRef{}, adapters.ErrUnsupported
}
func (Adapter) Poll(context.Context, adapters.Target, adapters.OpRef) (adapters.OpStatus, error) {
	return adapters.OpStatus{}, adapters.ErrUnsupported
}

type channel struct {
	Pin     int
	Name    string
	Enabled bool
	MS      int `json:"momentary_ms"`
}

func (a Adapter) request(ctx context.Context, path string, press bool, out any) error {
	method := http.MethodGet
	var body []byte
	if press {
		method = http.MethodPost
		body = []byte(`{"duration_ms":500}`)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:8788/api/"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	tr := a.transport
	if tr == nil {
		tr = &http.Transport{DisableKeepAlives: true}
	}
	c := http.Client{Transport: tr, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := c.Do(req)
	if err != nil {
		return errors.New("local Relay Console unavailable")
	}
	defer r.Body.Close()
	b, err := netx.ReadBody(r.Body, 128<<10)
	if err != nil || r.StatusCode != 200 || json.Unmarshal(b, out) != nil {
		return errors.New("invalid Relay Console response")
	}
	return nil
}

func (a Adapter) check(ctx context.Context, t adapters.Target) (channel, error) {
	pin, err := strconv.Atoi(t.Param("pin"))
	name := strings.TrimSpace(t.Param("channel"))
	if err != nil || pin < 2 || pin > 12 || name == "" {
		return channel{}, errors.New("specify Arduino pin 2–12 and exact channel name")
	}
	var status struct {
		Connected bool
		Firmware  string
		Active    any
		Channels  []channel
	}
	if err = a.request(ctx, "status", false, &status); err != nil {
		return channel{}, err
	}
	if !status.Connected || !strings.HasPrefix(status.Firmware, "RELAYCTL_V2 ") || status.Active != nil {
		return channel{}, errors.New("Arduino disconnected, busy or unexpected firmware")
	}
	// The press URL addresses only the pin. A duplicate mapping cannot
	// establish which labelled channel will receive the pulse.
	var match channel
	for _, ch := range status.Channels {
		if ch.Pin != pin {
			continue
		}
		if match.Pin != 0 {
			return channel{}, errors.New("ambiguous relay pin mapping")
		}
		match = ch
	}
	if match.Name == name && match.Enabled && match.MS == 500 {
		return match, nil
	}
	return channel{}, errors.New("verify the enabled relay pin, its label and its 500 ms momentary setting")
}
func (a Adapter) Test(ctx context.Context, t adapters.Target) (adapters.TestResult, error) {
	ch, err := a.check(ctx, t)
	if err != nil {
		return adapters.TestResult{Message: err.Error()}, nil
	}
	return adapters.TestResult{OK: true, Message: fmt.Sprintf("Arduino D%d · %s · connected, no press sent", ch.Pin, ch.Name), Capabilities: []model.Capability{adapters.Cap("start", t.Method.Commissioned, true, "relay", "500 ms momentary press after acknowledged shutdown")}}, nil
}

func (a Adapter) Start(ctx context.Context, t adapters.Target) (adapters.OpRef, error) {
	op := adapters.OpRef{NoRetry: true}
	if !t.Method.Commissioned || !t.RelayStartAuthorized {
		return op, errors.New("relay start requires a commissioned channel and a matching completed shutdown")
	}
	ch, err := a.check(ctx, t)
	if err != nil {
		return op, err
	}
	var result struct {
		Pin          int
		Name, Status string
		MS           int `json:"duration_ms"`
	}
	if err = a.request(ctx, fmt.Sprintf("channels/%d/press", ch.Pin), true, &result); err != nil || result.Status != "completed" || result.MS != 500 || result.Pin != ch.Pin || result.Name != ch.Name {
		return op, fmt.Errorf("%w: relay press outcome unknown, check the machine before any further action", adapters.ErrAmbiguous)
	}
	op.Detail = fmt.Sprintf("D%d short button press completed, waiting for the host", ch.Pin)
	return op, nil
}
