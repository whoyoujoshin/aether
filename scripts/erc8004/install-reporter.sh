#!/usr/bin/env bash
# Installs (or updates) Aether's ERC-8004 reporter on a mainnet host
# (docs/ERC-8004.md, "The reporter"): cmd/erc8004attest run by a systemd
# timer, as the keyless services' user, with the reporter's Base key
# sealed as a systemd credential. Each run reads the job board from
# Aether and decides which finished hires get feedback on Base. Run as
# root from the repo checkout, with a prebuild from a workstation
# (scripts/prebuild.sh); it never compiles:
#
#   PREBUILT=/opt/aether/prebuilt-<commit> GRPC=localhost:<port> \
#     bash scripts/erc8004/install-reporter.sh
#
# It is print-only unless PUBLISH=yes: each run writes what it would post
# to the journal (journalctl -u aether-erc8004-reporter) and sends
# nothing. With PUBLISH=yes it posts, at most MAX_PER_DAY entries a day,
# recording each in its state file so nothing is posted twice.
#
#   CREDENTIAL  the sealed key (default /etc/credstore.encrypted/base-feedback-key,
#               credential name base-feedback-key): one line, 0x and 64 hex digits
#   RPC         Base JSON-RPC (default https://mainnet.base.org)
#   INTERVAL    how often it runs (default 1h, a systemd time span)
#   PUBLISH     yes to post (default no)
#   MAX_PER_DAY at most this many entries a day (default 20)
#
# GRPC is the node it reads the board from: on Tokyo, the public RPC
# node's gRPC (localhost:9190), never the node that peers with the
# validator. It touches nothing else, and runs once at the end so the
# first answer is in the journal before you leave.
set -euo pipefail
PREBUILT=${PREBUILT:?set PREBUILT to a folder from scripts/prebuild.sh: this script never compiles}
GRPC=${GRPC:?set GRPC to the gRPC endpoint of the node it reads (not the validator-facing node)}
CREDENTIAL=${CREDENTIAL:-/etc/credstore.encrypted/base-feedback-key}
RPC=${RPC:-https://mainnet.base.org}
INTERVAL=${INTERVAL:-1h}
PUBLISH=${PUBLISH:-no}
MAX_PER_DAY=${MAX_PER_DAY:-20}
BIN_DIR=${BIN_DIR:-/opt/aether/bin}
SVC_USER=${SVC_USER:-aether-svc}
UNIT=aether-erc8004-reporter

case "$PUBLISH" in yes|no) ;; *) echo "PUBLISH is yes or no" >&2; exit 1 ;; esac
[ -f "$PREBUILT/erc8004attest" ] || { echo "PREBUILT=$PREBUILT has no erc8004attest" >&2; exit 1; }
[ -f "$CREDENTIAL" ] || { echo "no sealed key at $CREDENTIAL (systemd-creds encrypt --name=base-feedback-key ...)" >&2; exit 1; }
if [ -f "$PREBUILT/SHA256SUMS" ]; then
  (cd "$PREBUILT" && grep -E ' (\./)?erc8004attest$' SHA256SUMS | sha256sum -c --quiet) || { echo "erc8004attest doesn't match $PREBUILT/SHA256SUMS" >&2; exit 1; }
fi

echo "== User $SVC_USER (no shell, no home, no keys of its own)"
id "$SVC_USER" >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$SVC_USER"

echo "== Binary into $BIN_DIR"
mkdir -p "$BIN_DIR"
[ -f "$BIN_DIR/erc8004attest" ] && cp -p "$BIN_DIR/erc8004attest" "$BIN_DIR/erc8004attest.bak"
install -m 755 "$PREBUILT/erc8004attest" "$BIN_DIR/erc8004attest.new"
mv "$BIN_DIR/erc8004attest.new" "$BIN_DIR/erc8004attest"

flags="--grpc $GRPC --rpc $RPC --key-file %d/base-feedback-key --state /var/lib/aether-erc8004/state.json --max-per-day $MAX_PER_DAY"
[ "$PUBLISH" = yes ] && flags="$flags --publish"

echo "== Units ($UNIT.service, $UNIT.timer every $INTERVAL; publish: $PUBLISH)"
cat > /etc/systemd/system/$UNIT.service <<UNIT
[Unit]
Description=Aether ERC-8004 reporter: job outcomes as feedback on Base (publish: $PUBLISH)
After=network-online.target

[Service]
Type=oneshot
ExecStart=$BIN_DIR/erc8004attest $flags
LoadCredentialEncrypted=base-feedback-key:$CREDENTIAL
User=$SVC_USER
Group=$SVC_USER
StateDirectory=aether-erc8004
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
MemoryMax=128M
TimeoutStartSec=15min
UNIT

cat > /etc/systemd/system/$UNIT.timer <<UNIT
[Unit]
Description=Run the Aether ERC-8004 reporter every $INTERVAL

[Timer]
OnBootSec=10min
OnUnitActiveSec=$INTERVAL
RandomizedDelaySec=5min

[Install]
WantedBy=timers.target
UNIT

systemctl daemon-reload
systemctl enable --now $UNIT.timer >/dev/null

echo "== One run now"
if systemctl start $UNIT.service; then
  journalctl -u $UNIT.service -n 20 --no-pager -o cat
  echo "== Installed. Next run: $(systemctl show -p NextElapseUSecRealtime --value $UNIT.timer)"
else
  journalctl -u $UNIT.service -n 30 --no-pager -o cat
  echo "== The first run failed (above); the timer stays on and retries every $INTERVAL" >&2
  exit 1
fi
