#!/usr/bin/env bash
# Run with Docker access as root on a disposable CI runner after make release.
set -euo pipefail
image=${1:?supply local image name}
script=$(realpath packaging/compose.sh)
work=$(mktemp -d)
cd "$work"
export COMPOSE_PROJECT_NAME=rackpilottest$$
cleanup() {
  if [[ -f compose.yaml ]]; then docker compose down; fi
  rm -rf "$work"
}
trap cleanup EXIT
port=$(shuf -i 32000-49000 -n 1)
"$script" --image "$image" --port "$port" --usb
test -s data/setup-token
sha256sum data/{setup-token,.rackpilot-data} >before
for _ in 1 2; do
  docker compose up -d
  curl --noproxy '*' --retry-connrefused --retry 5 -fsS "http://127.0.0.1:$port/readyz"
  docker compose exec -T rackpilot sh -ec 'test "$(id -u)" = 8787; test ! -w /; test -w /data; test -s /opt/rackpilot/agents/rackpilot-agent-linux-arm64'
  docker compose down
  sha256sum -c before
done
if "$script" --image "$image" --port "$port"; then exit 1; fi
sha256sum -c before
