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
