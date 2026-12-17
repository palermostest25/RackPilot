# Research and reuse

This records what was studied before building RackPilot, what was reused, and why. Licences were checked against each project's repository on GitHub (December 2026).

## Projects studied

| Project | Licence | Version looked at | How RackPilot uses it |
|---|---|---|---|
| [Network UPS Tools](https://github.com/networkupstools/nut) | GPL-2.0-or-later | 2.8.5 (and 2.8.1 as packaged by Debian/PVE) | **Protocol and config formats only.** RackPilot speaks the documented `upsd` network protocol (RFC 9271) with its own Go client, and renders NUT's config files for a separately installed NUT. No NUT code is copied or linked. NUT stays the authority for drivers and the final `upsmon` shutdown. |
| [nut_webgui](https://github.com/SuperioOne/nut_webgui) | Apache-2.0 | v0.11.0 | Visual and information-design inspiration: compact UPS cards, status flag colours, variable tables. No code reused. |
| [PeaNUT](https://github.com/Brandawg93/PeaNUT) | Apache-2.0 | v6.2.0 | Ideas for the multi-server source list and dashboard layout. No code reused. |
| [nutwatch](https://github.com/JuanCF/nutwatch) | MIT | — | Reviewed for web-based NUT administration, hooks and WoL. Not reused: its hook model runs arbitrary scripts, which RackPilot deliberately avoids. RackPilot's managed NUT mode uses a typed root helper instead. |
| [go.nut](https://github.com/thegorangers/go.nut) | MIT | — | Reviewed as a Go NUT client. Not used: RackPilot needs STARTTLS with certificate pinning, bounded reads, strict quoting and reconnect behaviour, so it has its own small client (`internal/nut`). |
| [gofish](https://github.com/stmcginnis/gofish) | BSD-3-Clause | — | Reviewed. Not used: RackPilot needs only discovery, `ComputerSystem.Reset` with advertised `AllowableValues`, and power state, with pinning and a no-force guarantee. A ~300-line adapter is easier to audit than a full Redfish SDK. |
| [ipmitool](https://github.com/ipmitool/ipmitool) | BSD-style | (archived upstream; distro packages) | **Executed, not linked.** Used for legacy BMCs (iLO 4, Supermicro X10) when installed on the controller host. Fixed argument list, password via `IPMI_PASSWORD`, no shell. |
| [ntfy](https://github.com/binwiederhier/ntfy) | Apache-2.0 / GPL-2.0 (dual) | — | **API only.** Publishes JSON messages with `http` actions over HTTPS. No code reused. |
| [kardianos/service](https://github.com/kardianos/service) | Zlib | — | Reviewed for cross-platform services. Not used: the agent uses `golang.org/x/sys/windows/svc` directly on Windows, and generated systemd/launchd units elsewhere. |
| [PiKVM kvmd](https://github.com/pikvm/kvmd) | GPL-3.0 | — | **HTTP API only** (`/api/atx`, `/api/atx/power`, `/api/auth`). No code reused. RackPilot runs beside kvmd and does not touch its services, GPIO or storage. |
| [Proxmox qemu-server / pve-manager](https://git.proxmox.com/) | AGPL-3.0 | PVE 8.x / 9.x API | **HTTP API only** (`/api2/json`). Shutdown semantics (`forceStop=0`, UPID tasks, `pct shutdown` without `--forceStop`) were checked against the API viewer for the installed major versions. |
| Kemp LoadMaster | Proprietary | v1/v2 REST API docs | No documented graceful *shutdown* API call was confirmed in the vendor's API reference, so RackPilot uses the read-only API for connectivity tests and gives a **guided manual shutdown** (WUI: System Configuration → System Administration → System Reboot → Shutdown) verified by Proxmox guest state. |
| TrueNAS SCALE | GPL/LGPL (OS), API documented | 24.x/25.x REST `/api/v2.0` | **API only**: `system/info`, `core/get_jobs` (backup, scrub and replication inhibitors), `system/shutdown`. Version-gated. Nothing is installed on the NAS. |

## Protocol and vendor references

- NUT network protocol: RFC 9271. NUT user manual (primary/secondary, FSD, shutdown sequence), `upscmd`, `nutdrv_qx` (driver-dependent return delays) and the hardware compatibility list. No vendor-specific UPS behaviour is hard-coded. RackPilot reads each UPS's advertised commands and variables.
- DMTF Redfish schemas (`ComputerSystem.Reset`, `ResetType@Redfish.AllowableValues`, `PowerState`) and HPE iLO REST docs. iLO 4 firmware often omits `GracefulShutdown`. RackPilot then reports shutdown as unsupported rather than falling back to a force action.
- Proxmox API viewer and `pve-docs`: guest shutdown, QGA, HA, quorum, replication and backup locks. Proxmox wiki on the QEMU guest agent and Windows VirtIO prerequisites.
- PiKVM docs (V2, FAQ, config, API): read-only root, `rw`/`ro`, ATX API, DIY V2 boards that have no ATX wiring.
- ntfy publish docs: JSON publishing, `http` actions, access tokens.

## Go and JavaScript dependencies

All runtime dependencies are permissively licensed. `go-licenses` and `npm` licence checks run in CI. See [THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md) for the full list.

| Dependency | Licence | Why |
|---|---|---|
| modernc.org/sqlite | BSD-3-Clause | Pure-Go SQLite: static binaries for arm64/armv7/amd64 without CGO |
| golang.org/x/crypto | BSD-3-Clause | bcrypt (passwords), Argon2id (backup passphrase) |
| golang.org/x/sys | BSD-3-Clause | Windows service control for the agent |
| React, react-dom | MIT | UI |
| lucide-react | ISC | Icons |
| @fontsource-variable/inter | OFL-1.1 | Self-hosted UI font (no CDN) |
| Vite, TypeScript, Playwright, Prettier | MIT / Apache-2.0 | Build and test only, not shipped |

## Design decisions from the research

1. **Coexist with NUT, do not replace it.** NUT drivers support far more hardware than any new project could. `upsmon` is a proven last-resort shutdown. RackPilot adds orchestration: ordering, verification, recovery and notifications. It never disables native protection.
2. **Pure-Go, single binary.** The PiKVM is an ARM board with a read-only root filesystem. One static binary with the UI embedded avoids Node/Python runtimes and package installs on the appliance. Idle RSS is about 18 MiB.
3. **SQLite with WAL and `synchronous=FULL`.** It is durable across sudden power loss. Telemetry is batched (5-minute flush) so the SD card or USB SSD is not written continuously.
4. **Graceful-only adapters.** Every vendor API studied has a force option (`forceStop`, `ForceOff`, `chassis power off`, ATX long press). None of them are wired into RackPilot, so an automation bug cannot use them.
5. **Evidence-based "off".** Ping loss, a vanished agent or an expired ARP entry is not proof. Only hypervisor, BMC or commissioned-outlet evidence bound to the system's identity allows an outlet cut.
