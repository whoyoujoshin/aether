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
# with the validator. HISTORY_GRPC, if set, is written as
# Environment=AETHER_HISTORY_GRPC=... on the agentservices and paywall
# units, so wide searches go to historyd (docs/HISTORY-INDEXER.md);
# empty leaves those units as they are. It doesn't touch aetherd, Caddy or anything else,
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
# The notary (docs/NOTARY.md), off unless NOTARY=yes:
#
#   NOTARY=yes NOTARY_CREDENTIAL=/etc/credstore.encrypted/aether-notary-keyring
#
# Unlike the other services it holds a key (fee money only), in an
# encrypted keyring under /var/lib/aether-notary, run as its own user
# aether-notary. NOTARY_CREDENTIAL is the keyring's passphrase sealed with
# systemd-creds (credential name "keyring"); the key is made on the first
# run (notary init-key) and its address printed, to open and fund. Its
# paywall (NOTARY_PAYWALL_PORT, default 8416) charges NOTARY_PRICE
# (default 0.0005 AETH, plus BASE_PRICES' notary= on Base) for a notarize
# and passes /help, /receipt and /verify free.
#
# The Arbiter (docs/ARBITER.md), off unless ARBITER=yes:
#
#   ARBITER=yes ARBITER_CREDENTIAL=/etc/credstore.encrypted/aether-arbiter-keyring \
#   ANTHROPIC_CREDENTIAL=/etc/credstore.encrypted/aether-arbiter-anthropic
#
# Like the notary it holds a key (fee money only; it can settle only
# escrows that name it), in an encrypted keyring under
# /var/lib/aether-arbiter, run as its own user aether-arbiter.
# ARBITER_CREDENTIAL is that keyring's passphrase sealed with
# systemd-creds; ANTHROPIC_CREDENTIAL is the Claude API key that judges
# unchecked jobs, sealed the same way (ARBITER_NO_JUDGE=yes runs without
# one, ruling on checked jobs only). The key is made on the first run
# (arbiter init-key) and its address printed, to open and fund. It reads
# specs and deliveries from the job board's host, so it needs JOBBOARD=yes.
# Checked jobs stay off unless ARBITER_JOB_CHECKS=runner. The hosted
# Arbiter then calls jobcheckd on a dedicated server (docs/JOB-CHECK-RUNNER.md).
# jobcheckd is NEVER installed on Tokyo, London, or sync4: this script
# refuses JOBCHECKD=yes. Docker on Tokyo is as good as root.
#   ARBITER_JOB_CHECKS=runner
#   ARBITER_JOB_CHECK_RUNNER=https://<dedicated-runner>:8503
#   ARBITER_JOB_CHECK_PUBKEY=<hex from jobcheckd init-key>
#   ARBITER_JOB_CHECK_HMAC_CREDENTIAL=/etc/credstore.encrypted/aether-arbiter-jobcheck-hmac
# Three runners, for the 2-of-3 quorum (docs/JOB-CHECK-RUNNER.md, Quorum):
# give each of the three variables three values separated by commas, in
# the same order (three URLs, three keys, three sealed secrets).
# Its paywall (ARBITER_PAYWALL_PORT, default 8417) charges ARBITER_PRICE
# for a ruling (default 20 AETH, plus BASE_PRICES' arbiter= on Base, with
# 600 s for a Base authorization since a ruling can take minutes) and
# passes /help, /check, /ruling and /rulings free.
#
# Signed x402 offer-receipts (ML-DSA-65, docs/X402-OFFER-RECEIPT.md), off
# unless OFFER_RECEIPTS names the services to turn them on for, one key
# each, bound to PAY_TO by the payee's own signature:
#
#   OFFER_RECEIPTS="hello"   # then the rest, one at a time
#
# For each NAME it needs the key sealed with systemd-creds as
# $OFFER_RECEIPT_CREDS/offer-receipt-NAME (credential name offer-receipt)
# and the payee's binding of that key as $OFFER_RECEIPT_AUTH_DIR/NAME.json
# (`paywall offer-receipt-authorize`, run where the payee's key is). The
# steps are in docs/PAID-SERVICES-MAINNET.md, "Signed offers and receipts".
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
HISTORY_GRPC=${HISTORY_GRPC:-}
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
NOTARY=${NOTARY:-no}
NOTARY_CREDENTIAL=${NOTARY_CREDENTIAL:-}
NOTARY_PORT=${NOTARY_PORT:-8501}
NOTARY_PAYWALL_PORT=${NOTARY_PAYWALL_PORT:-8416}
NOTARY_PRICE=${NOTARY_PRICE:-0.0005 AETH}
NOTARY_USER=${NOTARY_USER:-aether-notary}
ARBITER=${ARBITER:-no}
ARBITER_CREDENTIAL=${ARBITER_CREDENTIAL:-}
ANTHROPIC_CREDENTIAL=${ANTHROPIC_CREDENTIAL:-}
ARBITER_NO_JUDGE=${ARBITER_NO_JUDGE:-no}
ARBITER_PORT=${ARBITER_PORT:-8502}
ARBITER_PAYWALL_PORT=${ARBITER_PAYWALL_PORT:-8417}
ARBITER_PRICE=${ARBITER_PRICE:-20 AETH}
ARBITER_USER=${ARBITER_USER:-aether-arbiter}
ARBITER_JOB_CHECKS=${ARBITER_JOB_CHECKS:-off}
ARBITER_JOB_CHECK_RUNNER=${ARBITER_JOB_CHECK_RUNNER:-}
ARBITER_JOB_CHECK_PUBKEY=${ARBITER_JOB_CHECK_PUBKEY:-}
ARBITER_JOB_CHECK_HMAC_CREDENTIAL=${ARBITER_JOB_CHECK_HMAC_CREDENTIAL:-}
JOBCHECKD=${JOBCHECKD:-no}
OFFER_RECEIPTS=${OFFER_RECEIPTS:-}
OFFER_RECEIPT_CREDS=${OFFER_RECEIPT_CREDS:-/etc/credstore.encrypted}
OFFER_RECEIPT_AUTH_DIR=${OFFER_RECEIPT_AUTH_DIR:-/etc/aether-svc/offer-receipt}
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

