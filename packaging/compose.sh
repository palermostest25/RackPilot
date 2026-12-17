#!/usr/bin/env bash
set -euo pipefail
image='' bind=127.0.0.1 port=8787 origin='' usb=false
while (($#)); do
  case $1 in
    --image) image=${2:?}; shift ;;
    --bind) bind=${2:?}; shift ;;
    --port) port=${2:?}; shift ;;
    --origin) origin=${2:?}; shift ;;
    --usb) usb=true ;;
    *) echo "Usage: sudo ./compose.sh --image IMAGE[:TAG] [--bind IPv4] [--port PORT] [--origin https://name] [--usb]" >&2; exit 2 ;;
  esac
  shift
done
fail() { echo "$*" >&2; exit 1; }
((EUID == 0)) || fail 'Run as root to provision UID 8787.'
[[ $image =~ ^[a-zA-Z0-9./:@_-]+$ ]] || fail 'Specify --image with a trusted version or digest.'
[[ $bind =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ && $port =~ ^[1-9][0-9]{3,4}$ && $port -ge 1024 && $port -le 65535 ]] || fail 'Invalid IPv4 bind address or port.'
[[ $bind != 0.0.0.0 ]] || fail 'Bind to a specific trusted interface.'
if [[ $bind != 127.0.0.1 || -n $origin ]]; then
  [[ $origin =~ ^https://[a-zA-Z0-9.-]+(:[0-9]{1,5})?$ ]] || fail 'Specify the trusted HTTPS proxy origin.'
else
  origin=http://127.0.0.1:$port
fi
[[ ! -e compose.yaml && ! -L compose.yaml && ! -e data && ! -L data ]] || fail 'Use a fresh project directory. Never reinitialize existing data.'
docker compose version >/dev/null
listeners=$(ss -H -ltn "sport = :$port")
[[ -z $listeners ]] || fail "Port $port in use."
umask 077
install -d -m 0700 -o 8787 -g 8787 data
cat >compose.yaml <<YAML
services:
  rackpilot:
    image: "$image"
    user: "8787:8787"
    command: ["-listen","0.0.0.0:8787","-origin","$origin","-data","/data","-artifacts","/opt/rackpilot/agents"]
    restart: unless-stopped
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    mem_limit: 256m
    pids_limit: 128
    logging:
      options: {max-size: "5m", max-file: "2"}
    tmpfs: ["/tmp:rw,nosuid,nodev,noexec,size=16m"]
    ports: ["$bind:$port:8787"]
    volumes:
      - type: bind
        source: ./data
        target: /data
        bind: {create_host_path: false}
YAML
if $usb; then
  cat >>compose.yaml <<'YAML'
    extra_hosts:
      - "host.docker.internal:host-gateway"
YAML
  echo 'Use the host NUT driver with its USB udev rules. Set the NUT server to host.docker.internal in the UI.'
fi
docker compose -f compose.yaml config -q
docker compose -f compose.yaml run --rm --no-deps rackpilot -data /data -init
echo "Run docker compose up -d, then open $origin. Bootstrap secret in ./data/setup-token."
