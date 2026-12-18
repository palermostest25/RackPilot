# Compatibility

Status terms:

- **Tested**: automated tests run the real code on that platform or against a protocol-faithful fake.
- **Simulated**: exercised only in the demo or simulation world.
- **Hardware verification required**: implemented and tested against fakes, but not yet run against real hardware of that type. Commission it yourself ([COMMISSIONING.md](COMMISSIONING.md)).
- **Unsupported**: deliberately not implemented. The reason is given.

Nothing in this release has been run against the owner's real hardware.

## Controller

| Platform | Status |
|---|---|
| Linux amd64, systemd (Debian 13 VM) | Tested: unit, integration and browser tests; install, reboot, crash restart, missing mount, upgrade, rollback, reconfigure and uninstall in a disposable QEMU VM |
| Linux arm64 | Tests run natively in CI (`ubuntu-24.04-arm`) with the race detector. Hardware verification required on Raspberry Pi / PiKVM |
| Linux armv7 (32-bit userland, older PiKVM OS images) | Tests run under QEMU user emulation in CI. Hardware verification required |
| PiKVM V2/V3/V4 (Arch Linux ARM, read-only root) | Installer handles `rw`/`ro`, UUID data mount and fail-closed start. Simulated read-only root in a VM. Hardware verification required |
| Container (linux/amd64, linux/arm64) | Tested in CI: non-root, read-only root, persistent volume, restart |
| Windows / macOS controller | Unsupported: the controller targets an always-on Linux appliance. Agents run on Windows and macOS |

Browsers: current Chromium, Firefox and Safari. Automated browser tests use Chromium at desktop (1280×800) and phone (390×844) sizes.

## Agents

| OS | Service | Shutdown | Status |
|---|---|---|---|
| Linux (systemd) amd64/arm64/armv7 | systemd unit | `systemctl --no-ask-password poweroff` | Protocol tested against the controller. Install script syntax checked. Hardware verification required |
| Windows 10/11, Server 2019–2025 amd64/arm64 | Windows service (SCM), automatic start | `shutdown.exe /s /t 0` (never `/f`) | Cross-compiled only. Hardware verification required |
| macOS 13+ amd64/arm64 | launchd LaunchDaemon | `/sbin/shutdown -h now` | Cross-compiled only. Hardware verification required |
| Other Unix (BSD) | — | — | Unsupported: no service integration was built or tested |

## Power methods

| Method | Observe | Graceful shutdown | Start | Status |
|---|---|---|---|---|
| Proxmox VE guest (QEMU, LXC) | API status | `status/shutdown` with `forceStop=0`, UPID polling | `status/start` | Tested against a fake PVE API. Hardware verification required (PVE 8.x/9.x) |
| Proxmox VE node | API | `nodes/{node}/status` `shutdown`, after guest, lock, HA and quorum checks | BMC / WoL | Tested against fake. Hardware verification required |
| Redfish (iLO 5/6, iDRAC 9, Supermicro X11+) | `PowerState` | `GracefulShutdown`, only if advertised | `On` | Tested against fake BMC. Hardware verification required |
| HPE iLO 4 (Gen9) | Redfish `PowerState` | Often **not advertised**. Then shutdown is reported unsupported, and the optional short power-button press needs your explicit opt-in | `On` | Tested against an iLO 4-shaped fake. Hardware verification required |
| IPMI (LANPlus via `ipmitool`) | `chassis power status` | `chassis power soft` | `chassis power on` | Tested against a fake `ipmitool`. Hardware verification required |
| PiKVM ATX | `/api/atx` LEDs (not proof of a clean OS shutdown) | Short press, only if you opt in | Short press | Tested against fake. DIY V2 boards without ATX wiring show "unavailable" |
| Wake-on-LAN (direct or agent relay) | — | — | Magic packet to a private broadcast address | Packet format tested. Hardware verification required |
| RackPilot agent | Signed heartbeat | Two-phase prepare/accept, inhibitors | — (use WoL/BMC) | Tested end to end in-process |
| TrueNAS SCALE | `system/info` | `system/shutdown`, blocked while backup, scrub or replication jobs run | BMC / WoL | Tested against fake (version-gated). Hardware verification required |
| Kemp LoadMaster | Read-only API test | **Guided manual step** (no documented API shutdown confirmed), verified by Proxmox guest state | Proxmox | Tested |
| TCP/HTTP(S) probe | Reachability only, **never** proof of off | — | — | Tested |
| NUT outlet (`outlet.N.load.off/on`) | `outlet.N.status` | Outlet cut only with trusted off evidence for every load, commissioned, and not feeding the control plane | Outlet on | Tested against fake NUT. Hardware verification required |
| Synology, QNAP, other NAS and appliances | Probe | Manual | Manual | No vendor API integrated. Use an agent if the OS allows it, or a manual step |
| SNMP PDUs and vendor HTTP PDUs | — | — | — | Unsupported: no verified PDU was available. Use a NUT-supported PDU driver (for example `snmp-ups`) and its outlet commands |
| TP-Link Tapo P100/P105/P110/P110M/P115 | Local KLAP; TPAP fallback via `insomniacslk/tapo` | Tapo account email and password | relay on/off, power and energy (P110/P110M/P115) | Tested against an in-process KLAP fake. Check the plug's rating (10 A in AU) covers the strip's load. See [Smart plugs](SMART-PLUGS.md) |
| Shelly Gen2+ plugs and relays | Local JSON-RPC, optional SHA-256 digest | Device password | switch per channel, power, energy | Tested against an in-process fake |
| Other smart plugs | — | — | — | Not supported. Kasa, Tuya and cloud-only plugs have no supported local API here |

## UPS and NUT

- Any UPS supported by NUT 2.7.4+ through `upsd` (protocol per RFC 9271). Tested against `nut.FakeServer`, including STARTTLS with pinning, reconnects, `OL`/`OB`/`LB`/`FSD`/`CHRG`/`DISCHRG`/`RB`/`BYPASS`/`OVER` combinations, and missing values.
- Managed local NUT through `rackpilot-nut-helper`: renders `nut.conf`, `ups.conf`, `upsd.conf`, `upsd.users` and `upsmon.conf` for a dedicated install. Tested with a fake service manager. Hardware verification required.
- Megatec/Q1-protocol UPSs, including many PowerShield and generic units (`blazer_usb`, `nutdrv_qx`): RackPilot reads whatever commands and variables the driver advertises. Return-delay behaviour after FSD is **driver and model specific**. Test it during a maintenance window.

## Notifications

| Channel | Status |
|---|---|
| ntfy (self-hosted or ntfy.sh), with action buttons | Tested against a pinned TLS `httptest` server (token auth, pin mismatch, single-use action tokens). Action buttons depend on the client app (Android and iOS ntfy apps support `http` actions; web push may not) |
| Generic webhook with HMAC signature (`X-Signature-256`) | Tested |
| SMTP (implicit TLS on port 465, optional AUTH PLAIN) | Tested against a fake TLS SMTP server. STARTTLS on port 587 is not supported |
| Gotify, Telegram, Discord | Unsupported in this release. Use a webhook bridge |
