#!/usr/bin/env bash
# Root side of RackPilot updates, run by rackpilot-update.service when the
# unprivileged service writes a release tag to /run/rackpilot/update-request.
# Downloads that release from GitHub, verifies SHA256SUMS and runs the normal
# installer upgrade (cold snapshot, readiness check, automatic rollback).
set -euo pipefail
umask 022
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
repo=https://github.com/palermostest25/RackPilot/releases/download
request=/run/rackpilot/update-request
state=/run/rackpilot-updater

tag=''
# The EXIT trap runs after main returns, outside its local scope.
tmp=''
phase=''
cleanup() {
  if [[ $phase == running ]]; then
    status failed 'updater interrupted, check journalctl -u rackpilot-update'
  fi
  if [[ -n $tmp ]]; then rm -rf "$tmp"; fi
}
status() { phase=$1; echo "$tag $1 ${2:-}" >"$state/status.new"; mv -f "$state/status.new" "$state/status"; echo "RackPilot update $tag: $1 ${2:-}"; }
# report_install maps the installer's exit code to the status the UI shows.
# Exit 3 means the new version is running and only the read-only root of a
# PiKVM could not be restored.
report_install() {
  case $1 in
    0) status ok 'installed' ;;
    3) status ok 'installed, but the read-only root could not be restored. Run ro on the PiKVM'
      return 1 ;;
    *) status failed 'installer upgrade failed, previous version kept (journalctl -u rackpilot-update)'
      return 1 ;;
  esac
}

main() {
  install -d -m 0755 "$state"
  [[ -f $request ]] || exit 0
  local arch bundle
  tag=$(head -c 32 "$request" | tr -d '\r\n')
  # Consume the request first so a failure can never loop.
  rm -f "$request"
  if [[ ! $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    tag=invalid
    status failed 'invalid release tag requested'
    exit 1
  fi
  case $(uname -m)/$(getconf LONG_BIT) in
    x86_64/64) arch=amd64 ;;
    aarch64/64) arch=arm64 ;;
    aarch64/32 | armv7l/32 | armv8l/32) arch=armv7 ;;
    *) status failed "unsupported platform $(uname -m)"; exit 1 ;;
  esac
  trap cleanup EXIT
  status running "downloading rackpilot-linux-$arch.tar.gz"
  tmp=$(mktemp -d)
  bundle=rackpilot-linux-$arch.tar.gz
  if ! curl -fsSL --retry 3 --max-time 600 -o "$tmp/$bundle" "$repo/$tag/$bundle" ||
    ! curl -fsSL --retry 3 --max-time 60 -o "$tmp/SHA256SUMS" "$repo/$tag/SHA256SUMS"; then
    status failed 'download failed'
    exit 1
  fi
  if ! (cd "$tmp" && sha256sum --ignore-missing --strict -c SHA256SUMS); then
    status failed 'checksum mismatch'
    exit 1
  fi
  mkdir "$tmp/bundle"
  tar -C "$tmp/bundle" -xzf "$tmp/$bundle"
  status running 'installing'
  local rc=0
  "$tmp/bundle/install.sh" upgrade --yes || rc=$?
  report_install "$rc"
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  # Run from a copy in tmpfs. Bash keeps its script open, and the upgrade
  # replaces this file: an open, deleted file on the root filesystem makes
  # a PiKVM's read-only remount fail with "mount point is busy".
  if [[ $0 != "$state/update-run.sh" ]]; then
    install -d -m 0755 "$state"
    install -m 0700 "$0" "$state/update-run.sh"
    exec /usr/bin/env bash "$state/update-run.sh" "$@"
  fi
  main "$@"
fi
