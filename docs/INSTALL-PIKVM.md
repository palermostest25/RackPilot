# Install on a PiKVM (native, recommended)

RackPilot runs as one unprivileged systemd service next to KVMD. It does not modify KVMD, NUT, the USB gadget, video capture, ATX GPIO or virtual media. PiKVM OS keeps the root filesystem read-only on purpose. RackPilot keeps that: it writes only to a **dedicated, separately mounted data drive** (or, without one, to PiKVM's own persistent storage partition through `kvmd-pstrun`) and enters `rw` maintenance mode only while the installer runs.

> Nothing in this guide runs automatically. You run every command yourself, during a maintenance window, with physical or out-of-band access to the PiKVM.

## 1. Before you start

- Back up the PiKVM SD card (image it) and note how you would restore it.
- Make sure you can reach the PiKVM console if the network fails.
- Plan for a dedicated USB SSD or flash drive, or a spare partition, for RackPilot data. If you have neither, use PiKVM's persistent storage (PST) as described in [No spare drive: PST mode](#no-spare-drive-pst-mode). Never use the KVMD virtual-media (MSD) partition.

Check what you have (read-only):

```bash
uname -m; getconf LONG_BIT; cat /etc/os-release
findmnt /; lsblk -f; df -h; free -h
systemctl is-active kvmd; ss -ltn
```

Pick the bundle that matches the **userland**, not just the kernel:

| `uname -m` / `getconf LONG_BIT` | Bundle |
|---|---|
| `aarch64` / 64 | `rackpilot-linux-arm64.tar.gz` |
| `armv7l` / 32, or `aarch64` / 32 | `rackpilot-linux-armv7.tar.gz` |

Many PiKVM OS images use a 32-bit (armv7) userland. The installer refuses a bundle that does not match. The armv7 build's test suite runs under QEMU user emulation in CI. It has not been run on real PiKVM hardware, so treat your first install as commissioning.

## 2. Prepare the data drive (one time)

These commands **erase the selected device**. Check the device name with `lsblk -f` first. The example uses `/dev/sda1`.

```bash
rw
mkfs.ext4 -L rackpilot /dev/sda1          # erases /dev/sda1
mkdir -p /mnt/rackpilot
uuid=$(blkid -s UUID -o value /dev/sda1)
echo "UUID=$uuid /mnt/rackpilot ext4 defaults,noatime,nofail 0 2" >> /etc/fstab
mount /mnt/rackpilot && findmnt /mnt/rackpilot
ro
```

`nofail` lets the PiKVM boot normally when the drive is missing. Do not add a short `x-systemd.device-timeout`: a USB SSD can take more than 10 s to appear, and systemd does not retry the mount after the timeout. `nofail` already stops the boot from waiting on it. RackPilot then refuses to start (it fails closed) instead of creating an empty database on the SD card.

### No spare drive: PST mode

PiKVM OS has a small persistent-storage partition (PST, about 256 MB, mounted read-only at `/var/lib/kvmd/pst`). KVMD's `kvmd-pst` service makes it writable only while a program holds a session open through `kvmd-pstrun`, and makes it read-only again when the last session ends. RackPilot's database is small (a few MB), so PST is enough.

Skip step 2 and install with `--pst` instead of `--data` in step 4:

```bash
sudo ./install.sh install --pst
```

In PST mode:

- Data lives in `/var/lib/kvmd/pst/data/rackpilot`.
- The service runs RackPilot under `kvmd-pstrun`. PST stays writable while RackPilot runs and goes back to read-only when it stops.
- If `kvmd-pst` restarts (for example during `pikvm-update`), the session ends and RackPilot stops cleanly. The unit uses `Restart=always`, so it comes back a few seconds later.
- It still fails closed: if PST is missing or cannot be made writable, RackPilot does not start and does not create a new database.
- Upgrade, rollback, reconfigure and uninstall work the same way. The installer remembers PST mode.

PST lives on the SD card, so a dedicated USB drive is still the better choice for heavy use. RackPilot's idle write rate is close to zero.

## 3. Download and verify

On the PiKVM (or another machine, then copy the files across):

```bash
cd /tmp
v=v0.1.0   # the release you are installing
arch=$(case "$(uname -m)/$(getconf LONG_BIT)" in x86_64/64) echo amd64;; aarch64/64) echo arm64;; *) echo armv7;; esac)
curl -fLO https://github.com/palermostest25/RackPilot/releases/download/$v/rackpilot-linux-$arch.tar.gz
curl -fLO https://github.com/palermostest25/RackPilot/releases/download/$v/SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
mkdir rackpilot && tar -C rackpilot -xzf rackpilot-linux-$arch.tar.gz && cd rackpilot
less install.sh     # review before running as root
```

## 4. Preflight and install

```bash
sudo ./install.sh preflight
sudo ./install.sh install --pikvm --data /mnt/rackpilot
```

The installer:

1. Verifies `SHA256SUMS` inside the bundle, the architecture and runs `rackpilot -self-test`.
2. Checks that `/mnt/rackpilot` is a mounted, writable local filesystem identified by UUID, and empty.
3. Switches root to `rw` only for its own changes. It returns root to `ro` on exit, including on failure, and reports loudly if that fails. If root was already writable, it leaves it that way.
4. Creates the `rackpilot` system user, installs to `/opt/rackpilot`, initialises the data directory with a marker file, and writes `rackpilot.service` with `RequiresMountsFor=/mnt/rackpilot`, a UUID mount check, sandboxing (`ProtectSystem=strict`, no capabilities, `MemoryMax=256M`), `Restart=on-failure` and start at boot.
5. Asks you to type `install` before changing anything.

By default the service listens on `127.0.0.1:8787` only. Ports 80/443 (KVMD) and SSH are not touched.

## 5. Open the UI securely

Pick one of these:

- **SSH tunnel** (no extra software): `ssh -L 8787:127.0.0.1:8787 root@<pikvm>` then open `http://127.0.0.1:8787`.
- **Tailscale** (if you already use it on the PiKVM, see the PiKVM docs). Publish the loopback port inside your tailnet:

  ```bash
  tailscale serve --bg --https=8443 http://127.0.0.1:8787
  ```

  Then tell RackPilot to accept that browser origin (data and accounts are kept):

  ```bash
  sudo ./install.sh reconfigure --origin https://<pikvm>.<tailnet>.ts.net:8443
  ```

- **Direct HTTPS on the LAN** with a self-signed certificate, the same way PiKVM serves its own UI. The installer generates a certificate for the listen address (kept in `/opt/rackpilot/tls`, valid for 10 years) and RackPilot serves HTTPS itself:

  ```bash
  sudo ./install.sh install --pst --tls --listen <pikvm-lan-ip>:8787        # new install
  sudo ./install.sh reconfigure --tls --listen <pikvm-lan-ip>:8787          # existing install
  ```

  Open `https://<pikvm-lan-ip>:8787` and accept the certificate once. Check it against the fingerprint from `openssl x509 -in /opt/rackpilot/tls/cert.pem -noout -fingerprint -sha256`. Use the IP address, not a hostname: RackPilot accepts exactly one browser origin.
- **Private reverse proxy** on another host with a trusted certificate, forwarding to the PiKVM. Run `sudo ./install.sh reconfigure --listen <pikvm-lan-ip>:8787 --origin https://rackpilot.example.lan`.

Do not expose RackPilot to the internet.

## 6. First run

```bash
sudo cat /mnt/rackpilot/setup-token
```

Open the UI, enter the setup token and create the owner account. Continue with [ONBOARDING.md](ONBOARDING.md). Everything starts in **Monitor mode**. Nothing is armed.

## Upgrade, rollback, uninstall

Download and verify the new release as in step 3, then from its directory:

```bash
sudo ./install.sh upgrade      # stops only RackPilot, cold-snapshots data, swaps binaries, checks /readyz
sudo ./install.sh rollback     # restores the pre-upgrade binaries and data snapshot
sudo ./uninstall.sh            # removes service and program, keeps /mnt/rackpilot and a metadata copy
```

An upgrade that fails its readiness check rolls back automatically. After any rollback, review pending jobs before rearming.

From v0.4.3 the installer also sets up `rackpilot-update.path`. RackPilot then updates itself: **Settings → Diagnostics → Update now**, or automatically once a day when no job is active (**Install updates automatically**, on by default). The root updater downloads the release from GitHub, checks `SHA256SUMS` and runs the same `install.sh upgrade`. A release that fails to install is not retried automatically.

## Recovery

| Symptom | Action |
|---|---|
| Service failed after boot | `systemctl status rackpilot; journalctl -u rackpilot -b`. Usually the data drive is missing. Reconnect it, `mount /mnt/rackpilot`, `systemctl restart rackpilot`. |
| Root stayed `rw` after an interrupted install | Run `ro`. The installer prints an `URGENT` message in this case. |
| Lost owner password | Restore from an encrypted backup ([BACKUPS.md](BACKUPS.md)). There is no back door. |
| Want to remove everything | `sudo ./uninstall.sh`, then during `rw` remove the fstab line and `/opt/rackpilot-retained-*`. Wipe the data drive only when you no longer need it. |

## What to verify on the real PiKVM

The installer and read-only-root handling were tested in a disposable Debian 13 VM (see [TESTING.md](TESTING.md)), not on a PiKVM. After installing, confirm that KVM video, keyboard, mouse, ATX and virtual media still respond. Reboot, then check that root is read-only (`findmnt /`) and RackPilot starts with its data intact. See [COMMISSIONING.md](COMMISSIONING.md).