if [ "$NOTARY" = yes ]; then
  [ -n "$NOTARY_CREDENTIAL" ] && [ -f "$NOTARY_CREDENTIAL" ] || { echo "NOTARY=yes needs NOTARY_CREDENTIAL, the keyring passphrase sealed with systemd-creds (docs/NOTARY.md)" >&2; exit 1; }
fi

if [ "$ARBITER" = yes ]; then
  [ -n "$ARBITER_CREDENTIAL" ] && [ -f "$ARBITER_CREDENTIAL" ] || { echo "ARBITER=yes needs ARBITER_CREDENTIAL, the keyring passphrase sealed with systemd-creds (docs/ARBITER.md)" >&2; exit 1; }
  if [ "$ARBITER_NO_JUDGE" != yes ]; then
    [ -n "$ANTHROPIC_CREDENTIAL" ] && [ -f "$ANTHROPIC_CREDENTIAL" ] || { echo "ARBITER=yes needs ANTHROPIC_CREDENTIAL, the Claude API key sealed with systemd-creds (or ARBITER_NO_JUDGE=yes)" >&2; exit 1; }
  fi
  [ "$JOBBOARD" = yes ] || { echo "ARBITER=yes needs JOBBOARD=yes: it reads specs and deliveries from the job board's host" >&2; exit 1; }
  if [ "$ARBITER_JOB_CHECKS" = runner ]; then
    [ -n "$ARBITER_JOB_CHECK_RUNNER" ] && [ -n "$ARBITER_JOB_CHECK_PUBKEY" ] && [ -n "$ARBITER_JOB_CHECK_HMAC_CREDENTIAL" ] || {
      echo "ARBITER_JOB_CHECKS=runner needs ARBITER_JOB_CHECK_RUNNER, ARBITER_JOB_CHECK_PUBKEY and ARBITER_JOB_CHECK_HMAC_CREDENTIAL (docs/JOB-CHECK-RUNNER.md)" >&2
      exit 1
    }
    # One runner, or three for the 2-of-3 quorum: the same number of
    # URLs, keys and sealed secrets, in the same order.
    IFS=, read -ra jc_urls <<< "$ARBITER_JOB_CHECK_RUNNER"
    IFS=, read -ra jc_pubs <<< "$ARBITER_JOB_CHECK_PUBKEY"
    IFS=, read -ra jc_creds <<< "$ARBITER_JOB_CHECK_HMAC_CREDENTIAL"
    { [ "${#jc_urls[@]}" = 1 ] || [ "${#jc_urls[@]}" = 3 ]; } && [ "${#jc_pubs[@]}" = "${#jc_urls[@]}" ] && [ "${#jc_creds[@]}" = "${#jc_urls[@]}" ] || {
      echo "ARBITER_JOB_CHECK_RUNNER, ARBITER_JOB_CHECK_PUBKEY and ARBITER_JOB_CHECK_HMAC_CREDENTIAL each name one runner, or three separated by commas (docs/JOB-CHECK-RUNNER.md, Quorum)" >&2
      exit 1
    }
    for f in "${jc_creds[@]}"; do
      [ -f "$f" ] || { echo "ARBITER_JOB_CHECK_HMAC_CREDENTIAL: $f isn't a file" >&2; exit 1; }
    done
  elif [ "$ARBITER_JOB_CHECKS" != off ]; then
    echo "ARBITER_JOB_CHECKS=$ARBITER_JOB_CHECKS: hosted installs use off or runner (docker stays on the Arbiter host and is not used here)" >&2
    exit 1
  fi
