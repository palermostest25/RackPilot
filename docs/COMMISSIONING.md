# Commissioning checklist

RackPilot ships **disarmed**. This checklist takes you from a fresh install to armed schedules and outage protection, one verified step at a time. Do the steps in order. Tick each one only after you have **seen** it work. Do not tick on the strength of a successful API call alone.

You need local or out-of-band access (keyboard and monitor, BMC, or PiKVM) to every machine you test, and a maintenance window in which machines may go down.

## 0. Before you install

- [ ] Back up the PiKVM SD card (or the controller host) and any config you might touch. Confirm you can physically reach the controller.
- [ ] Confirm the architecture (`uname -m`, `getconf LONG_BIT`), free RAM and disk, and that port 8787 is free (`ss -ltn`).
- [ ] Prepare the dedicated data drive or partition, mounted by UUID ([INSTALL-PIKVM.md](INSTALL-PIKVM.md) §2).

## 1. Controller

- [ ] Install from a checksummed release ([INSTALL-PIKVM.md](INSTALL-PIKVM.md), [INSTALL-LINUX.md](INSTALL-LINUX.md) or [INSTALL-DOCKER.md](INSTALL-DOCKER.md)).
- [ ] PiKVM: check KVM video, keyboard, mouse, ATX and virtual media still work.
- [ ] Reboot the controller. Confirm that the root filesystem is read-only again (`findmnt /`), that RackPilot started on its own (`systemctl status rackpilot`), and that its data is still there.
- [ ] Unmount the data drive in a maintenance window and confirm that RackPilot **refuses to start** instead of creating an empty database. Remount it and run `systemctl restart rackpilot`.
- [ ] Create the owner account with the setup token. Set up private access (Tailscale Serve or a private reverse proxy) and set the origin with `install.sh reconfigure --origin https://…`.
- [ ] **Settings → Backups**: download an encrypted backup. Store it and the passphrase off the controller. Note where `master.key` lives.

## 2. UPS telemetry (read-only)

- [ ] **UPS & outlets → Connect NUT**: add your existing `upsd` with a **read-only** account, or no account. List the UPS devices. If you have a private discovery bundle, import it and review the preview.
- [ ] Compare the values with `upsc <ups>@<host>` on the NUT host: status, charge, runtime and load. A value missing in NUT must show as "unavailable" in RackPilot, never 0.
- [ ] Confirm the NUT source stays online through the night: it must not be a machine your schedules shut down. Tick **"I verified this NUT source stays online…"** only when that is true. Check that the Overview has no `nut_source_on_shutdown_host` warning.
- [ ] Confirm native NUT protection still works by itself: `upsmon` is running on every host that should protect itself, and `upsc` shows the driver connected. RackPilot does not replace it.

### Moving the UPS USB cable (optional, separate maintenance window)

- [ ] Write down the current NUT roles (primary/secondary) on every host, and how to revert.
- [ ] Stop the old driver **before** you start a new one. Never run two drivers against one device.
- [ ] On the new primary, configure the driver through **UPS & outlets → Local NUT** (helper) or by hand. Check `upsc`. Then switch the other hosts to `secondary` against the new primary.
- [ ] Confirm every secondary sees the UPS and that native shutdown thresholds are unchanged.

## 3. Systems, one at a time

For each machine:

- [ ] Add it (**Systems → Add system**) with the right platform, power domain, outlets and dependencies. Use an agent (**Agents**), the Proxmox API, a BMC, or TrueNAS, as appropriate.
- [ ] **Test connection**: identity, version and capabilities match the machine. Nothing is switched by this test.
- [ ] Look at the observation: the state is correct, and the evidence source is trusted (hypervisor or BMC) where you expect it to be.
- [ ] In a maintenance window with local access: select only this system and run **Preview plan**, then **Run dry test**. Then do a real graceful shutdown. Watch it in **Activity**. Confirm **with your own eyes** (console, BMC or power meter) that it is off.
- [ ] Start it again with the method you chose (BMC On, WoL or Proxmox start). See **Systems → system → Startup guidance** for Wake-on-LAN and BIOS settings. Confirm the readiness checks pass.
- [ ] Only now tick **Commissioned** on the methods you tested.

### Proxmox specifics

- [ ] Use a least-privilege API token ([PROXMOX.md](PROXMOX.md)), not `root@pam`.
- [ ] For every guest, confirm that ACPI shutdown works (`qm shutdown <vmid>` from the console in a maintenance window), or enable and verify the QEMU guest agent (`qm agent <vmid> ping`).
- [ ] Windows guests: install the VirtIO guest agent and check the power-button policy. Check for pending updates.
- [ ] Appliances (Kemp and similar): follow the guided manual shutdown. Confirm the Proxmox guest state turns `stopped`.
- [ ] Simulate a stuck guest **in the demo**, not in production. Confirm you understand that a blocked guest keeps its host and outlet powered.

## 4. Domains, outlets and protection

- [ ] Mark the controller, its switch/router and the NUT source as **Always on** and **Control plane**.
- [ ] Map every system to its power domain and physical outlets. Clear every `self_cut`, `multi_feed`, `no_control_plane` and cycle warning on the Overview, or understand why each one remains.
- [ ] Outlet switching stays **off** unless your UPS or PDU has independently switched outlets, documented for your exact model. Test an outlet with **no load attached** first. Then tick **Commissioned** and, separately, **Cut enabled**.

## 5. Notifications and phone

- [ ] **Notifications → Add channel**: ntfy (with an access token), webhook (with an HMAC key), or SMTP on port 465. Press **Send test**.
- [ ] From your phone, over your VPN or LAN, open the controller link and sign in. Confirm action buttons (Skip tonight, Delay 2 hours) work on a **dry-run** schedule.

## 6. Schedule: monitor first

- [ ] **Schedules → New schedule**: a paired shutdown and startup, with a 30-minute warning. Review the energy savings preview.
- [ ] Leave automation **disarmed**. Let one scheduled occurrence pass in monitor mode. In **Activity**, check the plan RackPilot would have run: order, skipped systems and reasons.
- [ ] **Arm**: on the schedule, tick **Arm live actions when master switch is enabled** and type `ARM`. Then turn on **Settings → Automation master switch** and type `ARM` again. Both are needed. Be present for the first armed run, with local access, and check every system comes back in the morning.

## 7. Outage policy: last

- [ ] Measure your real worst-case shutdown time (from the armed run's Activity timeline). Set **Expected shutdown** to that time plus a margin.
- [ ] **UPS & outlets → power domain → Simulate outage**. Read the timeline: when the shutdown starts, how much runtime is left, and when recovery begins.
- [ ] Decide on policy ownership: coexist (recommended) or native only. Confirm the native `upsmon` thresholds give RackPilot time to finish first.
- [ ] Arm the domain only after the simulation and a successful armed schedule run.
- [ ] A **real** outage test needs its own plan: a maintenance window, fresh backups, local access, someone at the rack, and a way to restore power at once. Do not just pull the plug.

## 8. Afterwards

- [ ] Compare the Energy page with measured consumption and adjust the watts.
- [ ] Test a restore of the encrypted backup on a spare machine or VM.
- [ ] Record device-specific quirks, for example a BMC without `GracefulShutdown`, or a NIC that does not wake from S5. Keep the rollback commands ([INSTALL-PIKVM.md](INSTALL-PIKVM.md)) and out-of-band access at hand.
