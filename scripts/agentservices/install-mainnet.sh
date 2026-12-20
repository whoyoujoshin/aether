#!/usr/bin/env bash
# Installs (or updates) aether-1's paid agent services on a mainnet host
# (docs/PAID-SERVICES-MAINNET.md): cmd/agentservices on loopback and one
# cmd/paywall per service in scripts/agentservices/services-mainnet.txt,
# each a systemd unit run as a dedicated user that holds no key, and the
# job board's host (cmd/jobboard, docs/JOBS.md) on 127.0.0.1:8404, which
# stores job specs and deliveries once a memo in a block names them
# (JOBBOARD=no leaves it out). Run as
# root from the repo checkout, with a prebuild from a workstation
# (scripts/prebuild.sh); it never compiles:
#
#   PREBUILT=/root/prebuilt-<commit> PAY_TO=aether1... GRPC=localhost:<port> \
#     bash scripts/agentservices/install-mainnet.sh
#
# PAY_TO is the payee's address (its key stays on the payee's own
# machine). GRPC is the node the services read and check payments
# through: on Tokyo, the public RPC node's gRPC, never the node that peers
# with the validator. It doesn't touch aetherd, Caddy or anything else,
# and checks each service answers through its paywall: /help 200, an
# unpaid request 402 with the x402 v2 header, and the manifest naming
# PAY_TO.
#
# USDC on Base beside AETH (docs/PAID-SERVICES-MAINNET.md, "USDC on
# Base"), off unless BASE_PRICES is set:
#
#   BASE_PRICES="hello=0.001 verify=0.005" BASE_PAY_TO=0x... \
#   BASE_NETWORK=base CDP_CREDENTIAL=/etc/credstore.encrypted/cdp-key
#
# BASE_PRICES gives each service's price in USDC (services it leaves out
# take AETH only). BASE_PAY_TO receives the USDC (its key stays off this
# host). BASE_NETWORK is base (default) or base-sepolia. On base, Coinbase's
# facilitator settles, with the Coinbase Developer Platform API key sealed
# as the systemd credential CDP_CREDENTIAL (systemd-creds encrypt, never a
# plain file); base-sepolia uses x402.org's free facilitator and needs none.
# BASE_FACILITATOR overrides the facilitator's URL. On base, each Base offer
# names Aether's ERC-8004 agent (BASE_ERC8004_AGENT, chainId:agentId,
# default 8453:1237117; empty for none) in extra.erc8004, so payee checks
# (ERC-8478) can confirm BASE_PAY_TO is that agent's wallet
# (docs/ERC-8004.md, "The agent wallet").
#
# Each service with a description in scripts/agentservices/bazaar/<name>.json
# gets it in every 402 as x402's bazaar extension (copied to
# /etc/aether-svc/bazaar/), so the facilitator that settles its Base
# payments can catalog it. BAZAAR=no leaves them out.
set -euo pipefail
REPO=${REPO:-$(pwd)}
PREBUILT=${PREBUILT:?set PREBUILT to a folder from scripts/prebuild.sh: this script never compiles}
PAY_TO=${PAY_TO:?set PAY_TO to the payee address}
GRPC=${GRPC:?set GRPC to the gRPC endpoint of the node the services read (not the validator-facing node)}
CHAIN_ID=${CHAIN_ID:-aether-1}
PUBLIC=${PUBLIC:-https://explorer.aethchain.org/svc}
BIN_DIR=${BIN_DIR:-/opt/aether/bin}
SVC_USER=${SVC_USER:-aether-svc}
UPSTREAM_PORT=${UPSTREAM_PORT:-8500}
JOBBOARD=${JOBBOARD:-yes}
JOBBOARD_PORT=${JOBBOARD_PORT:-8404}
LIST=${LIST:-$REPO/scripts/agentservices/services-mainnet.txt}
BASE_PRICES=${BASE_PRICES:-}
BASE_PAY_TO=${BASE_PAY_TO:-}
BASE_NETWORK=${BASE_NETWORK:-base}
BASE_FACILITATOR=${BASE_FACILITATOR:-}
if [ "$BASE_NETWORK" = base ]; then BASE_ERC8004_AGENT=${BASE_ERC8004_AGENT-8453:1237117}; else BASE_ERC8004_AGENT=${BASE_ERC8004_AGENT:-}; fi
CDP_CREDENTIAL=${CDP_CREDENTIAL:-}
BAZAAR=${BAZAAR:-yes}
BAZAAR_SRC=$REPO/scripts/agentservices/bazaar
BAZAAR_DIR=/etc/aether-svc/bazaar
[ -f "$LIST" ] || { echo "run from the repo checkout (no $LIST)" >&2; exit 1; }
[ "$(id -u)" = 0 ] || { echo "run as root (it writes systemd units)" >&2; exit 1; }
case "$PAY_TO" in aether1*) ;; *) echo "PAY_TO=$PAY_TO isn't an aether1 address" >&2; exit 1;; esac
if [ -n "$BASE_PRICES" ]; then
  [[ "$BASE_PAY_TO" =~ ^0x[0-9a-fA-F]{40}$ ]] || { echo "BASE_PRICES needs BASE_PAY_TO, the 0x address that receives the USDC" >&2; exit 1; }
  case "$BASE_NETWORK" in
    base) [ -n "$CDP_CREDENTIAL" ] || [ -n "$BASE_FACILITATOR" ] || { echo "BASE_NETWORK=base settles through Coinbase's facilitator: set CDP_CREDENTIAL to the sealed API key (systemd-creds encrypt)" >&2; exit 1; } ;;
    base-sepolia) ;;
    *) echo "BASE_NETWORK must be base or base-sepolia" >&2; exit 1 ;;
  esac
  [ -z "$CDP_CREDENTIAL" ] || [ -f "$CDP_CREDENTIAL" ] || { echo "CDP_CREDENTIAL=$CDP_CREDENTIAL doesn't exist" >&2; exit 1; }
