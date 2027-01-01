// SPDX-License-Identifier: Apache-2.0

package proxmox

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// GuestInfo is an inventory row for the Proxmox screen.
type GuestInfo struct {
	VMID         int      `json:"vmid"`
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	Node         string   `json:"node"`
	Status       string   `json:"status"`
	Lock         string   `json:"lock,omitempty"`
	HAState      string   `json:"ha_state,omitempty"`
	Template     bool     `json:"template"`
	OSType       string   `json:"ostype,omitempty"`
	AgentEnabled bool     `json:"agent_enabled"`
	OnBoot       bool     `json:"onboot"`
	Startup      string   `json:"startup,omitempty"`
	Tags         string   `json:"tags,omitempty"`
	ActiveTasks  []string `json:"active_tasks"`
	Storage      []string `json:"storage"`
	Passthrough  []string `json:"passthrough"`
	ACPI         *bool    `json:"acpi,omitempty"`
	ConfigError  string   `json:"config_error,omitempty"`
	// Identity holds what Proxmox keeps with a guest for its whole life, such
	// as its creation time, so a reused ID is not mistaken for the old guest.
	Identity []string `json:"-"`
}

// NodeInfo is an inventory node.
type NodeInfo struct {
	Name   string `json:"name"`
	Online bool   `json:"online"`
	IP     string `json:"ip,omitempty"`
	Local  bool   `json:"local"`
}

// Inventory is a read-only snapshot.
type Inventory struct {
	Version     string       `json:"version"`
	ClusterName string       `json:"cluster_name,omitempty"`
	Quorate     bool         `json:"quorate"`
	Nodes       []NodeInfo   `json:"nodes"`
	Guests      []GuestInfo  `json:"guests"`
	HA          []HAResource `json:"ha"`
	Warnings    []string     `json:"warnings"`
}

