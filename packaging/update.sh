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

main() {
  install -d -m 0755 "$state"
  [[ -f $request ]] || exit 0
  local tag arch tmp bundle
  tag=$(head -c 32 "$request" | tr -d '\r\n')
  # Consume the request first so a failure can never loop.
  rm -f "$request"
  status() { echo "$tag $1 ${2:-}" >"$state/status.new"; mv -f "$state/status.new" "$state/status"; echo "RackPilot update $tag: $1 ${2:-}"; }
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
  status running "downloading rackpilot-linux-$arch.tar.gz"
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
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
  if "$tmp/bundle/install.sh" upgrade --yes; then
    status ok 'installed'
  else
    status failed 'installer upgrade failed, previous version kept (journalctl -u rackpilot-update)'
    exit 1
  fi
}

main "$@"
