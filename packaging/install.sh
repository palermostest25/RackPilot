#!/usr/bin/env bash
# Run from a verified, unpacked RackPilot Linux release.
set -euo pipefail
umask 077
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
cd "$(dirname "$(realpath "$0")")"
base=/opt/rackpilot
unit=/etc/systemd/system/rackpilot.service
action=${1:-install}
if (($#)); then shift; fi
yes=false pikvm=false pst=false tls=''
pst_data=/var/lib/kvmd/pst/data/rackpilot
data=/var/lib/rackpilot
listen=127.0.0.1:8787
origin=''
uuid=''
want_listen='' want_origin=''
fail() { echo "RackPilot: $*" >&2; exit 1; }
while (($#)); do
  case $1 in
    --yes) yes=true ;;
    --pikvm) pikvm=true ;;
    --pst) pikvm=true pst=true data=$pst_data ;;
    --tls) tls=tls ;;
    --data) data=${2:?}; shift ;;
    --listen) listen=${2:?}; want_listen=$listen; shift ;;
    --origin) origin=${2:?}; want_origin=$origin; shift ;;
    *) fail "Unknown option $1" ;;
  esac
  shift
done
case $action in
  preflight)
    uname -m; cat /etc/os-release; findmnt /; lsblk -f; df -h; free -h
    if command -v lsusb >/dev/null; then lsusb -t; else echo 'lsusb unavailable. Inspect USB topology before moving devices.'; fi
    ss -ltn; systemctl --version
    systemctl is-active kvmd.service rackpilot.service || true
    if [[ -d $data ]]; then findmnt -T "$data"; fi
    exit ;;
  install|upgrade|rollback|uninstall|reconfigure) ;;
  *) fail 'Usage: ./install.sh preflight|install|upgrade|rollback|uninstall|reconfigure [--yes] [--pikvm] [--pst | --data PATH] [--listen IPv4:PORT] [--origin https://host] [--tls]' ;;
