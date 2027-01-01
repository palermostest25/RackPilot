# Proxmox VE

RackPilot uses the Proxmox HTTPS API with an API token. It never uses `qm stop`, `pct stop`, `forceStop=1` or host power-off as a timeout fallback, and it never changes `onboot`, HA, expected votes or locks.

## 1. Create tokens (on a Proxmox node)

**Proxmox → API token setup and removal** generates commands for your PVE major version (8 or 9). Review them, then run them yourself as root on one node:

```bash
# Inventory only (read)
pveum role add RackPilotAudit -privs "Sys.Audit VM.Audit Datastore.Audit"
pveum user add rackpilot-ro@pve --comment "RackPilot read-only"
pveum acl modify / -user rackpilot-ro@pve -role RackPilotAudit
pveum user token add rackpilot-ro@pve controller --privsep 0

# Optional: power management (adds VM.PowerMgmt, Sys.PowerMgmt and guest-agent audit)
pveum role add RackPilotPower -privs "Sys.Audit VM.Audit Datastore.Audit VM.GuestAgent.Audit VM.PowerMgmt Sys.PowerMgmt"
pveum user add rackpilot@pve --comment "RackPilot power orchestration"
pveum acl modify / -user rackpilot@pve -role RackPilotPower
pveum user token add rackpilot@pve controller --privsep 0 --comment "RackPilot controller"
```

The UI shows the matching revocation and removal commands. Start with the read-only token, and add the power token after a dry run.

## 2. Connect

**Systems → Integrations → Add**: type *Proxmox*, endpoint `https://<node>:8006`, token ID (`rackpilot@pve!controller`) and secret. Pin the node certificate (SHA-256 of the leaf, shown by `openssl x509 -in /etc/pve/local/pve-ssl.pem -noout -fingerprint -sha256`) or provide a CA. The test shows the version, cluster identity and missing privileges. Keep one integration per cluster.

**Proxmox → Preview inventory** lists nodes, VMs and containers with status, `onboot`, startup order, QGA configuration, HA state, locks and running tasks. Import creates systems (nodes as `proxmox_node`, guests as `guest` with a parent). It shows a diff first and never modifies Proxmox.

### New and deleted guests

You do not need to register guests. For every node that has RackPilot's **shutdown** role, RackPilot compares its guest list with Proxmox every hour, two hours before a scheduled shutdown, every 10 minutes after that, and again when the shutdown starts.

- A new VM or container joins the shutdown. VMs get an ACPI or guest-agent request, containers a clean stop of their init. Nothing has to be installed inside the guest.
- A deleted guest leaves it. If you restore the same guest later, its RackPilot settings come back.
- A reused ID is recognized by the guest's creation time and UUID, and becomes a new entry.
- Renames and moves between nodes are followed. Your own settings never change.

To keep a guest out, open it under **Systems** and turn on **Exclude from schedules** or **Always on**. Its host then stays on while the guest runs, and RackPilot tells you so before the shutdown.

The comparison only reads Proxmox. If a node is offline, the cluster is not quorate or the token cannot see every guest, nothing changes and RackPilot reports it. Turn it off with **Keep Proxmox guests up to date** in Settings.

## How shutdown works

For each guest, after refreshing inventory and checking it has not migrated:

1. Preflight: block on templates, config locks, HA-managed guests, or conflicting active tasks (backup, migrate, replicate…).
2. `POST /nodes/{node}/{qemu|lxc}/{vmid}/status/shutdown` with `forceStop=0` and the system's timeout (default 180 s).
3. Poll the UPID task, then confirm the guest is `stopped` from fresh cluster resources. A successful task alone is not proof.
4. On timeout or task error RackPilot retries up to the guest's **max attempts** (2 for guests added automatically). After that the step is **blocked**. RackPilot records the task log (redacted) and notifies you, and the host plus any shared outlet stay powered. You can **Recheck**, **Retry** (bounded) or **Skip**. Independent branches continue if `Continue independent branches` is enabled.

A node shuts down only after fresh verification that its guests are stopped. RackPilot also checks that no node tasks are active, no HA services need maintenance, Ceph is not in use, and the remaining cluster keeps quorum. QDevice setups or inconsistent vote data block the shutdown for manual review.

If a backup or another node task is running when a scheduled shutdown is due, RackPilot waits up to 30 minutes (**Wait for running host tasks**) before it stops any guest.

If a guest holds the node up and then stops within three hours, RackPilot finishes the shutdown by itself. It never does this in the last hour before the wake time.

**Shut down an unused NAS on its own** (off by default) covers a node that has to stay on. TrueNAS then shuts down only if Proxmox has no enabled network storage and TrueNAS reports no SMB service, NFS or iSCSI clients, running jobs, apps or VMs. If any of these is in use or cannot be read, the NAS stays on and the alert says why.

An unfinished night is closed once its morning start is over, or when the next shutdown replaces it. It stays in Activity as failed. A job that still has a command in flight is never closed or replaced.

Startup reverses the order: node (via BMC/WoL/PiKVM), wait for the API, then start only the guests that were running before (or your explicit list) with staggering. Guests with `onboot=1` that Proxmox already started are reconciled, not started twice.

## Guest diagnostics

Each guest's detail lists the last shutdown method, task log, whether QGA is enabled in config and whether it actually responds, ACPI hints and recent tasks. Typical fixes:

- **Windows**: install the signed VirtIO guest tools/QEMU guest agent from the official virtio-win ISO, set `agent: 1` in the VM options yourself, and check the power-button policy (`Power Options → Choose what the power buttons do → Shut down`, including the Group Policy for shutdown without logon). Pending updates and logged-on sessions can stall ACPI shutdown. Look at Event Log IDs 1074, 6008 and 41.
- **Linux**: install and enable `qemu-guest-agent`, and make sure `acpid` or systemd-logind handles the power button.
- **Appliances (Kemp LoadMaster, firewalls)**: do not install agents. Kemp shutdown is a guided manual step in its WUI (System Configuration → System Administration → System Reboot → Shutdown). RackPilot then verifies the VM stopped in Proxmox. A documented API shutdown command could not be confirmed from vendor docs, so none is sent. If the appliance halts but the VM stays running, confirm on its console and stop it yourself.

## Limits

- HA-managed guests are blocked rather than moved through HA maintenance. Handle them manually or remove them from HA first.
- Ceph clusters need a separate maintenance plan and are blocked.
- Colocation nodes are only shut down when you explicitly target them.
