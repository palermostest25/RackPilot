#!/bin/bash
# shellcheck disable=SC2015 # pass/failt only echo, so "A && pass || failt" is a safe if/else.
# Runs inside the disposable Debian VM only.
set -u
pass() { echo "VMPASS $*"; }
failt() { echo "VMFAIL $*"; }
step=${1:?}
case $step in
prep)
  command -v curl >/dev/null && pass curl-present || failt curl-missing
  mkfs.ext4 -q -F -L rpdata /dev/vdb && mkdir -p /mnt/rackpilot && mount /dev/vdb /mnt/rackpilot && pass data-mounted
  uuid=$(blkid -s UUID -o value /dev/vdb)
  echo "UUID=$uuid /mnt/rackpilot ext4 defaults,noatime,nofail 0 2" >>/etc/fstab
  # PiKVM-like: journald volatile so the root can be read-only.
  mkdir -p /etc/systemd/journald.conf.d && printf '[Journal]\nStorage=volatile\n' >/etc/systemd/journald.conf.d/volatile.conf
  systemctl restart systemd-journald && pass journald-volatile
  # Root read-only at boot, like PiKVM's fstab.
  awk '$2=="/" {n=split($4,o,","); s="ro"; for(i=1;i<=n;i++) if(o[i]!="rw" && o[i]!="ro" && o[i]!="x-systemd.growfs") s=s","o[i]; $4=s} {print}' /etc/fstab >/etc/fstab.new && mv /etc/fstab.new /etc/fstab
  awk '$2=="/"{print "VMINFO fstab-root " $0}' /etc/fstab
  ;;
install)
  # The VM booted with a read-only root from fstab, as a PiKVM does.
  findmnt -nr -M / -O ro >/dev/null && pass root-ro-before-install || failt root-not-ro-at-boot
  cp -r /share/v1 /root/v1 2>/dev/null || { mount -o remount,rw / && cp -r /share/v1 /root/v1; mount -o remount,ro /; }
  cd /root/v1 || exit 1
  ./install.sh preflight >/dev/null 2>&1 && pass preflight
  ./install.sh install --pikvm --data /mnt/rackpilot --yes >/tmp/install.log 2>&1; rc=$?
  sed 's/^/VMINFO inst: /' /tmp/install.log | tail -25
  [ $rc = 0 ] && pass install || failt "install-exit-$rc"
  findmnt -nr -M / -O ro >/dev/null && pass root-restored-ro || failt root-left-rw
  systemctl is-enabled -q rackpilot && systemctl is-active -q rackpilot && pass service-active || { failt service-inactive; journalctl -u rackpilot --no-pager -n 15 | sed 's/^/VMINFO svc: /'; }
  curl -fsS http://127.0.0.1:8787/readyz && echo && pass readyz
  test -s /mnt/rackpilot/setup-token && [ "$(stat -c %a /mnt/rackpilot/setup-token)" = 600 ] && pass setup-token-0600
  [ "$(stat -c %U /mnt/rackpilot/rackpilot.db)" = rackpilot ] && pass db-owned-by-service-user
  [ "$(ps -o user= -p "$(systemctl show -p MainPID --value rackpilot)")" = rackpilot ] && pass runs-unprivileged
  curl -fsS -o /dev/null http://127.0.0.1:8787/ && pass ui-served
  ;;
after-reboot)
  findmnt -nr -M / -O ro >/dev/null && pass root-ro-after-reboot
  for _ in $(seq 1 60); do systemctl is-active -q rackpilot && break; sleep 2; done
  systemctl is-active rackpilot && pass started-at-boot
  for _ in $(seq 1 30); do curl -fsS http://127.0.0.1:8787/readyz >/dev/null 2>&1 && break; sleep 2; done
  curl -fsS http://127.0.0.1:8787/readyz && echo && pass readyz-after-reboot
  /opt/rackpilot/current/rackpilot -version
  ;;
