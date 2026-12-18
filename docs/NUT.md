# UPS and Network UPS Tools

RackPilot does not drive UPS hardware itself. **NUT stays authoritative** for USB/serial/SNMP drivers and for the last-line emergency shutdown (`upsmon`). RackPilot reads NUT over its network protocol (RFC 9271) and adds higher-level policy: debounce, staged graceful shutdown, recovery and schedule suppression.

## Read-only connection (recommended first)

**UPS & outlets → Connect NUT** needs only the `upsd` host and port. NUT serves `LIST UPS`, variables and command lists without credentials. RackPilot:

- uses one serialised connection per source with reconnect, backoff and jitter, and bounded line and list sizes
- supports STARTTLS. With a SHA-256 leaf pin it validates against the pin. Without one it uses the system CA store. It never falls back to plaintext once TLS is required.
- shows a missing value as `—`, never as zero, and keeps last-good values with their age when telemetry goes stale
- separates `ups.realpower` (reported W) from VA and from nominal-load estimates
- strips serial numbers, SNMP communities, driver parameters and anything that looks like a secret before storing variables

Status flags are decoded in combination (`OB LB`, `OL CHRG`, `FSD`, `RB`, `BYPASS`, `OVER`, `OFF`…). Stale telemetry is shown as stale. It is **not** treated as a power outage unless you opt in to the separate *stale is outage* failsafe.

## Where should the NUT primary live?

If the host that owns the UPS USB cable is shut down at night, every NUT client loses telemetry. Its own emergency shutdown also stops working. Choose one:

1. **Keep a verified NUT primary on an always-on host** (not one in your schedules).
2. **Move the USB cable to the controller** (PiKVM or another always-on Linux host), run the driver there as primary, and make the other hosts NUT *secondaries* (`MONITOR ups@controller 1 user pass secondary`). Do it in a maintenance window: stop the old driver before starting the new one. Never run two drivers against one device.
3. **Use a network/SNMP management card**, if your UPS supports one.

The warning list on **Overview** and **Systems** flags two cases:

- `nut_source_on_shutdown_host`: a NUT source's host name matches a system that a plan can shut down and that is not marked always-on or control plane.
- `nut_source_not_always_on`: a domain uses a source that you have not confirmed is on an always-on supply (the **"I verified this NUT source stays online through scheduled shutdowns"** checkbox on the source).

## NUT primary on a PiKVM (read-only root)

PiKVM OS keeps `/` read-only, so a few details differ from a normal Linux host. This is the tested layout for a Megatec/Voltronic USB UPS (`0665:5161`):

1. Install the packages in maintenance mode. If `pacman -S nut` fails with 404 errors or the package needs newer libraries than the PiKVM has, run `pikvm-update` first. Installing NUT alone over an older system would be a partial upgrade.
   ```bash
   rw
   pacman -S nut
   systemctl restart systemd-udevd   # udevd only learns the new "nut" group after a restart
   udevadm trigger --subsystem-match=usb --action=add
   ```
2. Keep NUT's sockets on tmpfs. `/var/lib/nut` is on the read-only root, so the driver cannot create its socket there:
   ```ini
   # /etc/nut/ups.conf
   statepath = /run/nut
   maxretry = 3
   [ups]
     driver = nutdrv_qx
     port = auto
     vendorid = 0665
     productid = 5161

   # /etc/nut/upsd.conf
   STATEPATH /run/nut
   LISTEN 0.0.0.0 3493
   ```
   Set `MODE=netserver` in `nut.conf`. Add one `upsmon secondary` user to `upsd.users` for the other hosts (mode 0640, group `nut`).
3. `systemctl enable --now nut-driver-enumerator.path nut-driver-enumerator.service nut-server.service nut.target`. Check with `upsc ups@localhost`. Then run `ro`. If `ro` reports "busy", wait for `archlinux-keyring-wkd-sync` to finish.
4. You do not need upsmon on the PiKVM. RackPilot orchestrates shutdowns, and the hosts' own upsmon (as secondaries) is the low-battery backstop. A PiKVM that shuts itself down would not power on again until its power is cycled.
5. In RackPilot, add the source as **`127.0.0.1`, port 3493**. RackPilot refuses its own LAN address as an integration target (SSRF protection) but accepts an explicit loopback NUT server.