fi

# base_flags NAME: the paywall flags for NAME's USDC price on Base, if any.
base_flags() {
  local kv
  for kv in $BASE_PRICES; do
    if [ "${kv%%=*}" = "$1" ]; then
      printf ' --base-usdc-price %s --base-pay-to %s --base-network %s' "${kv#*=}" "$BASE_PAY_TO" "$BASE_NETWORK"
      [ -z "$BASE_FACILITATOR" ] || printf ' --base-facilitator %s' "$BASE_FACILITATOR"
      [ -z "$BASE_ERC8004_AGENT" ] || printf ' --base-erc8004-agent %s' "$BASE_ERC8004_AGENT"
      [ -z "$CDP_CREDENTIAL" ] || printf ' --cdp-key-file %%d/cdp-key'
      return
    fi
  done
}
# bazaar_flag NAME: --bazaar-file for NAME, if it has a description.
bazaar_flag() {
  [ "$BAZAAR" = yes ] && [ -f "$BAZAAR_SRC/$1.json" ] && printf ' --bazaar-file %s/%s.json' "$BAZAAR_DIR" "$1"
  true
}
# base_cred NAME: the unit line loading the API key, for a service priced on Base.
base_cred() {
  [ -n "$CDP_CREDENTIAL" ] && [ -n "$(base_flags "$1")" ] && echo "LoadCredentialEncrypted=cdp-key:$CDP_CREDENTIAL"
  true
}

. "$(dirname "$0")/../lib/prebuilt.sh"
prebuilt_check

echo "== User $SVC_USER (no shell, no home, no keys)"
id "$SVC_USER" >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$SVC_USER"

echo "== Binaries into $BIN_DIR"
mkdir -p "$BIN_DIR"
BINS="agentservices paywall"
[ "$JOBBOARD" = yes ] && BINS="$BINS jobboard"
for b in $BINS; do
  [ -f "$PREBUILT/$b" ] || { echo "PREBUILT=$PREBUILT has no $b" >&2; exit 1; }
  [ -f "$BIN_DIR/$b" ] && cp -p "$BIN_DIR/$b" "$BIN_DIR/$b.bak"
  install -m 755 "$PREBUILT/$b" "$BIN_DIR/$b.new"
  mv "$BIN_DIR/$b.new" "$BIN_DIR/$b"
done

# What every unit shares: its own user, a private /tmp, nothing writable
# but its state directory, and a memory cap.
hardening() { # MemoryMax
  cat <<EOF
User=$SVC_USER
Group=$SVC_USER
StateDirectory=aether-svc
Environment=HOME=/var/lib/aether-svc
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
MemoryMax=$1
Restart=always
RestartSec=2
EOF
}

