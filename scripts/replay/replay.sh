#!/usr/bin/env bash
# Replay a chain's history from genesis with one aetherd build, checking
# the invariants (app/invariants.go) as it goes, to find the first block
# where this build computes something the chain didn't (nondeterminism, a
# rule changed without a height, or a gate placed at the wrong height) or
# where an invariant breaks. docs/REVIEW.md, "Replaying history".
#
# By default the chain is aether-1 (mainnet/genesis.json, its sha256
# checked). The replay is a full node that block-syncs every block from
# genesis from the peers it is given and from nobody else: it dials no
# seeds and exchanges no addresses, so it can't wander onto the live
# network. Each block is executed and then checked against the chain's
# own next header (app hash and results hash, so gas too).
#
# Run it on a workstation or a spare server, never on a validator. It
# makes its own home with a fresh node key and a consensus key nobody
# registered, so it never signs and holds no power. The peer is best a
# copy of the history served on the same machine (serve-copy.sh, next to
# this script), so no live node is loaded:
#
#   BIN=./aetherd-live DATA=/path/to/copied/data bash scripts/replay/serve-copy.sh &
#   BIN=./aetherd-new PEERS=<id>@127.0.0.1:46656 SOURCE_RPC=http://127.0.0.1:46657 \
#     bash scripts/replay/replay.sh
#
# Environment:
#   BIN         aetherd to replay with (required)
#   PEERS       persistent peers serving the whole block history (required)
#   SOURCE_RPC  RPC of the node serving the history; with it the replay
#               stops, with RESULT matches, two blocks under that node's
#               tip (the last two blocks of a node that makes no more
#               blocks can't be fetched by block sync)
#   TARGET      stop once this height is committed (default: never, or
#               SOURCE_RPC's answer)
#   HOME_DIR    node home (default ./replay-home); reused if it exists, so
#               a stopped replay continues where it left off
#   EVERY       check the invariants every this many blocks (default 100;
#               1 checks every block and is slower)
#   CHAIN_ID    default aether-1
#   GENESIS     genesis file (default mainnet/genesis.json for aether-1,
#               testnet/genesis.json for aether-testnet-1)
#   GENESIS_SHA256  what the genesis file must hash to (default: aether-1's
#               published hash for aether-1, unchecked otherwise)
#
# Outcomes, each printed as one RESULT line:
#   RESULT matches <h>         every block up to h executed as the chain
#                              recorded it, no invariant broken (with
#                              SOURCE_RPC)
#   RESULT target <h>          reached TARGET with nothing broken
#   RESULT invariant <h> ...   an invariant broke at h (state left as is)
#   RESULT apphash <h> ...     this build executed block h differently
#                              from the chain (block h+1's header carries
#                              the chain's result); state left as is, for a
#                              closer look
#   RESULT stopped ...         aetherd stopped for another reason (log tail)
#
# At each height that adds a store (the node logs "restart this node") the
# script restarts aetherd once, as operators did on the retired testnet;
# aether-1 has had every store since block 1.
set -euo pipefail

: "${BIN:?set BIN to the aetherd to replay with}"
: "${PEERS:?set PEERS to peers that serve the whole history}"
HOME_DIR=${HOME_DIR:-./replay-home}
CHAIN_ID=${CHAIN_ID:-aether-1}
REPO=$(cd "$(dirname "$0")/../.." && pwd)
case $CHAIN_ID in
  aether-1)         : "${GENESIS:=$REPO/mainnet/genesis.json}"
                    : "${GENESIS_SHA256:=d61e98355f456efbf97b10c08915e09bcc51731237331e0df1dbd8907dda760c}" ;;
  aether-testnet-1) : "${GENESIS:=$REPO/testnet/genesis.json}" ;;
esac
: "${GENESIS:?set GENESIS to the genesis file of $CHAIN_ID}"
GENESIS_SHA256=${GENESIS_SHA256:-}
EVERY=${EVERY:-100}
TARGET=${TARGET:-0}
SOURCE_RPC=${SOURCE_RPC:-}
RPC_PORT=${RPC_PORT:-36657}
P2P_PORT=${P2P_PORT:-36656}
LOG=$HOME_DIR/replay.log

sum=$(sha256sum "$GENESIS" | cut -d' ' -f1)
if [ -n "$GENESIS_SHA256" ] && [ "$sum" != "$GENESIS_SHA256" ]; then
  echo "replay: $GENESIS hashes to $sum, not $CHAIN_ID's $GENESIS_SHA256" >&2; exit 1
fi

