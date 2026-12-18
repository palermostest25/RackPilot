# RackPilot

RackPilot is a self-hosted controller for graceful rack power management. It reads UPS telemetry from Network UPS Tools (NUT), shuts down Proxmox guests, hosts and appliances in dependency order, starts them again on a schedule or when mains returns, and shows the energy you save. It is a single Go binary with an embedded web UI and SQLite storage. It is small enough to run beside the KVM service on a PiKVM.

![Overview with simulated sample data](docs/screenshots/overview.png)

*Screenshots come from the built-in demo and show **simulated sample data**, not real hardware.*

## Start here

Owners and admins land in **Simple**. Open **Add host** to connect a machine, then **Night routine** to choose the strip, shutdown and restore times, and optional UPS protection. Review the plan and save a practice schedule before arming. **Expert** opens the full inventory, integrations and settings. Switching views only changes navigation.

[Adding a host](docs/ONBOARDING.md#add-a-host) · [One strip and a nightly schedule](docs/SMART-PLUGS.md#simple-view)

For racks without switched outlets, use [IPMI and a local Arduino relay](docs/ONBOARDING.md#power-button-and-ipmi-without-a-smart-plug). The **Test run** menu can run a [live ten-minute shutdown test](docs/ONBOARDING.md#run-a-live-test) with automatic startup.

## What it does

- **UPS & NUT**: live status, history and capability lists from one or more `upsd` servers (RFC 9271, optional STARTTLS with certificate pinning). Destructive instant commands are classified and need explicit confirmation. An optional root helper manages a dedicated local NUT install through the web UI.
- **Outage policy**: a durable per-domain state machine (debounce, grace, charge/runtime thresholds, LB/FSD expedite, stale-telemetry handling, staged recovery). It coexists with NUT's own `upsmon` emergency shutdown and never replaces it.
- **Orchestration**: dependency DAG, graceful-only shutdown and startup plans, verification against independent evidence, and durable jobs that survive restarts without replaying ambiguous commands. Failed guests block their host and any shared outlet.
- **Smart plugs**: TP-Link Tapo (P100/P110/P110M/P115) and Shelly Gen2+ plugs as switched feeds. Cut the strip after a nightly or outage shutdown, and switch it back on so servers boot on AC return. See [Smart plugs](docs/SMART-PLUGS.md).
- **Integrations**: Proxmox VE API (guests, nodes, tasks, HA/quorum checks), Linux/Windows/macOS agents enrolled with one-time tokens, Redfish, IPMI (`ipmitool`, LANPlus), PiKVM ATX, Wake-on-LAN, TrueNAS SCALE, Kemp LoadMaster (guided manual step) and TCP/HTTPS readiness probes.
- **Schedules**: paired shutdown/startup times in local time with exceptions, skip/delay, missed-event handling and a 24-hour timeline.
- **Notifications**: ntfy (with action buttons), webhooks and SMTP, with single-use phone action links.
- **Energy**: flat or time-of-use tariffs, forecast and observed savings per system, group and site.
- **Safety defaults**: monitor mode on first start, explicit `ARM` confirmation, emergency stop, role-based access, encrypted secrets and backups.

| | |
|---|---|
| ![UPS screen](docs/screenshots/ups.png) | ![Schedules screen](docs/screenshots/schedules.png) |
| ![Systems screen](docs/screenshots/systems.png) | ![Phone layout](docs/screenshots/phone.png) |

## Try the demo

The demo is disposable and loopback-only, and it cannot reach real devices.

```bash
git clone https://github.com/palermostest25/RackPilot && cd RackPilot
make demo            # needs Go 1.27+ and Node 24; open http://127.0.0.1:8787
```

You can also use a release binary: `./rackpilot -demo` (loopback only, temporary state).

## Install

Download the bundle for your platform and `SHA256SUMS` from the [latest release](https://github.com/palermostest25/RackPilot/releases/latest), then:

```bash
v=v0.1.0
arch=$(case "$(uname -m)/$(getconf LONG_BIT)" in x86_64/64) echo amd64;; aarch64/64) echo arm64;; *) echo armv7;; esac)
curl -fLO https://github.com/palermostest25/RackPilot/releases/download/$v/rackpilot-linux-$arch.tar.gz
curl -fLO https://github.com/palermostest25/RackPilot/releases/download/$v/SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
mkdir rackpilot && tar -C rackpilot -xzf rackpilot-linux-$arch.tar.gz && cd rackpilot
sudo ./install.sh preflight      # read-only checks
sudo ./install.sh install        # PiKVM: add --pikvm --data /mnt/rackpilot
```

| Guide | When to use |
|---|---|
| [PiKVM (native, recommended)](docs/INSTALL-PIKVM.md) | Always-on controller on a PiKVM with a dedicated data drive |
| [Linux (native systemd)](docs/INSTALL-LINUX.md) | Debian, Ubuntu, Arch Linux ARM and similar (amd64, arm64, armv7) |
| [Docker Compose](docs/INSTALL-DOCKER.md) | Ordinary Linux Docker hosts, Arcane compatible |

Then follow [Onboarding](docs/ONBOARDING.md). Read [NUT](docs/NUT.md), [Proxmox](docs/PROXMOX.md) and [Power recovery](docs/POWER-RECOVERY.md) before you arm anything, and work through the [commissioning checklist](docs/COMMISSIONING.md).

## Supported platforms

| Component | Platforms |
|---|---|
| Controller | Linux amd64, arm64 and armv7 (native systemd); container image for amd64 and arm64. armv7 is tested under emulation only. |
| Agent | Linux amd64/arm64/armv7 (systemd), Windows amd64/arm64 (service), macOS amd64/arm64 (launchd) |
| Browsers | Current Chromium, Firefox and Safari, desktop and phone |

See [Compatibility](docs/COMPATIBILITY.md) for the verification status of each integration.

## Limitations

- Vendor integrations are implemented against documented protocols and tested with protocol fakes. They are **not verified on physical hardware** until you commission them. See [COMPATIBILITY.md](docs/COMPATIBILITY.md).
- RackPilot never force-stops guests, sends IPMI `off`/`cycle`, uses Redfish `ForceOff` or presses and holds a power button. When a graceful action fails, the plan stops and asks you.
- There is no Prometheus endpoint, OpenAPI document, TOTP or passkey support yet. Gotify, Telegram and Discord are not built in. The generic webhook sends RackPilot's own JSON format.
- Software cannot power on a controller that has lost power. Recovery after a full outage depends on BIOS/UPS auto-return settings. See [Power recovery](docs/POWER-RECOVERY.md).

## Documentation

[Onboarding](docs/ONBOARDING.md) · [Commissioning](docs/COMMISSIONING.md) · [NUT](docs/NUT.md) · [Proxmox](docs/PROXMOX.md) · [Power recovery](docs/POWER-RECOVERY.md) · [Smart plugs](docs/SMART-PLUGS.md) · [Security](docs/SECURITY.md) · [Backups](docs/BACKUPS.md) · [Compatibility](docs/COMPATIBILITY.md) · [Testing](docs/TESTING.md) · [Requirements](docs/REQUIREMENTS.md) · [Research](docs/RESEARCH.md) · [Contributing (AGENTS.md)](AGENTS.md) · [Commissioning](docs/COMMISSIONING.md) · [Compatibility](docs/COMPATIBILITY.md) · [Research & reuse](docs/RESEARCH.md) · [Requirements map](docs/REQUIREMENTS.md)

## License

Apache-2.0. See [LICENSE](LICENSE) and [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
