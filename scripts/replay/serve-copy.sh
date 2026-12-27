#!/usr/bin/env bash
# Serves a copy of a chain's history to replay.sh from this machine, so
# that a replay loads no live node.
#
# DATA is a copy of a full node's data directory (the whole of
# <home>/data: blockstore.db, state.db, application.db, ...) taken while
# that node was stopped, from a node that keeps every block
# (min-retain-blocks = 0). Nothing else of that node is wanted: not its
# config, not its node key. This script makes a new home around the copy
# with its own node key and a consensus key nobody registered, resets the
# signing state, and starts aetherd listening on 127.0.0.1 only, with no
# peers, no seeds and no address exchange: it can't reach the live
# network, makes no blocks, and only answers the replay next to it.
#
# Run it on a workstation or a spare server, never on a validator.
#
#   BIN=./aetherd-live DATA=/path/to/copied/data bash scripts/replay/serve-copy.sh
#
# Environment:
#   BIN       the aetherd the copied node was running (required): it opens
#             the copy's state as that node left it
#   DATA      the copied data directory (required); it is moved into the
#             new home, not copied again
#   HOME_DIR  the new home (default ./source-home); reused if it exists
#   CHAIN_ID  default aether-1; GENESIS and GENESIS_SHA256 as in replay.sh
#
# It prints the PEERS and SOURCE_RPC values for replay.sh and stays in the
# foreground; stop it with Ctrl-C when the replay is done.
set -euo pipefail

: "${BIN:?set BIN to the aetherd the copied node ran}"
HOME_DIR=${HOME_DIR:-./source-home}
CHAIN_ID=${CHAIN_ID:-aether-1}
REPO=$(cd "$(dirname "$0")/../.." && pwd)
case $CHAIN_ID in
  aether-1)         : "${GENESIS:=$REPO/mainnet/genesis.json}"
                    : "${GENESIS_SHA256:=d61e98355f456efbf97b10c08915e09bcc51731237331e0df1dbd8907dda760c}" ;;
  aether-testnet-1) : "${GENESIS:=$REPO/testnet/genesis.json}" ;;
esac
: "${GENESIS:?set GENESIS to the genesis file of $CHAIN_ID}"
GENESIS_SHA256=${GENESIS_SHA256:-}
RPC_PORT=${RPC_PORT:-46657}
P2P_PORT=${P2P_PORT:-46656}

sum=$(sha256sum "$GENESIS" | cut -d' ' -f1)
if [ -n "$GENESIS_SHA256" ] && [ "$sum" != "$GENESIS_SHA256" ]; then
  echo "serve-copy: $GENESIS hashes to $sum, not $CHAIN_ID's $GENESIS_SHA256" >&2; exit 1
fi

if [ ! -f "$HOME_DIR/config/serve-copy-made" ]; then
  : "${DATA:?set DATA to the copied data directory}"
  [ -d "$DATA/blockstore.db" ] && [ -d "$DATA/state.db" ] || { echo "serve-copy: $DATA has no blockstore.db and state.db: not a node's data directory" >&2; exit 1; }
  "$BIN" init source --chain-id "$CHAIN_ID" --home "$HOME_DIR" >/dev/null 2>&1
  cp "$GENESIS" "$HOME_DIR/config/genesis.json"
  rm -rf "$HOME_DIR/data"
  mv "$DATA" "$HOME_DIR/data"
  # The copied node's signing state isn't this key's; this node signs nothing.
  printf '{\n  "height": "0",\n  "round": 0,\n  "step": 0\n}\n' > "$HOME_DIR/data/priv_validator_state.json"
  cfg=$HOME_DIR/config/config.toml
  sed -i.bak \
    -e 's#^persistent_peers = .*#persistent_peers = ""#' \
    -e 's#^seeds = .*#seeds = ""#' \
    -e 's#^pex = .*#pex = false#' \
    -e 's#^addr_book_strict = .*#addr_book_strict = false#' \
    -e 's#^allow_duplicate_ip = .*#allow_duplicate_ip = true#' \
    -e "s#^laddr = \"tcp://127.0.0.1:26657\"#laddr = \"tcp://127.0.0.1:$RPC_PORT\"#" \
    -e "s#^laddr = \"tcp://0.0.0.0:26656\"#laddr = \"tcp://127.0.0.1:$P2P_PORT\"#" \
    -e 's#^pprof_laddr = .*#pprof_laddr = ""#' \
    "$cfg"
  rm -f "$HOME_DIR/config/addrbook.json"
  app=$HOME_DIR/config/app.toml
  sed -i.bak -e '/^\[grpc\]/,/^\[/ s#^enable = true#enable = false#' \
             -e '/^\[api\]/,/^\[/ s#^enable = true#enable = false#' \
             -e '/^\[grpc-web\]/,/^\[/ s#^enable = true#enable = false#' \
             -e 's#^pruning = .*#pruning = "nothing"#' -e 's#^min-retain-blocks = .*#min-retain-blocks = 0#' "$app"
  : > "$HOME_DIR/config/serve-copy-made"
fi
id=$("$BIN" comet show-node-id --home "$HOME_DIR" 2>&1 | tail -1)
echo "serving $HOME_DIR/data with $(sha256sum "$BIN" | cut -d' ' -f1)"
echo "for replay.sh:  PEERS=$id@127.0.0.1:$P2P_PORT SOURCE_RPC=http://127.0.0.1:$RPC_PORT"
exec "$BIN" start --home "$HOME_DIR"
