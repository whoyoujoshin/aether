#!/busybox/sh
# The localnet image's entrypoint (docs/LOCALNET.md). One image, one role
# per container:
#
#   ready         exit 0 once the chain has made a block (the health check)
#   hold          keep the shared network namespace and the CLIs around
#   chain         make the chain and its dev keys at first start, then run aetherd
#   bootstrap     once: mine the first AETH, fund the opener, the faucet and
#                 the services' payee, print the dev keys
#   opener        the account opener (faucet --opener), as on aether-1
#   faucet        the dev faucet: more AETH per request, no limits
#   jobboard      the job board's host
#   agentservices the paid services' upstream (hello and the rest)
#   paywall       the paywall selling hello
#   list          once: list hello in the on-chain directory
#   mcp           agentmcp --http, read-only, as mcp.aethchain.org
#   explorer      the explorer and its API
#   miner         keep mining for the founder and pass it on to the faucet
#   <program> ... run that program as given: aetherd, agentmcp, wallet, ...
#
# DEV ONLY. The keys made here sit unencrypted in a test keyring and their
# recovery words are printed to the log. Never reuse one anywhere else.
set -eu

DATA="${LOCALNET_DATA:-/data}"
KEYS="${LOCALNET_KEYS:-/keys}"
NODE_HOME="$DATA/node"
# powminer reads its keyring from $HOME/.aether, so the keyring lives there.
KEYDIR="$KEYS/.aether"
CID="${CHAIN_ID:-aether-rc-local}"
PRICE="${MIN_GAS_PRICE:-0.0001uaeth}"
BLOCK_TIME="${BLOCK_TIME:-2s}"

P_RPC="${RPC_PORT:-26657}"
P_GRPC="${GRPC_PORT:-9090}"
P_REST="${REST_PORT:-1317}"
P_OPENER="${OPENER_PORT:-8080}"
P_EXPLORER="${EXPLORER_PORT:-8081}"
P_FAUCET="${FAUCET_PORT:-8082}"
P_MCP="${MCP_PORT:-8090}"
P_JOBS="${JOBBOARD_PORT:-8404}"
P_HELLO="${HELLO_PORT:-8411}"
P_UPSTREAM="${AGENTSERVICES_PORT:-8500}"
NODE="tcp://127.0.0.1:$P_RPC"
GRPC="127.0.0.1:$P_GRPC"
RPC="http://127.0.0.1:$P_RPC"
# What a client on this machine types: the same inside the containers,
# which share one network namespace, and outside, where the ports are
# published on 127.0.0.1.
PUB="${PUBLIC_HOST:-localhost}"

say() { echo "localnet: $*"; }
fail() { echo "localnet: $*" >&2; exit 1; }
kr() { aetherd "$@" --keyring-backend test --keyring-dir "$KEYDIR"; }
addr_of() { sed -n "s/^$1=//p" "$DATA/addresses.env"; }
tip() {
  h=$(wget -q -O - "$RPC/status" 2>/dev/null | sed -n 's/.*"latest_block_height":"\([0-9]*\)".*/\1/p' | head -n 1)
  echo "${h:-0}"
}
bal() {
  b=$(aetherd q bank balances "$1" --node "$NODE" -o json 2>/dev/null | sed -n 's/.*"denom":"uaeth","amount":"\([0-9]*\)".*/\1/p' | head -n 1)
  echo "${b:-0}"
}
wait_chain() {
  i=0
  while [ "$(tip)" -lt 1 ]; do
    i=$((i + 1)); [ "$i" -le 120 ] || fail "the chain made no block in two minutes"
    sleep 1
  done
}
wait_file() {
  i=0
  while [ ! -f "$1" ]; do
    i=$((i + 1)); [ "$i" -le 900 ] || fail "$1 never appeared: see the bootstrap container's log"
    sleep 1
  done
}
# Sends from the founder. A refused broadcast is tried again until the
# recipient's balance shows the money.
fund() {
  before=$(bal "$1")
  for try in 1 2 3 4 5; do
    kr tx bank send founder "$1" "$2uaeth" --chain-id "$CID" --node "$NODE" \
      --gas-prices "$PRICE" --gas 400000 -y -o json >/dev/null 2>&1 || true
    for i in 1 2 3 4 5 6 7 8; do
      sleep 1
      [ "$(bal "$1")" -gt "$before" ] && return 0
    done
  done
  return 1
}
# Mines with the founder's key until its balance reaches $1 uaeth.
mine_until() {
  founder=$(addr_of FOUNDER)
  HOME="$KEYS" powminer --miner "$founder" --from founder --keyring-backend test --chain-id "$CID" \
    --rpc "$RPC" --grpc "$GRPC" --auto-submit --loop --fees 0uaeth \
    --threads "${MINER_THREADS:-1}" >"$DATA/miner.log" 2>&1 &
  pid=$!
  # shellcheck disable=SC2064
  trap "kill $pid 2>/dev/null || true" EXIT INT TERM
  while [ "$(bal "$founder")" -lt "$1" ]; do
    kill -0 "$pid" 2>/dev/null || { tail -n 20 "$DATA/miner.log" >&2; fail "the miner stopped"; }
    sleep 2
  done
  kill "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
  trap - EXIT INT TERM
  sleep 3 # a find already broadcast lands before the founder's next send
}

