// SPDX-License-Identifier: Apache-2.0
package proxmox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/palermostest25/RackPilot/internal/adapters"
)

// The cluster resource list can lag migration and power transitions. A stale
// stopped entry must never be used as evidence when the node cannot answer.
func verifyGuest(ctx context.Context, c *Client, r *Resource) error {
	status, err := c.GuestStatus(ctx, r.Node, r.Type, r.VMID)
	if err != nil {
		return err
	}
	if id, ok := status["vmid"]; ok && id != float64(r.VMID) && id != strconv.Itoa(r.VMID) {
		return &BlockedError{"guest identity changed; refresh inventory"}
	}
	if status["status"] != r.Status {
		return &BlockedError{"guest state changed; refresh inventory"}
	}
	if lock, _ := status["lock"].(string); lock != "" {
		r.Lock = lock
	}
	if r.Status == "stopped" && r.Lock != "" {
		return &BlockedError{"cannot confirm stopped state while guest is locked: " + r.Lock}
	}
	return nil
}

// A console connection is not itself a power or storage task. Any jobs
// launched through it still appear separately and remain blockers.
func activeTask(t Task) bool {
	return t.Type != "vncproxy" && t.Type != "vncshell" && (t.Status == "" || strings.EqualFold(t.Status, "running"))
}

func checkCluster(ctx context.Context, c *Client, node string, removing bool) error {
	rows, err := c.ClusterStatus(ctx)
	if err != nil {
		return err
	}
	online := map[string]bool{}
	expected := 0
	for _, row := range rows {
		switch row.Type {
		case "cluster":
			if row.Quorate != 1 || row.Nodes < 1 {
				return &BlockedError{"cluster lacks confirmed quorum"}
			}
			expected = row.Nodes
		case "node":
			online[row.Name] = row.Online == 1
		}
	}
	if !online[node] || expected == 0 && len(online) != 1 || expected > 0 && len(online) != expected {
		return &BlockedError{"node offline or incomplete cluster membership"}
	}
	if !removing || expected == 0 {
		return nil
	}
	var nodes []struct {
		Node  string       `json:"node"`
		Votes *json.Number `json:"quorum_votes"`
	}
	if err := c.do(ctx, http.MethodGet, "/cluster/config/nodes", nil, &nodes); err != nil {
		return err
	}
	var qdevice map[string]any
	if err := c.do(ctx, http.MethodGet, "/cluster/config/qdevice", nil, &qdevice); err != nil {
		return err
	}
	if len(qdevice) > 0 {
		return &BlockedError{"QDevice vote policy requires manual quorum review"}
	}
	total, remaining := 0, 0
	for _, n := range nodes {
		up, ok := online[n.Node]
		if !ok {
			return &BlockedError{"inconsistent cluster vote membership"}
		}
		delete(online, n.Node)
		votes := 1
		if n.Votes != nil {
			votes, err = strconv.Atoi(n.Votes.String())
			if err != nil {
				return &BlockedError{"invalid quorum vote count"}
			}
		}
		if votes < 0 || votes > 65535 {
			return &BlockedError{"invalid quorum votes"}
		}
		total += votes
		if n.Node != node && up {
			remaining += votes
		}
	}
	// Both inventories agree this quorate member is the entire cluster.
	// There are no remaining peers whose quorum could be lost.
	if expected == 1 && len(nodes) == 1 && len(online) == 0 && total == 1 && remaining == 0 {
		return nil
	}
	if len(online) > 0 || remaining <= total/2 {
		return &BlockedError{fmt.Sprintf("cannot verify quorum after shutdown (%d of %d votes remain)", remaining, total)}
	}
	return nil
}