// FetchInventory reads nodes, guests, configs and active tasks.
func FetchInventory(ctx context.Context, c *Client) (*Inventory, error) {
	inv := &Inventory{Nodes: []NodeInfo{}, Guests: []GuestInfo{}, HA: []HAResource{}, Warnings: []string{}}
	v, err := c.Version(ctx)
	if err != nil {
		return nil, err
	}
	inv.Version = v.Version
	cs, err := c.ClusterStatus(ctx)
	if err != nil {
		return nil, err
	}
	inv.Quorate = true
	for _, e := range cs {
		switch e.Type {
		case "cluster":
			inv.ClusterName = e.Name
			inv.Quorate = e.Quorate == 1
		case "node":
			inv.Nodes = append(inv.Nodes, NodeInfo{Name: e.Name, Online: e.Online == 1, IP: e.IP, Local: e.Local == 1})
		}
	}
	if !inv.Quorate {
		inv.Warnings = append(inv.Warnings, "cluster is NOT quorate: guest operations may fail; RackPilot will block plans touching this cluster")
	}
	if ha, err := c.HAResources(ctx); err == nil {
		inv.HA = ha
	} else {
		inv.Warnings = append(inv.Warnings, "Cannot read HA configuration: "+err.Error())
	}
	res, err := c.Resources(ctx)
	if err != nil {
		return nil, err
	}
	active := map[string][]string{}
	for _, n := range inv.Nodes {
		if !n.Online {
			continue
		}
		if tasks, err := c.Tasks(ctx, n.Name, 0, true, 100); err == nil {
			for _, t := range tasks {
				if t.ID != "" && activeTask(t) {
					active[t.ID] = append(active[t.ID], t.Type)
				}
			}
		} else {
			inv.Warnings = append(inv.Warnings, "Cannot list tasks on "+n.Name+": "+err.Error())
		}
	}
	var mu sync.Mutex
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, r := range res {
		if r.Type != "qemu" && r.Type != "lxc" {
			continue
		}
		g := GuestInfo{VMID: r.VMID, Name: r.Name, Type: r.Type, Node: r.Node, Status: r.Status, Lock: r.Lock, HAState: r.HAState, Template: r.Template == 1, Tags: r.Tags, ActiveTasks: active[fmt.Sprint(r.VMID)]}
		if g.ActiveTasks == nil {
			g.ActiveTasks = []string{}
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(g GuestInfo) {
			defer wg.Done()
			defer func() { <-sem }()
			cfg, err := c.GuestConfig(ctx, g.Node, g.Type, g.VMID)
			if err != nil {
				g.ConfigError = err.Error()
			} else {
				applyConfig(&g, cfg)
			}
			mu.Lock()
			inv.Guests = append(inv.Guests, g)
			mu.Unlock()
		}(g)
	}
	wg.Wait()
	sort.Slice(inv.Guests, func(i, j int) bool { return inv.Guests[i].VMID < inv.Guests[j].VMID })
	return inv, nil
}

// CompleteInventory is FetchInventory for decisions: it fails unless every
// node is online and the token can see every guest, and both the cluster view
// and each node's own list agree. A partial list must never add or retire one.
func CompleteInventory(ctx context.Context, c *Client) (*Inventory, error) {
	perms, err := c.Permissions(ctx, "/")
	if err != nil {
		return nil, err
	}
	if perms["VM.Audit"] != 1 || perms["Sys.Audit"] != 1 {
		return nil, &BlockedError{"the token needs propagated VM.Audit and Sys.Audit on / to see every guest"}
	}
	inv, err := FetchInventory(ctx, c)
	if err != nil {
		return nil, err
	}
	if !inv.Quorate || len(inv.Nodes) == 0 {
		return nil, &BlockedError{"the cluster is not quorate"}
	}
	listed := map[int]string{}
	for _, n := range inv.Nodes {
		if !n.Online || !nodeRE.MatchString(n.Name) {
			return nil, &BlockedError{"node " + n.Name + " is offline, so its guests cannot be listed"}
		}
		for _, typ := range []string{"qemu", "lxc"} {
			var rows []Resource
			if err := c.do(ctx, http.MethodGet, "/nodes/"+n.Name+"/"+typ, nil, &rows); err != nil {
				return nil, err
			}
			for _, r := range rows {
				listed[r.VMID] = n.Name + "/" + typ
			}
		}
	}
	for _, g := range inv.Guests {
		if listed[g.VMID] != g.Node+"/"+g.Type {
			return nil, &BlockedError{"the guest list is changing right now"}
		}
		delete(listed, g.VMID)
	}
	if len(listed) > 0 {
		return nil, &BlockedError{"the guest list is changing right now"}
	}
	return inv, ctx.Err()
}

var diskKey = regexp.MustCompile(`^(rootfs|(ide|sata|scsi|virtio|mp|efidisk|tpmstate)[0-9]+)$`)
var storeID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
var agentEnabledRe = regexp.MustCompile(`(^|,)\s*(enabled=)?1\s*(,|$)`)

func applyConfig(g *GuestInfo, cfg map[string]any) {
	g.Storage = []string{}
	g.Passthrough = []string{}
	stores := map[string]bool{}
	for key, value := range cfg {
		if strings.HasPrefix(key, "hostpci") || strings.HasPrefix(key, "usb") {
			g.Passthrough = append(g.Passthrough, key)
		}
		if !diskKey.MatchString(key) {
			continue
		}
		vol := strings.TrimPrefix(fmt.Sprint(value), "file=")
		if strings.HasPrefix(vol, "/") {
			g.Passthrough = append(g.Passthrough, key)
			continue
		}
		if store, _, ok := strings.Cut(vol, ":"); ok && storeID.MatchString(store) && !stores[store] {
			stores[store] = true
			g.Storage = append(g.Storage, store)
		}
	}
	sort.Strings(g.Storage)
	sort.Strings(g.Passthrough)
	if g.Type == "qemu" {
		enabled := fmt.Sprint(cfg["acpi"]) != "0"
		g.ACPI = &enabled
	}
	g.OSType, _ = cfg["ostype"].(string)
	if a, ok := cfg["agent"]; ok {
		s := fmt.Sprint(a)
		g.AgentEnabled = agentEnabledRe.MatchString(s)
	}
	if ob, ok := cfg["onboot"]; ok {
		g.OnBoot = fmt.Sprint(ob) == "1"
	}
	g.Startup, _ = cfg["startup"].(string)
	meta, _ := cfg["meta"].(string)
	smbios, _ := cfg["smbios1"].(string)
	for _, kv := range strings.Split(meta+","+smbios, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(kv), "=")
		if (k == "ctime" || k == "uid" || k == "uuid") && v != "" {
			g.Identity = append(g.Identity, k+"="+v)
		}
	}
	if l, ok := cfg["lock"].(string); ok && g.Lock == "" {
		g.Lock = l
	}
}

