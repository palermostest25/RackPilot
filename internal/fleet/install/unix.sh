#!/bin/sh
set -eu
umask 077
base=$1
artifact=$2
checksum=$3
dir=/etc/rackpilot-agent
bin=/usr/local/sbin/rackpilot-agent
case "$artifact" in
  *darwin*) dir=/Library/RackPilotAgent; bin=$dir/rackpilot-agent ;;
  *linux*) command -v systemctl >/dev/null; test -d /etc/polkit-1/rules.d ;;
  *) exit 1 ;;
esac
if [ -e "$bin" ] || [ -e "$dir" ]; then
 echo "Existing agent files found. Revoke and uninstall before enrolling again." >&2
 exit 1
fi
mkdir -m 700 "$dir"
if [ -n "${4:-}" ]; then
  curl --cacert "$4" -fsS --proto '=https' --max-time 120 "$base/api/v1/enroll/download/$artifact" -o "$dir/download"
else
  curl -fsS --proto '=https' --max-time 120 "$base/api/v1/enroll/download/$artifact" -o "$dir/download"
fi
if command -v sha256sum >/dev/null; then
 actual=$(sha256sum "$dir/download")
else
 actual=$(shasum -a 256 "$dir/download")
fi
test "${actual%% *}" = "$checksum" || { echo "Invalid agent checksum" >&2; exit 1; }
chmod 700 "$dir/download"
printf 'One-time token: ' >&2
trap 'stty echo' EXIT
stty -echo
IFS= read -r code
stty echo
trap - EXIT
echo
printf '%s\n' "$code" | "$dir/download" enroll "$base" "${4:-}"
unset code
case "$artifact" in
 *linux*)
  if id rackpilot-agent >/dev/null 2>&1; then echo "Service account already exists" >&2; exit 1; fi
  useradd --system --no-create-home --shell /usr/sbin/nologin rackpilot-agent
  (umask 022; mkdir -p /usr/local/sbin)
  install -m 755 "$dir/download" "$bin"
  rm "$dir/download"
  cat > /etc/polkit-1/rules.d/49-rackpilot-agent.rules <<'RULE'
polkit.addRule(function(action, subject) {
  if (subject.user === "rackpilot-agent" && action.id === "org.freedesktop.login1.power-off")
    return polkit.Result.YES;
});
RULE
  chmod 644 /etc/polkit-1/rules.d/49-rackpilot-agent.rules
  cat > /etc/systemd/system/rackpilot-agent.service <<'UNIT'
[Unit]
Description=RackPilot outbound agent
After=network.target
[Service]
User=rackpilot-agent
LoadCredential=identity:/etc/rackpilot-agent/identity
ExecStart=/usr/local/sbin/rackpilot-agent run
Restart=always
RestartSec=15
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
CapabilityBoundingSet=
[Install]
WantedBy=multi-user.target
UNIT
  chmod 644 /etc/systemd/system/rackpilot-agent.service
  systemctl daemon-reload
  systemctl enable --now rackpilot-agent.service ;;
 *darwin*)
  mv "$dir/download" "$bin"
  plist=/Library/LaunchDaemons/local.rackpilot.agent.plist
  cat > "$plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>local.rackpilot.agent</string>
<key>ProgramArguments</key><array><string>/Library/RackPilotAgent/rackpilot-agent</string><string>run</string></array>
<key>RunAtLoad</key><true/><key>KeepAlive</key><true/>
<key>ThrottleInterval</key><integer>15</integer>
</dict></plist>
PLIST
  chmod 644 "$plist"
  plutil -lint "$plist"
  launchctl bootstrap system "$plist" ;;
esac