if [ ! -f "$HOME_DIR/config/replay-made" ]; then
  "$BIN" init replay --chain-id "$CHAIN_ID" --home "$HOME_DIR" >/dev/null 2>&1
  cp "$GENESIS" "$HOME_DIR/config/genesis.json"
  cfg=$HOME_DIR/config/config.toml
  # Only the peers given: no seeds, no address exchange (init for aether-1
  # writes the public seeds), and a peer on this machine is welcome.
  sed -i.bak \
    -e "s#^persistent_peers = .*#persistent_peers = \"$PEERS\"#" \
    -e 's#^seeds = .*#seeds = ""#' \
    -e 's#^pex = .*#pex = false#' \
    -e 's#^addr_book_strict = .*#addr_book_strict = false#' \
    -e 's#^allow_duplicate_ip = .*#allow_duplicate_ip = true#' \
    -e "s#^laddr = \"tcp://127.0.0.1:26657\"#laddr = \"tcp://127.0.0.1:$RPC_PORT\"#" \
    -e "s#^laddr = \"tcp://0.0.0.0:26656\"#laddr = \"tcp://127.0.0.1:$P2P_PORT\"#" \
    -e 's#^pprof_laddr = .*#pprof_laddr = ""#' \
    "$cfg"
  app=$HOME_DIR/config/app.toml
  # No gRPC, REST or gRPC-web: nothing queries this node but this script.
  sed -i.bak -e '/^\[grpc\]/,/^\[/ s#^enable = true#enable = false#' \
             -e '/^\[api\]/,/^\[/ s#^enable = true#enable = false#' \
             -e '/^\[grpc-web\]/,/^\[/ s#^enable = true#enable = false#' "$app"
  : > "$HOME_DIR/config/replay-made"
  echo "made $HOME_DIR for $CHAIN_ID (genesis sha256 $sum)"
fi
echo "replaying $CHAIN_ID with the aetherd of sha256 $(sha256sum "$BIN" | cut -d" " -f1)"

height() {
  curl -s "localhost:$RPC_PORT/status" 2>/dev/null |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0
}

PID=
start() {
  echo "--- start $(date -u +%FT%TZ) at height $(height)" >>"$LOG"
  AETHER_INVARIANTS_EVERY=$EVERY AETHER_INVARIANTS_HALT=yes \
    "$BIN" start --home "$HOME_DIR" >>"$LOG" 2>&1 &
  PID=$!
}
stop() {
  [ -n "$PID" ] || return 0
  kill "$PID" 2>/dev/null || true
  for _ in $(seq 1 60); do kill -0 "$PID" 2>/dev/null || break; sleep 1; done
  kill -9 "$PID" 2>/dev/null || true
  wait "$PID" 2>/dev/null || true
  PID=
}
trap stop EXIT

# Each pass reads only what the log gained since the last one (and a
# little before it, in case a line was cut in two), so a long replay's
# log is not read again and again; after a restart, only what follows it.
mark=0
newlog() {
  tail -c +"$((mark + 1))" "$LOG" 2>/dev/null | sed 's/\x1b\[[0-9;]*m//g'
}

: >>"$LOG"
start
mark=$(stat -c %s "$LOG")
last=0
while :; do
  sleep 5
  newlog > "$HOME_DIR/replay.new"; next=$(( $(stat -c %s "$LOG") - 4096 )); [ "$next" -gt "$mark" ] && mark=$next
  out=$(cat "$HOME_DIR/replay.new")
  if grep -q "invariant broken at height" <<<"$out"; then
    line=$(grep -o 'invariant broken at height [0-9]*: [^"]*' <<<"$out" | head -1)
    stop; echo "RESULT invariant ${line#invariant broken at height }"; exit 1
  fi
  if grep -qiE "wrong Block.Header.AppHash|app ?hash mismatch|wrong Block.Header.LastResultsHash" <<<"$out"; then
    line=$(grep -iE "wrong Block.Header.AppHash|app ?hash mismatch|wrong Block.Header.LastResultsHash" <<<"$out" | head -1)
    # Block h's header carries the chain's result for block h-1, so h-1
    # is the block this build executed differently.
    h=$(grep -o 'height=[0-9]*' <<<"$line" | head -1 | cut -d= -f2)
    stop
    if [ -n "$h" ]; then
      echo "RESULT apphash $((h - 1)) (block $h's header disagrees): ${line#*err=}"
    else
      echo "RESULT apphash $(height): $line"
    fi
    exit 1
  fi
  if grep -q "restart this node" <<<"$out"; then
    echo "restarting at $(height): $(grep -o '[a-z/]* activates at height [0-9]*' <<<"$out" | head -1)"
    stop; mark=$(stat -c %s "$LOG"); start; continue
  fi
  if ! kill -0 "$PID" 2>/dev/null; then
    echo "RESULT stopped at $(height); last log lines:"; tail -20 "$LOG"; exit 1
  fi
  h=$(height)
  if [ "$TARGET" -gt 0 ] && [ "$h" -ge "$TARGET" ]; then
    stop; echo "RESULT target $h"; exit 0
  fi
  if [ -n "$SOURCE_RPC" ]; then
    src=$(curl -s -m 5 "$SOURCE_RPC/status" 2>/dev/null |
      python3 -c 'import json,sys; print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0)
    if [ "$src" -gt 2 ] && [ "$h" -ge $((src - 2)) ]; then
      stop; echo "RESULT matches $h (the source's tip is $src)"; exit 0
    fi
  fi
  if [ $((h / 10000)) -ne $((last / 10000)) ]; then echo "height $h $(date -u +%FT%TZ)"; fi
  last=$h
done
