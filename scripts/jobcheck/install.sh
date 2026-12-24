#!/bin/bash
# Install jobcheckd on its dedicated server (docs/JOB-CHECK-RUNNER.md).
#
# NEVER run this on Tokyo, London, or sync4. The script refuses those
# hosts. The Arbiter on Tokyo only *calls* the runner; it does not host
# it.
#
#   sudo PREBUILT=/path/to/prebuilt-<commit> bash scripts/jobcheck/install.sh
#
# Needs, already on the box:
#   /var/lib/aether-jobcheck/sign.key     jobcheckd init-key
#   /etc/aether-jobcheck/hmac.secret      at least 32 bytes
#   docker (rootless preferred) reachable by user aether-jobcheck
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
bash "$HERE/refuse-shared-host.sh"

PREBUILT=${PREBUILT:?set PREBUILT to a folder from scripts/prebuild.sh}
BIN_DIR=${BIN_DIR:-/opt/aether/bin}
USER_NAME=${JOBCHECK_USER:-aether-jobcheck}
LISTEN=${JOBCHECK_LISTEN:-127.0.0.1:8503}
KEY=${JOBCHECK_KEY:-/var/lib/aether-jobcheck/sign.key}
SECRET=${JOBCHECK_SECRET:-/etc/aether-jobcheck/hmac.secret}

[ "$(id -u)" = 0 ] || { echo "run as root (it writes a systemd unit)" >&2; exit 1; }
[ -x "$PREBUILT/jobcheckd" ] || { echo "no jobcheckd in $PREBUILT" >&2; exit 1; }
[ -f "$KEY" ] || { echo "missing $KEY (jobcheckd init-key --key-file $KEY)" >&2; exit 1; }
[ -f "$SECRET" ] || { echo "missing $SECRET" >&2; exit 1; }

id "$USER_NAME" >/dev/null 2>&1 || useradd --system --home-dir /var/lib/aether-jobcheck --create-home --shell /usr/sbin/nologin "$USER_NAME"
install -d -m 0755 "$BIN_DIR"
install -m 0755 "$PREBUILT/jobcheckd" "$BIN_DIR/jobcheckd"
install -d -m 0700 -o "$USER_NAME" -g "$USER_NAME" /var/lib/aether-jobcheck
chown "$USER_NAME:$USER_NAME" "$KEY"
chmod 0600 "$KEY" "$SECRET"

cat > /etc/systemd/system/aether-jobcheckd.service <<UNIT
[Unit]
Description=Aether isolated job-check runner (dedicated server only; never Tokyo, London, or sync4)
After=network-online.target docker.service
Wants=network-online.target

[Service]
ExecStart=$BIN_DIR/jobcheckd --listen $LISTEN --backend docker --secret-file $SECRET --key-file $KEY
User=$USER_NAME
Group=$USER_NAME
StateDirectory=aether-jobcheck
StateDirectoryMode=0700
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/aether-jobcheck
MemoryMax=1G
TasksMax=256
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT

systemctl daemon-reload
systemctl enable --now aether-jobcheckd.service
echo "jobcheckd installed on $(hostname) (dedicated runner)."
echo "Give the Arbiter --job-checks runner --job-check-runner <url> --job-check-pubkey <hex from init-key>."
echo "Do not install this unit on Tokyo, London, or sync4."
