# Disposable VM test for the native installer

Exercises `install.sh` end to end in a throwaway Debian 13 VM with **no network**, a separate data disk mounted by UUID, and a **read-only root set in fstab** (like PiKVM). The VM image runs with `snapshot=on`, so nothing persists. Run it on a development machine only, never on infrastructure you care about.

Steps: `prep` (format the data disk, volatile journald, read-only root) → reboot → `install --pikvm` → reboot → `after-reboot` → `crash` (kill -9) → `missing-mount` (absent drive must fail closed, both systemd and the app) → `upgrade` / `rollback` / `reconfigure` → `uninstall` (data kept).

```bash
cd packaging/vmtest
curl -fLO https://cloud.debian.org/images/cloud/trixie/latest/debian-13-nocloud-amd64.qcow2
truncate -s 512M disk
mkdir -p share/v1 share/v2 && cp vmtest.sh share/
(cd ../.. && VERSION=v0.1.0-rc.vm bash packaging/release.sh) && tar -C share/v1 -xzf ../../dist/rackpilot-linux-amd64.tar.gz
(cd ../.. && VERSION=v0.1.0-rc.vm2 bash packaging/release.sh) && tar -C share/v2 -xzf ../../dist/rackpilot-linux-amd64.tar.gz
python3 drive.py      # prints VMPASS/VMFAIL lines; full serial log in vmrun.log
```

Needs `qemu-system-x86_64` (TCG is fine, about 15 minutes; KVM is faster) and Python 3. The upgrade check expects the v1 version to end in `vm` and the v2 version to contain `vm2`.