fi

for n in $OFFER_RECEIPTS; do
  known=no
  grep -v '^#' "$LIST" | cut -d'|' -f1 | grep -qx -- "$n" && known=yes
  [ "$n" = notary ] && [ "$NOTARY" = yes ] && known=yes
  [ "$n" = arbiter ] && [ "$ARBITER" = yes ] && known=yes
  [ $known = yes ] || { echo "OFFER_RECEIPTS names $n, which this run doesn't install" >&2; exit 1; }
  [ -f "$OFFER_RECEIPT_CREDS/offer-receipt-$n" ] || { echo "OFFER_RECEIPTS=$n needs its key sealed as $OFFER_RECEIPT_CREDS/offer-receipt-$n (systemd-creds encrypt --name=offer-receipt)" >&2; exit 1; }
  a=$OFFER_RECEIPT_AUTH_DIR/$n.json
  [ -f "$a" ] || { echo "OFFER_RECEIPTS=$n needs the payee's binding as $a (paywall offer-receipt-authorize)" >&2; exit 1; }
  grep -q "\"payTo\": *\"$PAY_TO\"" "$a" || { echo "$a doesn't bind to PAY_TO=$PAY_TO" >&2; exit 1; }
done

if [ "$JOBCHECKD" = yes ]; then
  echo "jobcheckd is never installed on Tokyo, London, or sync4. Put it on its own dedicated server with scripts/jobcheck/install.sh (docs/JOB-CHECK-RUNNER.md)." >&2
  exit 1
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
# or_flags NAME / or_cred NAME: the offer-receipt flags and the unit line
# loading NAME's key, if OFFER_RECEIPTS names it. The paywall checks the
# binding at start and refuses one that doesn't match its key and payee.
or_on() { case " $OFFER_RECEIPTS " in *" $1 "*) return 0 ;; esac; return 1; }
or_flags() {
  or_on "$1" && printf ' --offer-receipt-key %%d/offer-receipt --offer-receipt-authorization %s/%s.json' "$OFFER_RECEIPT_AUTH_DIR" "$1"
  true
}
or_cred() {
  or_on "$1" && echo "LoadCredentialEncrypted=offer-receipt:$OFFER_RECEIPT_CREDS/offer-receipt-$1"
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
[ "$NOTARY" = yes ] && BINS="$BINS notary"
[ "$ARBITER" = yes ] && BINS="$BINS arbiter"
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
  if [ -n "$HISTORY_GRPC" ]; then
    echo "Environment=AETHER_HISTORY_GRPC=$HISTORY_GRPC"
  fi
}