crash)
  pid=$(systemctl show -p MainPID --value rackpilot); kill -9 "$pid"; sleep 15
  systemctl is-active rackpilot && [ "$(systemctl show -p MainPID --value rackpilot)" != "$pid" ] && pass restarted-after-crash
  ;;
missing-mount)
  # Simulate an absent drive: mask the mount unit (runtime only) so systemd
  # cannot remount it, then unmount.
  systemctl stop rackpilot; systemctl mask --runtime mnt-rackpilot.mount >/dev/null 2>&1; umount /mnt/rackpilot
  findmnt -M /mnt/rackpilot >/dev/null && failt still-mounted || pass drive-absent
  systemctl start rackpilot 2>/dev/null; sleep 5
  systemctl is-active -q rackpilot && failt started-without-data-mount || pass refused-without-data-mount
  [ -e /mnt/rackpilot/rackpilot.db ] && failt created-db-on-root || pass no-db-created-on-root
  # The application's own guard, independent of systemd.
  out=$(runuser -u rackpilot -- /opt/rackpilot/current/rackpilot -data /mnt/rackpilot -require-mount -listen 127.0.0.1:8791 2>&1); rc=$?
  [ $rc != 0 ] && pass "app-refuses-unmounted-dir" || failt app-started-unmounted
  echo "VMINFO app: $(echo "$out" | tail -1)"
  [ -e /mnt/rackpilot/rackpilot.db ] && failt app-created-db || pass app-created-no-db
  systemctl unmask --runtime mnt-rackpilot.mount >/dev/null 2>&1; systemctl daemon-reload; systemctl start mnt-rackpilot.mount
  systemctl reset-failed rackpilot; systemctl start rackpilot; sleep 3
  systemctl is-active rackpilot && pass recovered-after-remount
  echo "VMINFO mounts: $(findmnt -nr -M /mnt/rackpilot -o SOURCE,UUID | tr '\n' ' ')"
  ;;
upgrade)
  # Like a PiKVM: download into tmpfs, the root stays read-only.
  cp -r /share/v2 /tmp/v2 && cd /tmp/v2 || failt copy-v2
  ./install.sh upgrade --yes >/tmp/upgrade.log 2>&1 && pass upgrade || { failt upgrade; sed 's/^/VMINFO upg: /' /tmp/upgrade.log | tail -15; }
  /opt/rackpilot/current/rackpilot -version | grep -q vm2 && pass new-version-active
  findmnt -nr -M / -O ro >/dev/null && pass root-ro-after-upgrade
  cd /root/v1 && { ./install.sh rollback --yes >/tmp/rollback.log 2>&1 && pass rollback || { failt rollback; sed 's/^/VMINFO rb: /' /tmp/rollback.log | tail -15; }; }
  /opt/rackpilot/current/rackpilot -version | grep -q 'vm$' && pass old-version-active
  curl -fsS http://127.0.0.1:8787/readyz >/dev/null && pass readyz-after-rollback
  ./install.sh reconfigure --listen 127.0.0.1:8899 --yes && curl -fsS http://127.0.0.1:8899/readyz >/dev/null && pass reconfigure-listener
  grep -q -- '-listen 127.0.0.1:8899 -origin http://127.0.0.1:8899' /etc/systemd/system/rackpilot.service && pass unit-rewritten
  ./install.sh reconfigure --listen 127.0.0.1:8787 --yes && curl -fsS http://127.0.0.1:8787/readyz >/dev/null && pass reconfigure-back
  ./install.sh reconfigure --origin http://evil.example --yes 2>/dev/null && failt accepted-plain-http-origin || pass rejected-plain-http-origin
  ;;
uninstall)
  cd /root/v1 && ./uninstall.sh --yes && pass uninstall
  systemctl cat rackpilot >/dev/null 2>&1 && failt unit-left || pass unit-removed
  test -s /mnt/rackpilot/rackpilot.db && pass data-retained
  ls -d /opt/rackpilot-retained-* >/dev/null && pass metadata-retained
  findmnt -nr -M / -O ro >/dev/null && pass root-ro-after-uninstall
  ;;
esac
echo "VMSTEP-DONE $step"