role="${1:-hold}"
[ $# -gt 0 ] && shift

case "$role" in
ready)
  # The chain container's health check: a block has been made.
  [ "$(tip)" -ge 1 ]
  ;;

hold)
  say "holding the network namespace; \`docker compose exec tools <program>\` runs the CLIs"
  trap 'exit 0' INT TERM
  while :; do sleep 3600 & wait $!; done
  ;;

chain)
  case "$CID" in aether-rc-*) ;; *) fail "CHAIN_ID must start with aether-rc- (a fresh chain: every gate opens at block 1), not \"$CID\"" ;; esac
  if [ ! -f "$DATA/addresses.env" ]; then
    say "first start: making $CID and its dev keys"
    rm -rf "$NODE_HOME" "$KEYDIR" "$KEYS/dev-keys.txt"
    mkdir -p "$KEYDIR"
    HOME="$DATA" aetherd init localnet --chain-id "$CID" --home "$NODE_HOME" >/dev/null 2>&1
    : >"$KEYS/dev-keys.txt"; chmod 600 "$KEYS/dev-keys.txt"
    : >"$DATA/addresses.tmp"
    for k in founder opener faucet payee; do
      out=$(kr keys add "$k" 2>&1)
      a=$(echo "$out" | sed -n 's/^Address: //p')
      words=$(echo "$out" | tail -n 1)
      [ -n "$a" ] || fail "aetherd keys add $k printed no address: $out"
      printf '%s\n  address  %s\n  words    %s\n' "$k" "$a" "$words" >>"$KEYS/dev-keys.txt"
      echo "$(echo "$k" | tr a-z A-Z)=$a" >>"$DATA/addresses.tmp"
    done
    founder=$(sed -n 's/^FOUNDER=//p' "$DATA/addresses.tmp")
    printf '[{"name":"localnet","consensus_pubkey":%s,"miner":"%s"}]\n' \
      "$(aetherd comet show-validator --home "$NODE_HOME" 2>&1)" "$founder" >"$DATA/operators.json"
    rcgenesis --base "$NODE_HOME/config/genesis.json" --operators "$DATA/operators.json" --chain-id "$CID" \
      --genesis-time "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --out "$DATA/genesis.json" >/dev/null
    # Proof of work a laptop finds in seconds, and short epochs.
    sed -i \
      -e 's/"difficulty": [0-9]*/"difficulty": '"${POW_DIFFICULTY:-20000}"'/' \
      -e 's/"initial_difficulty": [0-9]*/"initial_difficulty": '"${POW_DIFFICULTY:-20000}"'/' \
      -e 's/"min_difficulty": [0-9]*/"min_difficulty": 1000/' \
      -e 's/"epoch_length": [0-9]*/"epoch_length": '"${EPOCH_LENGTH:-20}"'/' \
      -e 's/"target_block_time": [0-9]*/"target_block_time": 2/' \
      "$DATA/genesis.json"
    cp "$DATA/genesis.json" "$NODE_HOME/config/genesis.json"
    # RPC, gRPC and REST on every interface of the namespace (compose
    # publishes them on 127.0.0.1 only), open to a browser on any origin.
    sed -i \
      -e 's/^timeout_commit = .*/timeout_commit = "'"$BLOCK_TIME"'"/' \
      -e 's/^pprof_laddr = .*/pprof_laddr = ""/' \
      -e 's|^laddr = "tcp://127.0.0.1:26657"|laddr = "tcp://0.0.0.0:'"$P_RPC"'"|' \
      -e 's/^cors_allowed_origins = .*/cors_allowed_origins = ["*"]/' \
      "$NODE_HOME/config/config.toml"
    sed -i \
      -e '/^\[api\]/,/^\[grpc\]/ s/^enable = false/enable = true/' \
      -e 's|^address = "tcp://localhost:1317"|address = "tcp://0.0.0.0:'"$P_REST"'"|' \
      -e 's/^enabled-unsafe-cors = .*/enabled-unsafe-cors = true/' \
      -e 's|^address = "localhost:9090"|address = "0.0.0.0:'"$P_GRPC"'"|' \
      "$NODE_HOME/config/app.toml"
    mv "$DATA/addresses.tmp" "$DATA/addresses.env"
  fi
  exec aetherd start --home "$NODE_HOME" --minimum-gas-prices "$PRICE" "$@"
  ;;

