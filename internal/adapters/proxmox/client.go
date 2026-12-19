// SPDX-License-Identifier: Apache-2.0

// Package proxmox integrates Proxmox VE through its documented HTTPS API
// (api2/json) using an API token. Upstream API contract:
// POST /nodes/{node}/qemu/{vmid}/status/shutdown and the LXC equivalent take
// forceStop (default 0) and timeout; node shutdown is POST /nodes/{node}/status
// command=shutdown. RackPilot always sends forceStop=0 explicitly and never
// calls status/stop.
package proxmox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/palermostest25/RackPilot/internal/adapters"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
)

// Client talks to one Proxmox VE API endpoint.
type Client struct {
	Base  string // https://host:8006
	hc    *http.Client
	token string // USER@REALM!TOKENID=SECRET
	// Calls records every mutating request path (used by tests to assert
	// that no stop/force path is ever called).
	mu    sync.Mutex
	Calls []string
}

// APIError is a non-2xx response.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("proxmox API %d: %s", e.Status, e.Body)
}

var nodeRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]*$`)
var tokenIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9._-]+![A-Za-z0-9._-]+$`)

// NewClient creates a client. tokenID is USER@REALM!NAME, secret the UUID.
func NewClient(endpoint, tokenID, secret string, tlsc model.TLSConfig, timeout time.Duration) (*Client, error) {
	u, err := netx.HTTPSOrigin(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("proxmox endpoint must be https://host:8006")
	}
	if !tokenIDRe.MatchString(tokenID) {
		return nil, errors.New("token id must look like user@realm!tokenname")
	}
	if secret == "" || strings.ContainsAny(secret, " \n\r") {
		return nil, errors.New("token secret missing or invalid")
	}
	hc, err := netx.DeviceClient(tlsc, u.Hostname(), timeout)
	if err != nil {
		return nil, err
	}
	return &Client{Base: strings.TrimRight(endpoint, "/"), hc: hc, token: tokenID + "=" + secret}, nil
}

func (c *Client) do(ctx context.Context, method, path string, form url.Values, out any) error {
	if strings.HasPrefix(path, "/nodes/") {
		node := strings.Split(path, "/")[2]
		if !nodeRE.MatchString(node) {
			return errors.New("invalid Proxmox node")
		}
	}
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+"/api2/json"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Authorization", "PVEAPIToken="+c.token)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method != http.MethodGet {
		c.mu.Lock()
		if len(c.Calls) >= 256 {
			c.Calls = c.Calls[1:]
		}
		c.Calls = append(c.Calls, method+" "+path+"?"+safeForm(form))
		c.mu.Unlock()
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := netx.ReadBody(resp.Body, netx.MaxBody)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &APIError{Status: resp.StatusCode, Body: http.StatusText(resp.StatusCode)}
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	if len(env.Data) == 0 {
		return errors.New("missing API response data")
	}
	if out == nil {
		return nil
	}
	if string(env.Data) == "null" {
		return errors.New("null API response data")
	}
	return json.Unmarshal(env.Data, out)
}

func safeForm(f url.Values) string {
	if f == nil {
		return ""
	}
	return f.Encode()
}

// Version is /version.
type Version struct {
	Version string `json:"version"`
	Release string `json:"release"`
	RepoID  string `json:"repoid"`
}

// Version fetches the API version.
func (c *Client) Version(ctx context.Context) (Version, error) {
	var v Version
	return v, c.do(ctx, http.MethodGet, "/version", nil, &v)
}

// ClusterEntry is one /cluster/status row.
type ClusterEntry struct {
	Type    string `json:"type"` // cluster | node
	Name    string `json:"name"`
	ID      string `json:"id"`
	Online  int    `json:"online"`
	Quorate int    `json:"quorate"`
	Nodes   int    `json:"nodes"`
	Local   int    `json:"local"`
	NodeID  int    `json:"nodeid"`
	IP      string `json:"ip"`
	Version int    `json:"version"`
}