esac
((EUID == 0)) || fail 'Run as root.'
[[ -d /run/systemd/system ]] || fail 'systemd required.'
exec 9>/run/rackpilot-install.lock
flock -n 9 || fail 'Another installer is running.'
if [[ -e /etc/kvmd || -e /usr/bin/kvmd ]]; then pikvm=true; fi
check_listener() {
  [[ $listen =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}:[1-9][0-9]{3,4}$ ]] || fail 'Expected IPv4:PORT.'
  port=${listen##*:}
  ((port >= 1024 && port <= 65535)) || fail 'Use port 1024–65535.'
  [[ ${listen%:*} != 0.0.0.0 ]] || fail 'Specify a single trusted interface.'
  if [[ -n $tls ]]; then
    # RackPilot serves HTTPS itself with a self-signed certificate for this address.
    [[ -z $origin || $origin == "https://$listen" ]] || fail "With --tls the browser origin is https://$listen."
    origin=https://$listen
  elif [[ -z $origin && ${listen%:*} == 127.0.0.1 ]]; then
    origin=http://$listen
  elif [[ ! ( ${listen%:*} == 127.0.0.1 && $origin == "http://$listen" ) ]]; then
    [[ $origin =~ ^https://[a-zA-Z0-9.-]+(:[0-9]{1,5})?$ ]] || fail 'Set --origin to your private HTTPS proxy origin.'
  fi
}
if [[ $action == install ]]; then
  [[ ! -e $unit && ! -e $base ]] || fail 'Existing installation. Use upgrade or inspect retained files.'
  if $pikvm && ! $pst && [[ $data == /var/lib/rackpilot ]]; then
    if $yes; then fail 'Specify --data with a dedicated mounted volume.'; fi
    read -r -p 'Dedicated data mount path: ' data
  fi
  check_listener
  listeners=$(ss -H -ltn "sport = :$port")
  [[ -z $listeners ]] || fail "Port $port already in use."
else
  [[ -f $base/config && -f $unit ]] || fail 'No managed installation.'
  read -r data listen origin uuid stored_tls <"$base/config"
  if [[ $uuid == - ]]; then uuid=''; fi
  if [[ $stored_tls == tls && $action != reconfigure ]]; then tls=tls; fi
  if [[ -n $uuid ]]; then pikvm=true; fi
  if [[ $uuid == pst ]]; then pst=true; fi
  if [[ $action == reconfigure ]]; then
    old_port=${listen##*:}
    [[ -n $want_listen || -n $want_origin || ( -n $tls && $stored_tls != tls ) ]] || fail 'Pass --listen, --origin and/or --tls.'
    if [[ -n $tls && $stored_tls != tls && -z $want_listen ]]; then origin=''; fi
    if [[ $stored_tls == tls && -z $tls && -z $want_origin ]]; then tls=tls; fi
    if [[ -n $want_listen ]]; then
      listen=$want_listen
      if [[ -z $want_origin && ( $origin == http://127.0.0.1:* || -n $tls ) ]]; then origin=''; fi
    fi
    if [[ -n $want_origin ]]; then origin=$want_origin; fi
    check_listener
    if [[ $port != "$old_port" ]]; then
      listeners=$(ss -H -ltn "sport = :$port")
      [[ -z $listeners ]] || fail "Port $port already in use."
    fi
  fi
fi
[[ $data =~ ^/([a-zA-Z0-9_-]+/)+[a-zA-Z0-9_-]+$ && $(realpath -m "$data") == "$data" ]] || fail 'Use a dedicated absolute, non-symlink path such as /mnt/rackpilot.'
if $pst; then
  [[ $data == "$pst_data" ]] || fail "PST mode stores data at $pst_data."
else case $data in
  /etc/*|/proc/*|/sys/*|/dev/*|/run/*|/tmp/*|/usr/*|/home/*|/root/*|/opt/rackpilot*|/var/lib/kvmd*|/var/tmp/*) fail 'Unsafe data location.' ;;
esac; fi
if [[ $action != uninstall ]]; then
  if $pst; then
    # PiKVM persistent storage: KVMD keeps it read-only and kvmd-pst makes it
    # writable only while a kvmd-pstrun session holds it open.
    command -v kvmd-pstrun >/dev/null || fail 'PST mode needs kvmd-pstrun (PiKVM OS).'
    findmnt -nr -M /var/lib/kvmd/pst >/dev/null || fail 'PiKVM persistent storage is not mounted at /var/lib/kvmd/pst.'
    uuid=pst
  elif $pikvm; then
    # Stacked mounts of the same filesystem report one line each.
    mounted=$(findmnt -nr -M "$data" -o UUID | sort -u) || fail "Missing data mount: $data"
    [[ $mounted =~ ^[a-fA-F0-9-]+$ ]] || fail "Data mount $data must be exactly one filesystem with a UUID (found: ${mounted//$'\n'/, })."
    [[ -z $uuid || $mounted == "$uuid" ]] || fail "Data mount $data has UUID $mounted, expected $uuid."
    uuid=$mounted
  fi
  parent=$data
  while [[ ! -d $parent ]]; do parent=$(dirname "$parent"); done
  fs=$(findmnt -nr -T "$parent" -o FSTYPE)
  case $fs in ext[234]|xfs|btrfs|f2fs|zfs|bcachefs) ;; *) fail "Use a persistent local Linux filesystem, found $fs." ;; esac
  if ! $pst; then
    findmnt -nr -T "$parent" -O rw >/dev/null || { [[ $parent == / && $pikvm == false ]] || fail 'Data storage must be writable.'; }
  fi
  if [[ $action == install ]]; then
    if [[ -d $data ]]; then
      entries=$(find "$data" -mindepth 1 -maxdepth 1 ! -name lost+found -print -quit)
      [[ -z $entries ]] || fail 'Fresh install requires empty dedicated storage. Preserve existing state.'
    fi
  else
    sha256sum -c "$base/marker" || fail 'Missing or incorrect data marker.'
    [[ -s $data/rackpilot.db ]] || fail 'Database missing.'
  fi
  command -v curl >/dev/null || fail 'Install curl first.'
fi
if [[ $action == install || $action == upgrade ]]; then
  sha256sum --strict -c SHA256SUMS
  # The userland decides: a 64-bit kernel can run a 32-bit (armv7) OS.
  case $(uname -m)/$(getconf LONG_BIT) in
    x86_64/64) arch=amd64 ;;
    aarch64/64) arch=arm64 ;;
    aarch64/32 | armv7l/32 | armv8l/32) arch=armv7 ;;
    *) fail "Unsupported platform $(uname -m), $(getconf LONG_BIT)-bit userland." ;;
  esac
  [[ $(<ARCH) == "$arch" ]] || fail "This bundle is for $(<ARCH). Download rackpilot-linux-$arch.tar.gz."
  ./rackpilot -version
  ./rackpilot -self-test
fi
echo "$action RackPilot. Service rackpilot.service, program $base, data $data, listener $listen, browser $origin."
case $action in
  upgrade) echo 'Stops only RackPilot, snapshots data under /opt, replaces binaries and checks readiness. Keep automation disarmed.' ;;
  rollback) echo 'Restores pre-upgrade data and binaries. Later state is archived. Reconcile pending jobs manually.'
    [[ -s $base/previous && -s $base/backup.tar ]] || fail 'No rollback snapshot available.' ;;
  uninstall) echo 'Stops and removes the managed service and program. Retains data, account and cold backups.' ;;
  reconfigure) echo 'Rewrites only the service listener and browser origin, then restarts RackPilot.' ;;
esac
if ! $yes; then
  read -r -p "Type $action to proceed: " answer
  [[ $answer == "$action" ]] || exit 1
fi

# Runs a command with write access to the data storage.
pstw() {
  if $pst; then kvmd-pstrun -- "$@"; else "$@"; fi
}
root_ro() { findmnt -nr -M / -O ro >/dev/null; }
restore_ro=false
recover=none
switch_to() {
  ln -s "$1" "$base/next-$$"
  mv -Tf "$base/next-$$" "$base/current"
}
tls_dir=$base/tls
curl_tls=() origin_scheme=http
if [[ -n $tls ]]; then curl_tls=(--cacert "$tls_dir/cert.pem") origin_scheme=https; fi
# Self-signed certificate for the listen address, kept across upgrades and
# replaced only when the address changes.
make_cert() {
  local ip=${listen%:*} tmp
  if [[ -s $tls_dir/cert.pem ]] && openssl x509 -in "$tls_dir/cert.pem" -noout -checkip "$ip" | grep -q 'does match'; then return 0; fi
  command -v openssl >/dev/null || fail 'Install openssl for --tls.'
  install -d -m 0755 "$tls_dir"
  tmp=$(mktemp -d "$base/tls-new.XXXXXX")
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 3650 \
    -subj "/CN=RackPilot $(hostname)" -addext "subjectAltName=IP:$ip" \
    -addext 'extendedKeyUsage=serverAuth' -keyout "$tmp/key.pem" -out "$tmp/cert.pem" 2>/dev/null
  chown root:rackpilot "$tmp/key.pem"; chmod 0640 "$tmp/key.pem"; chmod 0644 "$tmp/cert.pem"
  mv -f "$tmp/key.pem" "$tls_dir/key.pem"; mv -f "$tmp/cert.pem" "$tls_dir/cert.pem"; rmdir "$tmp"
}
ready() {
  local tries
  for ((tries=0; tries<30; tries++)); do
    if systemctl is-active --quiet rackpilot.service && curl --noproxy '*' -fsS --max-time 2 "${curl_tls[@]}" "$origin_scheme://$listen/readyz" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  echo 'Readiness failed. Inspect journalctl -u rackpilot.service.' >&2
  return 1
}
start() {
  systemctl reset-failed rackpilot.service 2>/dev/null || true
  systemctl start rackpilot.service && ready
}
# The service account reads and restores its own files. Never unpack a
# service-controlled archive as root, even when doing offline recovery.
snapshot() {
  runuser -u rackpilot -- tar -C "$data" --exclude=./lost+found -cf - . >"$1"
}
restore() {
  local previous
  previous=$(<"$base/previous") || return 1
  [[ -x $previous/rackpilot ]] || return 1
  sha256sum -c "$base/backup.sha256" || return 1
  systemctl stop rackpilot.service || return 1
  snapshot "$base/failed-$(date +%s)-$$.tar" || return 1
  pstw runuser -u rackpilot -- find "$data" -mindepth 1 -maxdepth 1 ! -name lost+found -exec rm -rf -- {} + || return 1
  pstw runuser -u rackpilot -- tar -C "$data" -xf - <"$base/backup.tar" || return 1
  switch_to "$previous" || return 1
  start
}
cleanup() {
  local rc=$?
  trap - EXIT
  set +e
  case $recover in
    restart) start || echo 'Manual restart needed.' >&2 ;;
    rollback) echo 'Upgrade failed. Restoring previous version.' >&2
      if ! restore; then echo 'Rollback failed. Keep service stopped and check backups.' >&2; systemctl stop rackpilot.service; fi ;;
    fresh) systemctl disable --now rackpilot.service; echo 'Incomplete installation retained for diagnosis.' >&2 ;;
  esac
  if $restore_ro; then
    # PiKVM may still have transient writers just after service startup
    # (journald, kvmd, keyring sync). Keep trying for about two minutes.
    for delay in 0 2 4 8 15 30 60; do
      sleep "$delay"
      sync
      if command -v ro >/dev/null; then ro; else mount -o remount,ro /; fi
      root_ro && break
    done
    if ! root_ro; then
      echo 'URGENT: could not restore read-only root. Inspect open files and run ro.' >&2
      # Exit 3: the install itself succeeded; only the read-only root is pending.
      if ((rc == 0)); then rc=3; else rc=1; fi
    fi
  fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP
if root_ro; then
  $pikvm || fail 'Read-only root requires --pikvm and separate writable storage.'
  restore_ro=true
  if command -v rw >/dev/null; then rw; else mount -o remount,rw /; fi
  findmnt -nr -M / -O rw >/dev/null || fail 'Cannot enter maintenance mode.'
else
  echo 'Root already writable. Leaving mount policy unchanged.'
fi
write_unit() {
  mount_flag=''
  mount_check=''
  exec_prefix=''
  pst_deps=''
  pst_group=''
  restart=on-failure
  tls_flags=''
  # Mount-namespace hardening. Not used in PST mode: a private mount
  # namespace keeps its own read-only copy of PST and never sees kvmd-pst
  # remount it read-write. PiKVM's root is read-only there anyway.
  sandbox="PrivateTmp=true
PrivateDevices=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=$data
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true"
  if [[ -n $tls ]]; then tls_flags="-tls-cert $tls_dir/cert.pem -tls-key $tls_dir/key.pem "; fi
  if $pst; then
    # The session ends (and RackPilot stops cleanly) when kvmd-pst restarts,
    # for example during a PiKVM update, so restart even after a clean exit.
    exec_prefix="$(command -v kvmd-pstrun) -- "
    pst_deps=$'Wants=kvmd-pst.service\nAfter=kvmd-pst.service'
    # kvmd-pst only accepts sessions from members of its group.
    pst_group='SupplementaryGroups=kvmd-pst'
    restart=always
    sandbox=''
  elif [[ -n $uuid ]]; then
    mount_flag=-require-mount
    # "+" runs only this check outside the sandbox: PrivateDevices hides
    # /dev/disk/by-uuid, which findmnt needs to resolve UUID=.
    mount_check="ExecStartPre=+$(command -v findmnt) -n -M $data -S UUID=$uuid -O rw"
  fi
  cat >"$unit" <<UNIT
[Unit]
Description=RackPilot power controller
Wants=network-online.target
After=network-online.target
RequiresMountsFor=$data
$pst_deps
StartLimitIntervalSec=300
StartLimitBurst=5

[Service]
User=rackpilot
Group=rackpilot
$pst_group
UMask=0077
$mount_check
ExecStartPre=$(command -v sha256sum) -c $base/marker
ExecStart=$exec_prefix$base/current/rackpilot -data $data $mount_flag -listen $listen -origin $origin $tls_flags-artifacts $base/current/agents
Restart=$restart
RestartSec=10
RuntimeDirectory=rackpilot
$sandbox
NoNewPrivileges=true
RestrictSUIDSGID=true
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
CapabilityBoundingSet=
LimitCORE=0
MemoryMax=256M
TasksMax=128
Nice=5

[Install]
WantedBy=multi-user.target
UNIT
  chmod 0644 "$unit"
}
# Root updater: the unprivileged service only writes a release tag to its
# runtime directory; this path unit installs it with the upgrade below.
install_updater() {
  [[ -f update.sh ]] || return 0
  install -m 0755 update.sh "$base/update.sh"
  cat >/etc/systemd/system/rackpilot-update.service <<UNIT
[Unit]
Description=RackPilot updater
After=network-online.target

[Service]
Type=oneshot
ExecStart=$base/update.sh
TimeoutStartSec=20min
UNIT
  cat >/etc/systemd/system/rackpilot-update.path <<UNIT
[Unit]
Description=RackPilot update requests

[Path]
PathExists=/run/rackpilot/update-request

[Install]
WantedBy=multi-user.target
UNIT
  chmod 0644 /etc/systemd/system/rackpilot-update.service /etc/systemd/system/rackpilot-update.path
  systemctl daemon-reload
  systemctl enable rackpilot-update.path
  # Never restart the path unit from inside an update: that would start a
  # second updater while this one is still running.
  systemctl is-active --quiet rackpilot-update.path || systemctl start rackpilot-update.path
}
case $action in
  uninstall)
    systemctl disable --now rackpilot.service
    systemctl disable --now rackpilot-update.path 2>/dev/null || true
    rm -f /etc/systemd/system/rackpilot-update.path /etc/systemd/system/rackpilot-update.service
    rm "$unit"
    systemctl daemon-reload
    rm -rf "$base/releases" "$base/current"
    retained=/opt/rackpilot-retained-$(date +%s)-$$
    mv -T "$base" "$retained"
    echo "Retained metadata and backups at $retained, data at $data."
    exit ;;
  rollback)
    restore
    mv "$base/previous" "$base/previous.used"
    echo 'Rolled back. Review all jobs before rearming.'
    exit ;;
  reconfigure)
    cp "$unit" "$base/unit.previous"
    cp "$base/config" "$base/config.previous"
    write_unit
    if [[ -n $tls ]]; then make_cert; fi
    echo "$data $listen $origin ${uuid:--} $tls" >"$base/config"
    systemctl daemon-reload
    if ! systemctl restart rackpilot.service || ! ready; then
      echo 'New listener failed. Restoring previous unit.' >&2
      cp "$base/unit.previous" "$unit"; cp "$base/config.previous" "$base/config"
      systemctl daemon-reload; start
      exit 1
    fi
    echo "Listening on $listen. Open $origin."
    exit ;;
esac

install -d -m 0755 "$base" "$base/releases"
release=$(mktemp -d "$base/releases/build.XXXXXXXX")
install -m 0755 rackpilot rackpilot-nut-helper "$release/"
install -d -m 0755 "$release/agents"
install -m 0644 agents/rackpilot-agent-* "$release/agents/"
chmod 0755 "$release"
if [[ $action == upgrade ]]; then
  old=$(readlink -e "$base/current")
  systemctl stop rackpilot.service
  recover=restart
  snapshot "$base/backup.new"
  if [[ -f $base/backup.tar ]]; then mv "$base/backup.tar" "$base/backup-$(date +%s)-$$.tar"; fi
  mv "$base/backup.new" "$base/backup.tar"
  sha256sum "$base/backup.tar" >"$base/backup.sha256"
  echo "$old" >"$base/previous"
  switch_to "$release"
  recover=rollback
  start
  recover=none
  install_updater || echo 'Updated, but the automatic updater could not be installed.' >&2
  echo "Updated. Cold snapshot at $base/backup.tar."
  exit
fi
if ! id rackpilot >/dev/null 2>&1; then
  useradd --system --user-group --home-dir /nonexistent --shell "$(command -v nologin)" rackpilot
fi
[[ $(id -u rackpilot) != 0 && $(id -gn rackpilot) == rackpilot && $(getent passwd rackpilot | cut -d: -f7) == */nologin ]] || fail 'Expected dedicated unprivileged rackpilot user and group.'
pstw install -d -m 0700 -o rackpilot -g rackpilot "$data"
switch_to "$release"
echo "$data $listen $origin ${uuid:--} $tls" >"$base/config"
if [[ -n $tls ]]; then make_cert; fi
mount_flag=''
if [[ -n $uuid ]] && ! $pst; then mount_flag=-require-mount; fi
pstw runuser -u rackpilot -- "$base/current/rackpilot" -init -data "$data" ${mount_flag:+"$mount_flag"}
sha256sum "$data/.rackpilot-data" >"$base/marker"
chmod 0644 "$base/marker"
write_unit
systemctl daemon-reload
recover=fresh
systemctl enable rackpilot.service
start
recover=none
install_updater || echo 'Installed, but the automatic updater could not be set up.' >&2
echo "Open $origin through a trusted connection. First-run token at $data/setup-token."