// Diagnostics is a read-only troubleshooting report for one guest.
type Diagnostics struct {
	Guest        GuestInfo `json:"guest"`
	AgentPing    string    `json:"agent_ping"` // ok | not enabled | failed: ...
	RecentTasks  []Task    `json:"recent_tasks"`
	LastShutdown []string  `json:"last_shutdown_log"`
	Findings     []string  `json:"findings"`
	Remediation  []Remedy  `json:"remediation"`
}

// Remedy is an operator step. Commands are displayed, never executed.
type Remedy struct {
	Title   string `json:"title"`
	Where   string `json:"where"` // proxmox host | guest (windows) | guest (linux) | appliance UI
	Command string `json:"command,omitempty"`
	Detail  string `json:"detail"`
}

// Diagnose gathers diagnostics for a VMID.
func Diagnose(ctx context.Context, c *Client, vmid int, appliance string) (*Diagnostics, error) {
	res, err := c.Resources(ctx)
	if err != nil {
		return nil, err
	}
	var r *Resource
	for i := range res {
		if res[i].VMID == vmid && (res[i].Type == "qemu" || res[i].Type == "lxc") {
			r = &res[i]
		}
	}
	if r == nil {
		return nil, fmt.Errorf("guest %d not found", vmid)
	}
	d := &Diagnostics{Guest: GuestInfo{VMID: r.VMID, Name: r.Name, Type: r.Type, Node: r.Node, Status: r.Status, Lock: r.Lock, HAState: r.HAState, ActiveTasks: []string{}}, Findings: []string{}, Remediation: []Remedy{}}
	if cfg, err := c.GuestConfig(ctx, r.Node, r.Type, r.VMID); err == nil {
		applyConfig(&d.Guest, cfg)
	} else {
		d.Guest.ConfigError = err.Error()
		d.Findings = append(d.Findings, "could not read config: "+err.Error())
	}
	if d.Guest.ACPI != nil && !*d.Guest.ACPI {
		d.Findings = append(d.Findings, "ACPI is disabled in the VM configuration.")
	}
	if tasks, err := c.Tasks(ctx, r.Node, vmid, true, 100); err == nil {
		for _, task := range tasks {
			if activeTask(task) {
				d.Guest.ActiveTasks = append(d.Guest.ActiveTasks, task.Type)
			}
		}
	} else {
		d.Findings = append(d.Findings, "Cannot read active tasks: "+err.Error())
	}
	if r.Type == "qemu" {
		switch {
		case d.Guest.ConfigError != "":
			d.AgentPing = "configuration unavailable"
		case !d.Guest.AgentEnabled:
			d.AgentPing = "not enabled"
			d.Findings = append(d.Findings, "QEMU guest agent is not enabled in the VM config: shutdown uses ACPI only, which the guest may ignore.")
		case r.Status != "running":
			d.AgentPing = "guest not running"
		default:
			if err := c.AgentPing(ctx, r.Node, r.VMID); err != nil {
				d.AgentPing = "failed: " + err.Error()
				d.Findings = append(d.Findings, "Guest agent is enabled in config but not answering: the agent service inside the guest is missing, stopped or the VirtIO serial device is absent. Proxmox will wait for the agent and the shutdown may time out.")
			} else {
				d.AgentPing = "ok"
			}
		}
	} else {
		d.AgentPing = "n/a (container)"
	}
	if tasks, err := c.Tasks(ctx, r.Node, r.VMID, false, 15); err == nil {
		d.RecentTasks = tasks
		for _, t := range tasks {
			if (t.Type == "qmshutdown" || t.Type == "vzshutdown") && !activeTask(t) {
				if logs, err := c.TaskLog(ctx, r.Node, t.UPID, 30); err == nil {
					d.LastShutdown = logs
				}
				if t.ExitStatus == "" {
					t.ExitStatus = t.Status
				}
				if t.ExitStatus != "OK" {
					d.Findings = append(d.Findings, "Last shutdown task ended with: "+c.redact(t.ExitStatus))
				}
				break
			}
		}
	}
	if d.RecentTasks == nil {
		d.RecentTasks = []Task{}
	}
	if d.Guest.Lock != "" {
		d.Findings = append(d.Findings, "Config lock '"+d.Guest.Lock+"' is set. Wait for the backup/migration to finish; RackPilot never runs `qm unlock`.")
	}
	if r.HAState != "" {
		d.Findings = append(d.Findings, "Guest is HA-managed ("+r.HAState+"): RackPilot does not stop HA resources directly.")
	}
	d.Remediation = remediation(d.Guest, vmid, appliance)
	return d, nil
}

