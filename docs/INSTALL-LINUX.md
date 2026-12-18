# Install on Linux (native systemd)

Use this guide for an always-on Linux host: Debian 12/13, Ubuntu 22.04/24.04, Arch Linux ARM, Raspberry Pi OS or similar. It must use systemd. For a PiKVM, follow [INSTALL-PIKVM.md](INSTALL-PIKVM.md) instead.

Requirements: `x86_64`, `aarch64` or 32-bit `armv7`, systemd, `curl`, `tar`, `sha256sum`, `ss` (iproute2), `findmnt` (util-linux). For the IPMI method, also install `ipmitool` (`apt install ipmitool` or `pacman -S ipmitool`).

## 1. Download and verify

```bash
v=v0.1.0                                 # release to install
arch=$(case "$(uname -m)/$(getconf LONG_BIT)" in x86_64/64) echo amd64;; aarch64/64) echo arm64;; *) echo armv7;; esac)
cd "$(mktemp -d)"
curl -fLO https://github.com/palermostest25/RackPilot/releases/download/$v/rackpilot-linux-$arch.tar.gz
curl -fLO https://github.com/palermostest25/RackPilot/releases/download/$v/SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
mkdir rackpilot && tar -C rackpilot -xzf rackpilot-linux-$arch.tar.gz && cd rackpilot
less install.sh
```

## 2. Install

```bash
sudo ./install.sh preflight                       # read-only system report
sudo ./install.sh install                         # data in /var/lib/rackpilot, UI on 127.0.0.1:8787
```

Options:

| Option | Meaning |
|---|---|
| `--data /srv/rackpilot` | Data directory. It must be an empty directory on a local Linux filesystem (ext4, xfs, btrfs, f2fs, zfs). Do not use NFS/SMB. SQLite locking needs local storage. |
| `--listen 192.168.10.5:8787` | Bind address. Use a single trusted interface. `0.0.0.0` is refused. |
| `--origin https://rackpilot.example.lan` | The exact HTTPS origin your browser uses through a private reverse proxy. It is required when the listener is not loopback. |
| `--yes` | Skip the typed confirmation (for automation you run yourself) |

If the data directory is a dedicated mount, the installer records its filesystem UUID and the service refuses to start without it. That stops RackPilot from silently starting with an empty database.

The service runs as the unprivileged `rackpilot` user with systemd sandboxing. It starts at boot and restarts after crashes (`Restart=on-failure`, at most 5 restarts in 5 minutes).

## 3. Reach the UI

- On the host itself: `http://127.0.0.1:8787`.
- From your desktop: `ssh -L 8787:127.0.0.1:8787 user@host`, then open `http://127.0.0.1:8787`.
- From your phone or LAN: put a TLS reverse proxy (Caddy, nginx, Tailscale `serve`) in front and tell RackPilot the origin:

  ```bash
  sudo ./install.sh reconfigure --origin https://rackpilot.example.lan
  ```

  Example Caddy site on the same host:

  ```caddyfile
  rackpilot.example.lan {
      tls internal
      reverse_proxy 127.0.0.1:8787
  }
  ```

- Or let RackPilot serve HTTPS itself with a self-signed certificate for its LAN address (no proxy needed):

  ```bash
  sudo ./install.sh reconfigure --tls --listen 192.0.2.10:8787
  ```

  Then open `https://192.0.2.10:8787` and accept the certificate once (fingerprint: `openssl x509 -in /opt/rackpilot/tls/cert.pem -noout -fingerprint -sha256`).

Keep RackPilot on your LAN or VPN. Never publish it to the internet.

## 4. First run

```bash
sudo cat /var/lib/rackpilot/setup-token
```

Open the UI, enter the token and create the owner account. Then continue with [ONBOARDING.md](ONBOARDING.md).

## Upgrade, rollback, reconfigure, uninstall

Run these from a newly downloaded and verified release directory:

```bash
sudo ./install.sh upgrade                         # snapshot data, swap binaries, check /readyz, auto-rollback on failure
sudo ./install.sh rollback                        # back to the previous version and data snapshot
sudo ./install.sh reconfigure --listen IP:PORT --origin https://name
sudo ./uninstall.sh                               # removes service/program, keeps data and metadata
```

Logs: `journalctl -u rackpilot`. Status: `systemctl status rackpilot`. Readiness: `curl -fsS http://127.0.0.1:8787/readyz`.

## Optional: local NUT helper

If RackPilot should manage a **dedicated, newly installed** local NUT (for example after moving the UPS USB cable to this host), install your distribution's NUT packages first (`apt install nut` or `pacman -S nut`). Then, during a maintenance window, run the helper in the foreground:

```bash
sudo /opt/rackpilot/current/rackpilot-nut-helper
```

It refuses to touch existing unmanaged NUT files or running NUT services. It listens on `/run/rackpilot-nut.sock` (group `rackpilot`) and stops when you press Ctrl+C. The **UPS & outlets → Local driver setup** wizard then previews all five files, writes them atomically, restarts NUT and checks telemetry. If anything fails it rolls back. See [NUT.md](NUT.md).