func preflightGuest(ctx context.Context, c *Client, r *Resource, action string) (adapters.OpRef, error) {
	var op adapters.OpRef
	if r.Template != 0 || r.Lock != "" || r.HAState != "" && r.HAState != "ignored" {
		return op, &BlockedError{fmt.Sprintf("guest %d is a template, locked (%s) or HA-managed (%s)", r.VMID, r.Lock, r.HAState)}
	}
	if err := checkCluster(ctx, c, r.Node, false); err != nil {
		return op, err
	}
	perms, err := c.Permissions(ctx, "/nodes/"+r.Node)
	if err != nil {
		return op, err
	}
	if !hasKey(perms, "Sys.Audit") {
		return op, &BlockedError{"Sys.Audit required to see other users' tasks"}
	}
	cfg, err := c.GuestConfig(ctx, r.Node, r.Type, r.VMID)
	if err != nil {
		return op, err
	}
	if lock, _ := cfg["lock"].(string); lock != "" {
		return op, &BlockedError{"guest configuration locked: " + lock}
	}
	tasks, err := c.Tasks(ctx, r.Node, r.VMID, true, 100)
	if err != nil {
		return op, err
	}
	if len(tasks) >= 100 {
		return op, &BlockedError{"task list may be incomplete"}
	}
	want := guestTaskType(r.Type, action)
	for _, task := range tasks {
		if !activeTask(task) {
			continue
		}
		if task.Type != want || task.ID != strconv.Itoa(r.VMID) || !matchesGuestTask(task.UPID, r.Node, want, r.VMID) || op.Ref != "" {
			return adapters.OpRef{}, &BlockedError{"conflicting active task: " + task.Type}
		}
		op = adapters.OpRef{Ref: task.UPID, Detail: "existing " + action + " task adopted"}
	}
	if err := verifyGuest(ctx, c, r); err != nil {
		return adapters.OpRef{}, err
	}
	if r.Lock != "" {
		return adapters.OpRef{}, &BlockedError{"guest became locked: " + r.Lock}
	}
	return op, nil
}

// PreflightNodeShutdown checks propagated audit access to avoid treating
// filtered inventories as empty. An exclusion never permits a running guest
// to be left to the host's forced shutdown service.
func PreflightNodeShutdown(ctx context.Context, c *Client, node string, fullCluster bool, _ string) error {
	if !nodeRE.MatchString(node) {
		return &BlockedError{"invalid node name"}
	}
	perms, err := c.Permissions(ctx, "/")
	if err != nil {
		return err
	}
	if perms["VM.Audit"] != 1 || perms["Sys.Audit"] != 1 || perms["Datastore.Audit"] != 1 {
		return &BlockedError{"node shutdown requires propagated Datastore.Audit, VM.Audit and Sys.Audit on /"}
	}
	if err := checkCluster(ctx, c, node, !fullCluster); err != nil {
		return err
	}
	ha, err := c.HAResources(ctx)
	if err != nil {
		return err
	}
	for _, service := range ha {
		if service.State != "ignored" {
			return &BlockedError{"review HA maintenance for " + service.SID + " before node shutdown"}
		}
	}
	if err := checkNodeTasks(ctx, c, node); err != nil {
		return err
	}
	// Compare the cluster view with direct, node-local inventories. A newly
	// started or migrated guest in either view vetoes the host command.
	res, err := c.Resources(ctx)
	if err != nil {
		return err
	}
	seen := false
	for _, r := range res {
		if r.Node != node {
			continue
		}
		switch r.Type {
		case "node":
			seen = r.Status == "online"
		case "qemu", "lxc":
			if r.Status != "stopped" || r.Lock != "" || r.HAState != "" && r.HAState != "ignored" {
				return &BlockedError{fmt.Sprintf("guest %d on %s is %s, locked or HA-managed", r.VMID, node, r.Status)}
			}
		case "storage":
			if r.PlugInType == "rbd" || r.PlugInType == "cephfs" {
				return &BlockedError{"Ceph requires a separate maintenance plan"}
			}
		}
	}
	if !seen {
		return &BlockedError{"node missing or offline in resource inventory"}
	}
	for _, typ := range []string{"qemu", "lxc"} {
		var guests []Resource
		if err := c.do(ctx, http.MethodGet, "/nodes/"+node+"/"+typ, nil, &guests); err != nil {
			return err
		}
		for _, g := range guests {
			if g.Status != "stopped" || g.Lock != "" {
				return &BlockedError{fmt.Sprintf("local %s %d on %s is %s or locked", typ, g.VMID, node, g.Status)}
			}
		}
	}
	return nil
}

// CheckNodeTasks can run before draining guests. The final node preflight
// repeats this check because new work may arrive during a shutdown.
func (a NodeAdapter) CheckNodeTasks(ctx context.Context, t adapters.Target) error {
	c, err := a.Pool.Client(ctx, t.Integration, t.Secret)
	if err != nil {
		return err
	}
	return checkNodeTasks(ctx, c, nodeName(t))
}

func checkNodeTasks(ctx context.Context, c *Client, node string) error {
	if !nodeRE.MatchString(node) {
		return &BlockedError{"invalid node name"}
	}
	tasks, err := c.Tasks(ctx, node, 0, true, 100)
	if err != nil {
		return err
	}
	if len(tasks) >= 100 {
		return &BlockedError{"node task list may be incomplete"}
	}
	for _, task := range tasks {
		if activeTask(task) {
			return &BlockedError{"active node task: " + task.Type}
		}
	}
	return nil
}