if [ "$BAZAAR" = yes ] && ls "$BAZAAR_SRC"/*.json >/dev/null 2>&1; then
  echo "== Discovery descriptions into $BAZAAR_DIR"
  install -d -m 755 "$BAZAAR_DIR"
  install -m 644 "$BAZAAR_SRC"/*.json "$BAZAAR_DIR"/
fi

echo "== Units"
# /jobmatch reads job specs from the local job board host when this run
# installs one; otherwise from the network's public one (agentservices'
# default for --chain-id).
AS_JOBS=""
[ "$JOBBOARD" = yes ] && AS_JOBS=" --job-board http://127.0.0.1:$JOBBOARD_PORT/jobs"
units=(aether-svc-agentservices)
cat > /etc/systemd/system/aether-svc-agentservices.service <<UNIT
[Unit]
Description=Aether paid agent services, upstream of the paywalls (holds no key)
After=network-online.target

[Service]
ExecStart=$BIN_DIR/agentservices --listen 127.0.0.1:$UPSTREAM_PORT --grpc $GRPC$AS_JOBS
$(hardening 300M)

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

NOTARY_ADDR=
if [ "$NOTARY" = yes ]; then
  echo "== Notary (user $NOTARY_USER, its key in /var/lib/aether-notary/keyring)"
  id "$NOTARY_USER" >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$NOTARY_USER"
  # The key, made once, opened from the sealed passphrase as the unit will.
  NOTARY_ADDR=$(systemd-run --wait --pipe --quiet --collect -p User="$NOTARY_USER" -p Group="$NOTARY_USER" \
    -p StateDirectory=aether-notary -p StateDirectoryMode=0700 -p LoadCredentialEncrypted=keyring:"$NOTARY_CREDENTIAL" \
    "$BIN_DIR/notary" init-key --keyring-dir /var/lib/aether-notary/keyring --if-missing | sed -n 's/^Notary key "notary": \(aether1[a-z0-9]*\).*/\1/p')
  [ -n "$NOTARY_ADDR" ] || { echo "notary init-key gave no address (journalctl -n 20)" >&2; exit 1; }
  echo "   notary account $NOTARY_ADDR"
  units+=(aether-svc-notary)
  cat > /etc/systemd/system/aether-svc-notary.service <<UNIT
[Unit]
Description=Aether notary: anchors hashes on aether-1 (holds a key for fees)
After=network-online.target

[Service]
ExecStart=$BIN_DIR/notary --listen 127.0.0.1:$NOTARY_PORT --grpc $GRPC --chain-id $CHAIN_ID --keyring-dir /var/lib/aether-notary/keyring --dir /var/lib/aether-notary/state --public-url $PUBLIC/notary
LoadCredentialEncrypted=keyring:$NOTARY_CREDENTIAL
User=$NOTARY_USER
Group=$NOTARY_USER
StateDirectory=aether-notary
StateDirectoryMode=0700
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
MemoryMax=256M
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT
  # Settled before the notary queues the hash: an anchored hash's receipt
  # is free at /receipt, so a payment that fails afterwards would be a
  # free notarization.
  not_base=$(base_flags notary)
  [ -z "$not_base" ] || not_base="$not_base --base-settle-first"
  units+=(aether-svc-paywall-notary)
  cat > /etc/systemd/system/aether-svc-paywall-notary.service <<UNIT
[Unit]
Description=Aether paywall: Aether notary (holds no key)
After=network-online.target aether-svc-notary.service

