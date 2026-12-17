#!/usr/bin/env bash
set -euo pipefail
for file in packaging/*.sh; do bash -n "$file"; done
if packaging/compose.sh --image 'invalid"image' 2>/dev/null; then exit 1; fi
if packaging/install.sh invalid 2>/dev/null; then exit 1; fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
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