bootstrap)
  wait_chain
  founder=$(addr_of FOUNDER); opener=$(addr_of OPENER); faucet=$(addr_of FAUCET); payee=$(addr_of PAYEE)
  if [ ! -f "$DATA/bootstrap.done" ]; then
    o="${OPENER_FUND:-2000000}"; p="${PAYEE_FUND:-1000000}"; f="${FAUCET_FUND:-25000000}"
    want=$((o + p + f + 1000000))
    say "nobody is funded at genesis: the founder mines $((want / 1000000)) AETH first (a minute or two)"
    mine_until "$want"
    say "the founder holds $(bal "$founder") uaeth at block $(tip)"
    fund "$opener" "$o" || fail "couldn't fund the opener"
    fund "$payee" "$p" || fail "couldn't fund the services' payee"
    fund "$faucet" "$f" || fail "couldn't fund the faucet"
    cat <<BANNER

================================================================
 Aether localnet: $CID                               DEV ONLY
================================================================
 RPC        http://$PUB:$P_RPC
 gRPC       $PUB:$P_GRPC   (no TLS)
 REST       http://$PUB:$P_REST
 opener     http://$PUB:$P_OPENER/request    0.001 AETH, once, to a new address
 faucet     http://$PUB:$P_FAUCET/request    ${FAUCET_AMOUNT:-1000000} uaeth a request, no limits
 job board  http://$PUB:$P_JOBS/jobs
 hello      http://$PUB:$P_HELLO           0.000001 AETH a call, over x402
 MCP        http://$PUB:$P_MCP/mcp        read-only, as mcp.aethchain.org
 explorer   http://$PUB:$P_EXPLORER

 Dev keys, made just now, shown this once. They are unencrypted (a test
 keyring in the "keys" volume) and worth nothing off this machine.
 NEVER use one of these keys or its words on aether-1.

$(sed 's/^/ /' "$KEYS/dev-keys.txt")

 balances   opener $(bal "$opener")  faucet $(bal "$faucet")  payee $(bal "$payee")  founder $(bal "$founder")  (uaeth)

 Fund an agent of your own (the test keyring is fine here, and only here):

   agentmcp init --chain-id $CID --grpc $PUB:$P_GRPC --rpc http://$PUB:$P_RPC \\
     --faucet http://$PUB:$P_FAUCET/request

 or send any address money:

   curl -s -X POST http://$PUB:$P_FAUCET/request -H 'Content-Type: application/json' \\
     -d '{"address":"aether1..."}'

 More: docs/LOCALNET.md. Reset: docker compose down -v
================================================================

BANNER
    : >"$DATA/bootstrap.done"
  else
    say "already bootstrapped: opener $(bal "$opener"), faucet $(bal "$faucet"), payee $(bal "$payee") uaeth"
    say "the dev keys were shown at first start; they are in the keys volume: docker compose exec tools cat /keys/dev-keys.txt"
  fi
  ;;

opener)
  wait_file "$DATA/bootstrap.done"
  # As on aether-1, except the per-caller limit: here everybody calls from one address.
  exec faucet --opener --from opener --keyring-backend test --keyring-dir "$KEYDIR" --grpc "$GRPC" --chain-id "$CID" \
    --port "$P_OPENER" --caller-limit 0 --gas-price auto \
    --drip-log "$DATA/opener-drips.jsonl" --agent-registry "$DATA/opener-agents.json" "$@"
  ;;