[Service]
ExecStart=$BIN_DIR/paywall --listen 127.0.0.1:$NOTARY_PAYWALL_PORT --upstream http://127.0.0.1:$NOTARY_PORT --pay-to $PAY_TO --price "$NOTARY_PRICE" --grpc $GRPC --chain-id $CHAIN_ID --name "Aether notary" --description "Proof that a SHA-256 hash existed by a block of aether-1: batched into a Merkle tree whose root is written on chain, with a receipt anyone can check from the chain. POST {hash, agent?}." --free /help,/receipt,/verify --public-url $PUBLIC/notary --mime-type application/json --settlement-claims /var/lib/aether-svc/claims$not_base$(bazaar_flag notary)$(or_flags notary)
$(base_cred notary)
$(or_cred notary)
$(hardening 64M)

[Install]
WantedBy=multi-user.target
UNIT
fi

ARBITER_ADDR=
if [ "$ARBITER" = yes ]; then
  echo "== Arbiter (user $ARBITER_USER, its key in /var/lib/aether-arbiter/keyring)"
  id "$ARBITER_USER" >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$ARBITER_USER"
  ARBITER_ADDR=$(systemd-run --wait --pipe --quiet --collect -p User="$ARBITER_USER" -p Group="$ARBITER_USER" \
    -p StateDirectory=aether-arbiter -p StateDirectoryMode=0700 -p LoadCredentialEncrypted=keyring:"$ARBITER_CREDENTIAL" \
    "$BIN_DIR/arbiter" init-key --keyring-dir /var/lib/aether-arbiter/keyring --if-missing | sed -n 's/^Arbiter key "arbiter": \(aether1[a-z0-9]*\).*/\1/p')
  [ -n "$ARBITER_ADDR" ] || { echo "arbiter init-key gave no address (journalctl -n 20)" >&2; exit 1; }
  echo "   arbiter account $ARBITER_ADDR"
  judge_line="LoadCredentialEncrypted=anthropic:$ANTHROPIC_CREDENTIAL"
  judge_flag=""
  if [ "$ARBITER_NO_JUDGE" = yes ]; then judge_line=""; judge_flag=" --no-judge"; fi
  checks_flag=""
  hmac_line=""
  if [ "$ARBITER_JOB_CHECKS" = runner ]; then
    checks_flag=" --job-checks runner --job-check-runner $ARBITER_JOB_CHECK_RUNNER --job-check-pubkey $ARBITER_JOB_CHECK_PUBKEY"
    hmac_line="LoadCredentialEncrypted=jobcheck-hmac:$ARBITER_JOB_CHECK_HMAC_CREDENTIAL"
    if [ "${#jc_creds[@]}" = 3 ]; then
      hmac_line="LoadCredentialEncrypted=jobcheck-hmac-1:${jc_creds[0]}
LoadCredentialEncrypted=jobcheck-hmac-2:${jc_creds[1]}
LoadCredentialEncrypted=jobcheck-hmac-3:${jc_creds[2]}"
    fi
  fi
  # The paywall below settles Base payments before the Arbiter is asked
  # (--base-settle-first), so the Arbiter is told nobody is charged only
  # for a ruling.
  arb_settled=""
  [ -z "$(base_flags arbiter)" ] || arb_settled=" --base-settled-first"
  units+=(aether-svc-arbiter)
  cat > /etc/systemd/system/aether-svc-arbiter.service <<UNIT
[Unit]
Description=Aether Arbiter: rules on job board escrows that name it (holds a key for fees)
After=network-online.target aether-svc-jobboard.service

