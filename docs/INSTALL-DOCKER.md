# Install with Docker Compose

The container image is `ghcr.io/palermostest25/rackpilot:<version>` (linux/amd64 and linux/arm64). It runs as UID 8787 with a read-only root filesystem, no capabilities and no Docker socket. It does not need `privileged`. The Compose file is short and works with Arcane and other Compose managers.

Native systemd is still recommended on a PiKVM. Docker on PiKVM OS is not supported by PiKVM.

## Quick start

`compose.sh` ships in each release and creates a fresh project directory with `compose.yaml` and an initialised `data/` folder:

```bash
mkdir rackpilot && cd rackpilot
v=v0.1.0
curl -fLO https://github.com/palermostest25/RackPilot/releases/download/$v/compose.sh
curl -fLO https://github.com/palermostest25/RackPilot/releases/download/$v/SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS && less compose.sh
sudo bash compose.sh --image ghcr.io/palermostest25/rackpilot:$v
sudo docker compose up -d
sudo cat data/setup-token
```

Open `http://127.0.0.1:8787`, enter the setup token and create the owner account.

| `compose.sh` option | Meaning |
|---|---|
| `--image IMAGE:TAG` | Required. Pin a version tag or `@sha256:` digest. The digest is in each release's notes. |
| `--bind 192.168.10.5 --port 8787` | Publish on one trusted host interface (default `127.0.0.1:8787`) |
| `--origin https://rackpilot.example.lan` | Browser origin behind your TLS reverse proxy. Required with a non-loopback bind. |
| `--usb` | Adds `host.docker.internal` so the container can read a NUT server running on the Docker host |

The generated file looks like this. There are no secrets in it, and no healthcheck is added (use `curl http://127.0.0.1:8787/readyz` if you want one):

```yaml
services:
  rackpilot:
    image: "ghcr.io/palermostest25/rackpilot:v0.1.0"
    user: "8787:8787"
    command: ["-listen","0.0.0.0:8787","-origin","http://127.0.0.1:8787","-data","/data","-artifacts","/opt/rackpilot/agents"]
    restart: unless-stopped
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    mem_limit: 256m
    pids_limit: 128
    logging:
      options: {max-size: "5m", max-file: "2"}
    tmpfs: ["/tmp:rw,nosuid,nodev,noexec,size=16m"]
    ports: ["127.0.0.1:8787:8787"]
    volumes:
      - type: bind
        source: ./data
        target: /data
        bind: {create_host_path: false}
```

`create_host_path: false` makes Docker refuse to start if `./data` is missing, so the container never starts against an empty directory by accident.

## Upgrades

1. In RackPilot, download an encrypted backup (Settings → Backups).
2. Change the image tag in `compose.yaml` to the new version.
3. Run `docker compose pull && docker compose up -d`, then `curl -fsS http://127.0.0.1:8787/readyz`.

Each release is also tagged `latest`. Pin a version tag in `compose.yaml`, though: an image updater (Watchtower, Arcane's auto-update) that follows `latest` would apply schema migrations without a backup first. RackPilot never updates itself.

To roll back, put the previous tag back. If the new version migrated the database, restore the pre-upgrade backup ([BACKUPS.md](BACKUPS.md)). Downgrades across schema versions are refused, not silently attempted.

## USB UPS and Wake-on-LAN

- **USB UPS**: run NUT on the Docker host with your distribution's packages and udev rules. Use `--usb` and connect RackPilot to `host.docker.internal:3493`. Do not pass USB devices into the RackPilot container.
- **Wake-on-LAN**: broadcasts do not cross Docker's bridge network. Use an enrolled Linux agent on the target LAN as a WoL relay (Systems → method *Wake-on-LAN* → relay agent), or run RackPilot natively.

## Remove

```bash
docker compose down        # stops; ./data is kept
```

Delete `./data` only when you no longer need the database, credentials or history.