// ClusterStatus fetches /cluster/status.
func (c *Client) ClusterStatus(ctx context.Context) ([]ClusterEntry, error) {
	var v []ClusterEntry
	return v, c.do(ctx, http.MethodGet, "/cluster/status", nil, &v)
}

// Resource is a /cluster/resources entry.
type Resource struct {
	PlugInType string  `json:"plugintype"`
	ID         string  `json:"id"`
	Type       string  `json:"type"` // qemu | lxc | node | storage
	Node       string  `json:"node"`
	VMID       int     `json:"vmid"`
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	Lock       string  `json:"lock"`
	HAState    string  `json:"hastate"`
	Template   int     `json:"template"`
	Uptime     int64   `json:"uptime"`
	MaxMem     int64   `json:"maxmem"`
	CPU        float64 `json:"cpu"`
	Tags       string  `json:"tags"`
}

// Resources fetches guests and nodes.
func (c *Client) Resources(ctx context.Context) ([]Resource, error) {
	var v []Resource
	return v, c.do(ctx, http.MethodGet, "/cluster/resources", nil, &v)
}

// GuestConfig fetches a guest's config (subset decoded generically).
func (c *Client) GuestConfig(ctx context.Context, node, typ string, vmid int) (map[string]any, error) {
	if typ != "qemu" && typ != "lxc" {
		return nil, errors.New("invalid guest type")
	}
	var v map[string]any
	return v, c.do(ctx, http.MethodGet, fmt.Sprintf("/nodes/%s/%s/%d/config", url.PathEscape(node), typ, vmid), nil, &v)
}

// GuestStatus fetches status/current.
func (c *Client) GuestStatus(ctx context.Context, node, typ string, vmid int) (map[string]any, error) {
	if typ != "qemu" && typ != "lxc" {
		return nil, errors.New("invalid guest type")
	}
	var v map[string]any
	return v, c.do(ctx, http.MethodGet, fmt.Sprintf("/nodes/%s/%s/%d/status/current", url.PathEscape(node), typ, vmid), nil, &v)
}

// AgentPing pings the QEMU guest agent.
func (c *Client) AgentPing(ctx context.Context, node string, vmid int) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/nodes/%s/qemu/%d/agent/ping", url.PathEscape(node), vmid), url.Values{}, nil)
}

// Task is a node task.
type Task struct {
	UPID       string `json:"upid"`
	Type       string `json:"type"`
	ID         string `json:"id"`
	User       string `json:"user"`
	Status     string `json:"status"`
	ExitStatus string `json:"exitstatus"`
	StartTime  int64  `json:"starttime"`
	EndTime    int64  `json:"endtime"`
	Node       string `json:"node"`
}