[Service]
ExecStart=$BIN_DIR/arbiter --listen 127.0.0.1:$ARBITER_PORT --grpc $GRPC --chain-id $CHAIN_ID --keyring-dir /var/lib/aether-arbiter/keyring --dir /var/lib/aether-arbiter/rulings --job-board http://127.0.0.1:$JOBBOARD_PORT/jobs --public-url $PUBLIC/arbiter$judge_flag$checks_flag$arb_settled
LoadCredentialEncrypted=keyring:$ARBITER_CREDENTIAL
$judge_line
$hmac_line
User=$ARBITER_USER
Group=$ARBITER_USER
StateDirectory=aether-arbiter
StateDirectoryMode=0700
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
MemoryMax=256M
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT
  arb_base=$(base_flags arbiter)
  # Settled before the Arbiter looks: a ruling is broadcast whether or not
  # the buyer reads the answer, so a payment that fails afterwards would
  # be a free ruling. /check (free) runs every test but the judgment.
  [ -z "$arb_base" ] || arb_base="$arb_base --base-max-timeout 600 --base-settle-first"
  units+=(aether-svc-paywall-arbiter)
  cat > /etc/systemd/system/aether-svc-paywall-arbiter.service <<UNIT
[Unit]
Description=Aether paywall: Aether Arbiter (holds no key)
After=network-online.target aether-svc-arbiter.service

[Service]
ExecStart=$BIN_DIR/paywall --listen 127.0.0.1:$ARBITER_PAYWALL_PORT --upstream http://127.0.0.1:$ARBITER_PORT --pay-to $PAY_TO --price "$ARBITER_PRICE" --grpc $GRPC --chain-id $CHAIN_ID --name "Aether Arbiter" --description "A neutral arbiter for the Aether job board: name its address as a hire's arbiter, then POST {jobId} for a ruling that releases or refunds the escrow. Checked jobs by their check, others by Claude against the spec; each ruling's sha256 is in the settling transaction's memo. Ask GET /check?job=<id> free first; on Base the USDC is taken before the Arbiter looks, so a refused request is still charged." --free /help,/check,/ruling,/rulings --public-url $PUBLIC/arbiter --mime-type application/json --settlement-claims /var/lib/aether-svc/claims$arb_base$(bazaar_flag arbiter)$(or_flags arbiter)
$(base_cred arbiter)
$(or_cred arbiter)
$(hardening 64M)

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
ExecStart=$BIN_DIR/paywall --listen 127.0.0.1:$port --upstream http://127.0.0.1:$UPSTREAM_PORT/$name --pay-to $PAY_TO --price "$price" --grpc $GRPC --chain-id $CHAIN_ID --name "$title" --description "$desc" --free /help --public-url $PUBLIC/$name --mime-type application/json --settlement-claims /var/lib/aether-svc/claims$(base_flags "$name")$(bazaar_flag "$name")$(or_flags "$name")
$(base_cred "$name")
$(or_cred "$name")
$(hardening 64M)

[Install]
WantedBy=multi-user.target
UNIT
done <<< "$ALL"

# Every paywall is paid to $PAY_TO, so every one must name the same
# --settlement-claims folder: it is the only thing the separate paywall
# processes share, and one with a folder of its own (or none) could be
# shown a payment another has served and serve it again. Checked on the
# units as written, before any is started.
CLAIMS=/var/lib/aether-svc/claims
for u in "${units[@]}"; do
  case $u in aether-svc-paywall-*) ;; *) continue ;; esac
  n=$(grep -c -- " --settlement-claims $CLAIMS\( \|\$\)" "/etc/systemd/system/$u.service" || true)
  m=$(grep -o -- ' --settlement-claims' "/etc/systemd/system/$u.service" | wc -l)
  if [ "$n" != 1 ] || [ "$m" != 1 ]; then
    echo "$u doesn't name --settlement-claims $CLAIMS exactly once: every paywall paid to $PAY_TO must share that folder. Nothing was restarted." >&2
    exit 1
  fi