if [ "$BAZAAR" = yes ] && ls "$BAZAAR_SRC"/*.json >/dev/null 2>&1; then
  echo "== Discovery descriptions into $BAZAAR_DIR"
  install -d -m 755 "$BAZAAR_DIR"
  install -m 644 "$BAZAAR_SRC"/*.json "$BAZAAR_DIR"/
fi

echo "== Units"
units=(aether-svc-agentservices)
cat > /etc/systemd/system/aether-svc-agentservices.service <<UNIT
[Unit]
Description=Aether paid agent services, upstream of the paywalls (holds no key)
After=network-online.target

[Service]
ExecStart=$BIN_DIR/agentservices --listen 127.0.0.1:$UPSTREAM_PORT --grpc $GRPC
$(hardening 200M)

[Install]
WantedBy=multi-user.target
UNIT

if [ "$JOBBOARD" = yes ]; then
  units+=(aether-svc-jobboard)
  cat > /etc/systemd/system/aether-svc-jobboard.service <<UNIT
[Unit]
Description=Aether job board host: stores job specs and deliveries named on chain (holds no key)
After=network-online.target

[Service]
ExecStart=$BIN_DIR/jobboard --listen 127.0.0.1:$JOBBOARD_PORT --grpc $GRPC --dir /var/lib/aether-svc/jobs
$(hardening 128M)

[Install]
WantedBy=multi-user.target
UNIT
fi

ALL=$(grep -v '^#' "$LIST" | grep . || true)
while IFS='|' read -r name port price title desc; do
  [ -n "$name" ] || continue
  unit=aether-svc-paywall-$name
  units+=("$unit")
  cat > /etc/systemd/system/$unit.service <<UNIT
[Unit]
Description=Aether paywall: $title (holds no key)
After=network-online.target aether-svc-agentservices.service

[Service]
ExecStart=$BIN_DIR/paywall --listen 127.0.0.1:$port --upstream http://127.0.0.1:$UPSTREAM_PORT/$name --pay-to $PAY_TO --price "$price" --grpc $GRPC --chain-id $CHAIN_ID --name "$title" --description "$desc" --free /help --public-url $PUBLIC/$name --mime-type application/json --settlement-claims /var/lib/aether-svc/claims$(base_flags "$name")$(bazaar_flag "$name")
$(base_cred "$name")
$(hardening 64M)

[Install]
WantedBy=multi-user.target
UNIT
done <<< "$ALL"

systemctl daemon-reload
for u in "${units[@]}"; do
  systemctl enable "$u" >/dev/null 2>&1
  systemctl restart "$u"
done

echo "== Checks (each service through its paywall: help, unpaid 402 with the x402 v2 header, manifest naming the payee)"
code() { curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$1" || true; }
hdr() { curl -s -o /dev/null -D - --max-time 5 "$1" | grep -ci '^payment-required:' || true; }
names() { curl -s --max-time 5 "$1" | grep -c "$PAY_TO" || true; }
fail=0
while IFS='|' read -r name port _; do
  [ -n "$name" ] || continue
  for _ in $(seq 1 15); do [ "$(code "http://127.0.0.1:$port/help")" = 200 ] && break; sleep 1; done
  help=$(code "http://127.0.0.1:$port/help")
  paid=$(code "http://127.0.0.1:$port/")
  v2=$(hdr "http://127.0.0.1:$port/")
  man=$(code "http://127.0.0.1:$port/.well-known/x402")
  payee=$(names "http://127.0.0.1:$port/.well-known/x402")
  base=-
  if [ -n "$(base_flags "$name")" ]; then
    base=$(curl -s --max-time 5 "http://127.0.0.1:$port/.well-known/x402" | grep -ci "\"payTo\":\"$BASE_PAY_TO\"" || true)
    [ "$base" -ge 1 ] && base=yes || { base=NO; fail=1; }
  fi
  printf '%-8s help %s  unpaid %s  v2 header %s  manifest %s  names payee %s  Base offer %s\n' "$name" "$help" "$paid" "$v2" "$man" "$([ "$payee" -ge 1 ] && echo yes || echo NO)" "$base"
  [ "$help" = 200 ] && [ "$paid" = 402 ] && [ "$v2" = 1 ] && [ "$man" = 200 ] && [ "$payee" -ge 1 ] || fail=1
done <<< "$ALL"
if [ "$JOBBOARD" = yes ]; then
  for _ in $(seq 1 15); do [ "$(code "http://127.0.0.1:$JOBBOARD_PORT/jobs/healthz")" = 200 ] && break; sleep 1; done
  jh=$(code "http://127.0.0.1:$JOBBOARD_PORT/jobs/healthz")
  printf '%-8s healthz %s  board %s\n' jobboard "$jh" "$(code "http://127.0.0.1:$JOBBOARD_PORT/jobs")"
  [ "$jh" = 200 ] || fail=1
fi
if [ $fail = 1 ]; then
  echo "Some checks failed (000: not answering). Why: journalctl -u aether-svc-paywall-<name> -n 20 --no-pager" >&2
  exit 1
fi
echo "All answer. Next: route $PUBLIC/<name> to 127.0.0.1:<port> in Caddy (docs/PAID-SERVICES-MAINNET.md),"
echo "then list each from the payee's machine with: paywall list --url $PUBLIC/<name> --key <payee key> ..."
[ "$JOBBOARD" = yes ] && echo "Job board: route /jobs and /jobs/* on the explorer's host to 127.0.0.1:$JOBBOARD_PORT (no prefix strip, request body up to 300KB)."
true