`rackpilot-nut-helper` cannot write `/etc/nut` while the root is read-only, so configure NUT by hand on a PiKVM as shown above.

## Managed local NUT (optional)

For option 2, RackPilot can write NUT's five files for a **dedicated, otherwise unconfigured** local install. You don't edit files by hand:

1. Install your distribution's NUT packages (`apt install nut`, `pacman -S nut`). Do not configure them.
2. During a maintenance window, start the helper in the foreground as root: `sudo /opt/rackpilot/current/rackpilot-nut-helper`.
3. **UPS & outlets → Local driver setup**: choose the driver (for example `nutdrv_qx` for Megatec/Q1 USB units, `usbhid-ups` for HID devices), the port (`auto` or a `/dev/ttyUSB*`/`ttyACM*`/`ttyS*` device), vendor/product IDs, poll timings and optionally a private LAN listener for secondaries.
4. Review all five rendered files (`nut.conf`, `ups.conf`, `upsd.conf`, `upsd.users`, `upsmon.conf`). Passwords are shown as `<secret>`. Type `APPLY <name>` to write them.
5. The helper writes atomically (mode 0640, group `nut`), keeps a backup, restarts the NUT units, waits for healthy mains telemetry and checks `nut-monitor`. On any failure it restores the previous files.
6. Stop the helper with Ctrl+C when you are done.

The helper refuses to run if:

- `/etc/nut` contains files RackPilot did not write, or files that were edited by hand since (checked against a digest manifest)
- NUT services are already running unmanaged
- `/etc/nut` is group/world writable or contains symlinks
- the request would listen on `0.0.0.0`, use a public IP, rename a live driver, or use an arbitrary `SHUTDOWNCMD`

Only typed fields cross the helper socket (`/run/rackpilot-nut.sock`, mode 0660, group `rackpilot`). Paths, service names, commands and file contents never do.

## Instant commands

**UPS & outlets → Capabilities & diagnostics** lists the commands and writable variables the driver advertises. Each command has a risk class:

| Class | Examples | Handling |
|---|---|---|
| harmless | `beeper.*`, `test.panel.*`, `*.stop` | Confirmation |
| test | `test.battery.start*`, `calibrate.*` | Confirmation plus warning that a weak battery can drop the load |
| destructive | `load.off`, `load.on`, `outlet.N.load.*`, `shutdown.return`, `shutdown.stayoff`, `shutdown.reboot`, `bypass.*` | Typed confirmation, recent re-authentication, the list of affected loads, and the driver's return-delay semantics |
| unknown | anything else | Treated as destructive |

Commands need NUT credentials with `instcmds` permission. Store them in RackPilot only if you want to use these controls. RackPilot never sends `FSD`, and never fires a destructive command automatically except a **commissioned outlet cut** that you enabled explicitly in an armed plan.

Megatec/Q1 USB units (common on many PowerShield, Mecer and generic units) usually advertise `shutdown.return`, `shutdown.stayoff`, `load.off` and battery tests, but **not** independently switched outlets. Treat any outlet or bank control as unconfirmed until the manual says otherwise and you have tested it on an unloaded outlet. `ondelay`/`offdelay` units differ between drivers (see `man nutdrv_qx`).

## Outlets and feeds

**UPS & outlets → Add outlet** maps a physical feed (a NUT `outlet.N`, or *manual*) to the systems it powers, including dual-PSU systems with redundant feeds. Outlet cuts are off by default. A cut needs all of the following:

- the outlet is commissioned, switchable, mapped to a NUT source/UPS/index, and not always-on
- **trusted independent evidence** (hypervisor or BMC) that **every** load on that feed is off. An agent going silent is not enough.
- no protected system (controller, network, NUT source) on the feed

## Outage policy

See [POWER-RECOVERY.md](POWER-RECOVERY.md).
