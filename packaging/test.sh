#!/usr/bin/env bash
set -euo pipefail
for file in packaging/*.sh; do bash -n "$file"; done
if packaging/compose.sh --image 'invalid"image' 2>/dev/null; then exit 1; fi
if packaging/install.sh invalid 2>/dev/null; then exit 1; fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# Updater status mapping: success, installed-but-writable root, failure.
(
  # shellcheck source=packaging/update.sh
  source packaging/update.sh
  state=$work tag=v9.9.9
  report_install 0 >/dev/null && grep -qx 'v9.9.9 ok installed' "$work/status"
  if report_install 3 >/dev/null; then exit 1; fi
  grep -q '^v9.9.9 ok installed, but the read-only root' "$work/status"
  if report_install 1 >/dev/null; then exit 1; fi
  grep -q '^v9.9.9 failed installer upgrade failed' "$work/status"
)
# The updater re-executes from its state directory (tmpfs on PiKVM), so the
# upgrade can replace the installed script without blocking a read-only root.
sed "s|^state=.*|state=$work/upd|; s|^request=.*|request=$work/no-request|" packaging/update.sh >"$work/update.sh"
bash "$work/update.sh"
test -x "$work/upd/update-run.sh"
# Exercise the real updater's download, verification, install and EXIT trap
# against a local bundle. A corrupt but checksummed archive must leave a
# failure status rather than blocking all future updates as "running".
mkdir "$work/release" "$work/scratch"
cat >"$work/release/install.sh" <<'INSTALL'
#!/bin/bash
[[ $1 == upgrade && $2 == --yes ]]
INSTALL
chmod +x "$work/release/install.sh"
archive=rackpilot-linux-amd64.tar.gz
tar -czf "$work/$archive" -C "$work/release" install.sh
run_update() (
  # shellcheck source=packaging/update.sh
  source packaging/update.sh
  state=$work/upd request=$work/request
  export TMPDIR=$work/scratch
  uname() { echo x86_64; }
  getconf() { echo 64; }
  curl() {
    while [[ $1 != -o ]]; do shift; done
    cp "$work/${3##*/}" "$2"
  }
  echo v9.9.9 >"$request"
  (cd "$work" && sha256sum "$archive" >SHA256SUMS)
  main
)
run_update
grep -qx 'v9.9.9 ok installed' "$work/upd/status"
test -z "$(ls -A "$work/scratch")"
echo invalid >"$work/$archive"
set +e
run_update 2>/dev/null
rc=$?
set -e
test "$rc" -ne 0
grep -q '^v9.9.9 failed updater interrupted' "$work/upd/status"
test -z "$(ls -A "$work/scratch")"
CGO_ENABLED=0 go build -o "$work/rackpilot" ./cmd/controller
"$work/rackpilot" -self-test
"$work/rackpilot" -data "$work/data" -init
test -s "$work/data/setup-token"
test "$(stat -c %a "$work/data/setup-token")" = 600
if "$work/rackpilot" -data "$work/data" -init; then
  echo 'Double initialization unexpectedly succeeded.' >&2; exit 1
fi
sha256sum "$work/data/.rackpilot-data" >"$work/marker"
if timeout 5 "$work/rackpilot" -data "$work/data" -require-mount -listen 127.0.0.1:0; then
  exit 1
else
  test "$?" -ne 124
fi
sha256sum -c "$work/marker"