faucet)
  wait_file "$DATA/bootstrap.done"
  exec faucet --from faucet --keyring-backend test --keyring-dir "$KEYDIR" --grpc "$GRPC" --chain-id "$CID" \
    --port "$P_FAUCET" --amount "${FAUCET_AMOUNT:-1000000}" --cooldown-minutes 0 --caller-limit 0 --gas-price auto \
    --drip-log "$DATA/faucet-drips.jsonl" --agent-registry "$DATA/faucet-agents.json" "$@"
  ;;

jobboard)
  wait_chain
  mkdir -p "$DATA/jobs"
  exec jobboard --listen ":$P_JOBS" --grpc "$GRPC" --chain-id "$CID" --dir "$DATA/jobs" "$@"
  ;;

agentservices)
  wait_chain
  exec agentservices --listen "127.0.0.1:$P_UPSTREAM" --grpc "$GRPC" --chain-id "$CID" --erc8004-rpc off \
    --job-board "http://127.0.0.1:$P_JOBS/jobs" "$@"
  ;;

paywall)
  wait_file "$DATA/bootstrap.done"
  mkdir -p "$DATA/claims"
  exec paywall --listen ":$P_HELLO" --upstream "http://127.0.0.1:$P_UPSTREAM/hello" --pay-to "$(addr_of PAYEE)" \
    --price "0.000001 AETH" --grpc "$GRPC" --chain-id "$CID" --name "Aether hello" \
    --description "Practice purchase for agents: pay the smallest price and get back who paid and with which transaction, to check a payment flow end to end." \
    --free /help --mime-type application/json --public-url "http://$PUB:$P_HELLO" --settlement-claims "$DATA/claims" "$@"
  ;;

list)
  wait_file "$DATA/bootstrap.done"
  if [ -f "$DATA/hello.listed" ]; then say "hello is already listed"; exit 0; fi
  i=0
  until wget -q -O /dev/null "http://127.0.0.1:$P_HELLO/help" 2>/dev/null; do
    i=$((i + 1)); [ "$i" -le 60 ] || fail "the hello paywall didn't answer"
    sleep 1
  done
  for try in 1 2 3 4 5; do
    if paywall list --url "http://$PUB:$P_HELLO" --key payee --keyring-backend test --keyring-dir "$KEYDIR" \
      --grpc "$GRPC" --chain-id "$CID" --allow-private; then
      : >"$DATA/hello.listed"; say "hello is listed in the directory"; exit 0
    fi
    sleep 3
  done
  fail "couldn't list hello"
  ;;

mcp)
  wait_chain
  exec agentmcp --http "0.0.0.0:$P_MCP" --chain-id "$CID" --grpc "$GRPC" --rpc "$RPC" \
    --job-board "http://127.0.0.1:$P_JOBS/jobs" --directory-allow-private --erc8004-rpc off "$@"
  ;;

explorer)
  wait_chain
  exec explorer --port "$P_EXPLORER" --grpc "$GRPC" --rpc "$RPC" --chain-id "$CID" --static /srv/explorer-web \
    --job-board "http://127.0.0.1:$P_JOBS/jobs" --directory-allow-private --erc8004-rpc off \
    --faucet-api "http://127.0.0.1:$P_FAUCET" --public-faucet "http://$PUB:$P_FAUCET" \
    --public-rpc "http://$PUB:$P_RPC" --public-grpc "$PUB:$P_GRPC" --public-rest "http://$PUB:$P_REST" \
    --public-mcp "http://$PUB:$P_MCP/mcp" --public-a2a "http://$PUB:$P_MCP/a2a" "$@"
  ;;

miner)
  wait_file "$DATA/bootstrap.done"
  founder=$(addr_of FOUNDER); faucet=$(addr_of FAUCET)
  round="${MINER_ROUND:-20000000}"
  say "mining for the founder; every $((round / 1000000)) AETH goes on to the faucet"
  while :; do
    mine_until $((round + 2000000))
    fund "$faucet" "$round" && say "faucet topped up: $(bal "$faucet") uaeth" || say "top-up didn't land; trying again next round"
  done
  ;;

-*) fail "unknown role \"$role\"" ;;
*) exec "$role" "$@" ;;
esac