// Tasks lists tasks on a node (optionally active only / for one vmid).
func (c *Client) Tasks(ctx context.Context, node string, vmid int, activeOnly bool, limit int) ([]Task, error) {
	q := url.Values{}
	if vmid > 0 {
		q.Set("vmid", strconv.Itoa(vmid))
	}
	if activeOnly {
		q.Set("source", "active")
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var v []Task
	return v, c.do(ctx, http.MethodGet, fmt.Sprintf("/nodes/%s/tasks?%s", url.PathEscape(node), q.Encode()), nil, &v)
}

// TaskStatus fetches a task's status.
func (c *Client) TaskStatus(ctx context.Context, node, upid string) (Task, error) {
	var v Task
	return v, c.do(ctx, http.MethodGet, fmt.Sprintf("/nodes/%s/tasks/%s/status", url.PathEscape(node), url.PathEscape(upid)), nil, &v)
}

// TaskLog fetches the tail of a task log.
func (c *Client) TaskLog(ctx context.Context, node, upid string, limit int) ([]string, error) {
	var v []struct {
		N int    `json:"n"`
		T string `json:"t"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/nodes/%s/tasks/%s/log?limit=%d", url.PathEscape(node), url.PathEscape(upid), limit), nil, &v); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(v))
	for _, l := range v {
		out = append(out, c.redact(l.T))
	}
	return out, nil
}

// HAResource is an HA-managed resource.
type HAResource struct {
	SID   string `json:"sid"`
	State string `json:"state"`
	Group string `json:"group"`
}

// HAResources lists HA resources.
func (c *Client) HAResources(ctx context.Context) ([]HAResource, error) {
	var v []HAResource
	return v, c.do(ctx, http.MethodGet, "/cluster/ha/resources", nil, &v)
}

// Permissions returns the effective privileges of the token on a path.
func (c *Client) Permissions(ctx context.Context, path string) (map[string]int, error) {
	var v map[string]map[string]int
	if err := c.do(ctx, http.MethodGet, "/access/permissions?path="+url.QueryEscape(path), nil, &v); err != nil {
		return nil, err
	}
	return v[path], nil
}

func guestTaskType(typ, action string) string {
	if typ == "lxc" {
		return "vz" + action
	}
	return "qm" + action
}

// A node can be executing many concurrent power tasks. A node match
// alone does not bind this task to the requested operation.
func matchesGuestTask(upid, node, action string, vmid int) bool {
	fields := strings.Split(upid, ":")
	return len(fields) >= 8 && upidNode(upid) == node && fields[5] == action && fields[6] == strconv.Itoa(vmid)
}

// ShutdownGuest requests a graceful shutdown. forceStop=0 is always sent.
func (c *Client) ShutdownGuest(ctx context.Context, node, typ string, vmid, timeoutSec int) (string, error) {
	if typ != "qemu" && typ != "lxc" {
		return "", errors.New("invalid guest type")
	}
	if timeoutSec < 1 || timeoutSec > 7200 {
		return "", errors.New("invalid shutdown timeout")
	}
	f := url.Values{"forceStop": {"0"}, "timeout": {strconv.Itoa(timeoutSec)}}
	var upid string
	err := c.do(ctx, http.MethodPost, fmt.Sprintf("/nodes/%s/%s/%d/status/shutdown", url.PathEscape(node), typ, vmid), f, &upid)
	if err != nil {
		return "", fmt.Errorf("%w: %w", adapters.ErrAmbiguous, err)
	}
	if !matchesGuestTask(upid, node, guestTaskType(typ, "shutdown"), vmid) {
		return "", fmt.Errorf("%w: missing or mismatched task ID", adapters.ErrAmbiguous)
	}
	return upid, nil
}

// StartGuest starts a guest.
func (c *Client) StartGuest(ctx context.Context, node, typ string, vmid int) (string, error) {
	if typ != "qemu" && typ != "lxc" {
		return "", errors.New("invalid guest type")
	}
	var upid string
	err := c.do(ctx, http.MethodPost, fmt.Sprintf("/nodes/%s/%s/%d/status/start", url.PathEscape(node), typ, vmid), url.Values{}, &upid)
	if err != nil {
		return "", fmt.Errorf("%w: %w", adapters.ErrAmbiguous, err)
	}
	if !matchesGuestTask(upid, node, guestTaskType(typ, "start"), vmid) {
		return "", fmt.Errorf("%w: missing or mismatched task ID", adapters.ErrAmbiguous)
	}
	return upid, nil
}

// ShutdownNode requests a node shutdown (after all gating).
func (c *Client) ShutdownNode(ctx context.Context, node string) error {
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf("/nodes/%s/status", url.PathEscape(node)), url.Values{"command": {"shutdown"}}, nil); err != nil {
		return fmt.Errorf("%w: %w", adapters.ErrAmbiguous, err)
	}
	return nil
}

// NodeStatus fetches /nodes/{node}/status.
func (c *Client) NodeStatus(ctx context.Context, node string) (map[string]any, error) {
	var v map[string]any
	return v, c.do(ctx, http.MethodGet, fmt.Sprintf("/nodes/%s/status", url.PathEscape(node)), nil, &v)
}

func (c *Client) redact(msg string) string {
	_, secret, _ := strings.Cut(c.token, "=")
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "[redacted]")
	}
	return msg
}