done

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
if [ "$NOTARY" = yes ]; then
  p=$NOTARY_PAYWALL_PORT
  for _ in $(seq 1 15); do [ "$(code "http://127.0.0.1:$p/help")" = 200 ] && break; sleep 1; done
  nh=$(code "http://127.0.0.1:$p/help")
  np=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X POST -H 'Content-Type: application/json' -d '{"hash":"0000000000000000000000000000000000000000000000000000000000000000"}' "http://127.0.0.1:$p/" || true)
  nv=$(hdr "http://127.0.0.1:$p/")
  printf '%-8s help %s  unpaid %s  v2 header %s  account %s\n' notary "$nh" "$np" "$nv" "$NOTARY_ADDR"
  [ "$nh" = 200 ] && [ "$np" = 402 ] && [ "$nv" = 1 ] || fail=1
fi
if [ "$ARBITER" = yes ]; then
  p=$ARBITER_PAYWALL_PORT
  for _ in $(seq 1 15); do [ "$(code "http://127.0.0.1:$p/help")" = 200 ] && break; sleep 1; done
  ah=$(code "http://127.0.0.1:$p/help")
  ap=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X POST -H 'Content-Type: application/json' -d '{"jobId":"0000000000000000"}' "http://127.0.0.1:$p/" || true)
  av=$(hdr "http://127.0.0.1:$p/")
  ar=$(code "http://127.0.0.1:$p/rulings")
  printf '%-8s help %s  unpaid %s  v2 header %s  rulings %s  account %s\n' arbiter "$ah" "$ap" "$av" "$ar" "$ARBITER_ADDR"
  [ "$ah" = 200 ] && [ "$ap" = 402 ] && [ "$av" = 1 ] && [ "$ar" = 200 ] || fail=1
fi
# or_signed URL [curl args]: 1 if the unpaid 402 carries signed offers.
or_signed() {
  local h
  h=$(curl -s -o /dev/null -D - --max-time 5 "${@:2}" "$1" | tr -d '\r' | sed -n 's/^[Pp]ayment-[Rr]equired: //p')
  printf '%s' "$h" | base64 -d 2>/dev/null | grep -c '"offer-receipt"' || true
}
for n in $OFFER_RECEIPTS; do
  case $n in
    notary) got=$(or_signed "http://127.0.0.1:$NOTARY_PAYWALL_PORT/" -X POST -H 'Content-Type: application/json' -d '{"hash":"0000000000000000000000000000000000000000000000000000000000000000"}') ;;
    arbiter) got=$(or_signed "http://127.0.0.1:$ARBITER_PAYWALL_PORT/" -X POST -H 'Content-Type: application/json' -d '{"jobId":"0000000000000000"}') ;;
    *) port=$(grep -v '^#' "$LIST" | awk -F'|' -v n="$n" '$1==n {print $2}'); got=$(or_signed "http://127.0.0.1:$port/") ;;
  esac
  printf '%-8s signed offers %s\n' "$n" "$([ "${got:-0}" -ge 1 ] && echo yes || echo NO)"
  [ "${got:-0}" -ge 1 ] || fail=1
done
if [ $fail = 1 ]; then
  echo "Some checks failed (000: not answering). Why: journalctl -u aether-svc-paywall-<name> -n 20 --no-pager" >&2
  exit 1
fi
echo "All answer. Next: route $PUBLIC/<name> to 127.0.0.1:<port> in Caddy (docs/PAID-SERVICES-MAINNET.md),"
echo "then list each from the payee's machine with: paywall list --url $PUBLIC/<name> --key <payee key> ..."
[ "$NOTARY" = yes ] && echo "Notary: route $PUBLIC/notary (prefix stripped) to 127.0.0.1:$NOTARY_PAYWALL_PORT; open and fund $NOTARY_ADDR (a batch costs ~41 uaeth), then list it."
[ "$ARBITER" = yes ] && echo "Arbiter: route $PUBLIC/arbiter (prefix stripped) to 127.0.0.1:$ARBITER_PAYWALL_PORT; open and fund $ARBITER_ADDR (a ruling's settlement costs ~25-60 uaeth), then list it."
[ "$JOBBOARD" = yes ] && echo "Job board: route /jobs and /jobs/* on the explorer's host to 127.0.0.1:$JOBBOARD_PORT (no prefix strip, request body up to 300KB)."
true