func remediation(g GuestInfo, vmid int, appliance string) []Remedy {
	var out []Remedy
	if appliance == "kemp" {
		return []Remedy{
			{Title: "Shut down LoadMaster from its own UI", Where: "appliance UI", Detail: "LoadMaster WUI: System Configuration → System Administration → System Reboot → Shutdown. RackPilot then verifies the VM is stopped in Proxmox."},
			{Title: "Do not install agents on the appliance", Where: "appliance", Detail: "LoadMaster is a vendor appliance: installing packages or using undocumented shell commands is unsupported and may be overwritten by upgrades."},
			{Title: "If the VM halts but stays 'running' in Proxmox", Where: "proxmox host", Detail: "Some appliances halt the OS without powering off virtual hardware. Confirm on the console that it is halted, then stop it yourself from the Proxmox UI. RackPilot will not guess a reset endpoint or force it."},
			{Title: "HA partner", Where: "appliance UI", Detail: "If this LoadMaster is one of an HA pair, shut down the passive unit first and never both without a plan; check whether the controller or ntfy is published through it."},
		}
	}
	isWin := strings.HasPrefix(g.OSType, "win")
	if g.Type == "qemu" && !g.AgentEnabled {
		out = append(out, Remedy{Title: "Enable the QEMU guest agent option (after installing the agent in the guest)", Where: "proxmox host", Command: fmt.Sprintf("qm set %d --agent enabled=1", vmid), Detail: "Takes effect after the next full VM stop/start. RackPilot does not change VM config for you."})
	}
	if isWin {
		out = append(out,
			Remedy{Title: "Install the signed VirtIO guest tools", Where: "guest (windows)", Detail: "Download the stable virtio-win ISO from https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/ , attach it, run virtio-win-guest-tools.exe (includes qemu-ga). Verify the 'QEMU Guest Agent' service is Running and Automatic."},
			Remedy{Title: "Check the guest agent from the host", Where: "proxmox host", Command: fmt.Sprintf("qm agent %d ping", vmid), Detail: "No output and exit code 0 means the agent answers."},
			Remedy{Title: "Make the power button shut down (AC)", Where: "guest (windows)", Command: "powercfg /setacvalueindex SCHEME_CURRENT SUB_BUTTONS PBUTTONACTION 3 && powercfg /setactive SCHEME_CURRENT", Detail: "3 = Shut down. Also check Group Policy: Computer Configuration → Windows Settings → Security Settings → Local Policies → Security Options → 'Shutdown: Allow system to be shut down without having to log on' = Enabled."},
			Remedy{Title: "Look for stalled updates or blocking apps", Where: "guest (windows)", Command: `wevtutil qe System /q:"*[System[(EventID=1074 or EventID=6006 or EventID=6008 or EventID=41)]]" /c:10 /rd:true /f:text`, Detail: "Pending Windows Update installs, open RDP sessions with unsaved work, or services refusing to stop can hold shutdown. RackPilot does not disable updates."},
			Remedy{Title: "Alternative: RackPilot Windows agent", Where: "guest (windows)", Detail: "Enroll the RackPilot agent inside the guest and add an 'agent' shutdown method ordered before the Proxmox method; it requests shutdown from inside the OS independently of QGA/ACPI."},
		)
	} else if g.Type == "qemu" {
		out = append(out,
			Remedy{Title: "Install and start the guest agent", Where: "guest (linux)", Command: "sudo apt install qemu-guest-agent && sudo systemctl enable --now qemu-guest-agent", Detail: "Use dnf/pacman equivalents on other distributions."},
			Remedy{Title: "Make sure ACPI power key triggers poweroff", Where: "guest (linux)", Command: "grep -i HandlePowerKey /etc/systemd/logind.conf", Detail: "Should be unset or 'poweroff'. Minimal images may need acpid."},
			Remedy{Title: "Find what delays shutdown", Where: "guest (linux)", Command: "journalctl -b -1 -n 200 --no-pager | grep -iE 'stop job|timed out|inhibit'", Detail: "Long stop jobs and inhibitors (systemd-inhibit --list) show up here."},
		)
	} else {
		out = append(out, Remedy{Title: "Check container shutdown", Where: "proxmox host", Command: fmt.Sprintf("pct exec %d -- systemctl list-jobs", vmid), Detail: "Containers shut down via their init. A hung service inside delays it; the shutdown task fails after the timeout and RackPilot leaves it running."})
	}
	return out
}

// SetupCommands returns least-privilege setup and revocation commands for
// the owner to run on a Proxmox node shell. Nothing is executed by RackPilot.
type SetupCommands struct {
	Setup          []string `json:"setup"`
	ReadOnly       []string `json:"read_only"`
	RevokeReadOnly []string `json:"revoke_read_only"`
	Revoke         []string `json:"revoke"`
	Notes          []string `json:"notes"`
}

// GenerateSetup builds commands for a PVE major version.
func GenerateSetup(pveMajor int) SetupCommands {
	agentPriv := "VM.GuestAgent.Audit"
	if pveMajor > 0 && pveMajor < 9 {
		agentPriv = ""
	}
	return SetupCommands{
		Setup: []string{
			fmt.Sprintf(`pveum role add RackPilotPower -privs "Sys.Audit VM.Audit Datastore.Audit %s VM.PowerMgmt Sys.PowerMgmt"`, agentPriv),
			`pveum user add rackpilot@pve --comment "RackPilot power orchestration"`,
			`pveum acl modify / -user rackpilot@pve -role RackPilotPower`,
			`pveum user token add rackpilot@pve controller --privsep 0 --comment "RackPilot controller"`,
		},
		ReadOnly: []string{
			`pveum role add RackPilotAudit -privs "Sys.Audit VM.Audit Datastore.Audit"`,
			`pveum user add rackpilot-ro@pve --comment "RackPilot read-only"`,
			`pveum acl modify / -user rackpilot-ro@pve -role RackPilotAudit`,
			`pveum user token add rackpilot-ro@pve controller --privsep 0`,
		},
		RevokeReadOnly: []string{
			`pveum user token remove rackpilot-ro@pve controller`,
			`pveum acl delete / -user rackpilot-ro@pve -role RackPilotAudit`,
			`pveum user delete rackpilot-ro@pve`,
			`pveum role delete RackPilotAudit`,
		},
		Revoke: []string{
			`pveum user token remove rackpilot@pve controller`,
			`pveum acl delete / -user rackpilot@pve -role RackPilotPower`,
			`pveum user delete rackpilot@pve`,
			`pveum role delete RackPilotPower`,
		},
		Notes: []string{
			"The token secret is shown once by `pveum user token add`. Paste it into RackPilot's password field; it is stored encrypted and never shown again.",
			"No root@pam token is needed. Sys.PowerMgmt is only used for node shutdown after every guest is verified stopped.",
			"Guest-scoped power access requires separate audit rights on the node. Node shutdown requires complete propagated audit visibility and no guest ACL exclusions.",
			"On older PVE versions guest ping may require broad VM.Monitor privileges. These commands omit them. Diagnose QGA from the node console instead.",
			"Copy the API certificate fingerprint from Datacenter → <node> → System → Certificates (pve-ssl.pem) to pin it.",
		},
	}
}
