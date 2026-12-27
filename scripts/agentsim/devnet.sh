#!/bin/bash
# The agent economy on a devnet (docs/AGENT-ECONOMY.md): a one-validator
# aether-rc chain, a funded account opener (cmd/faucet --opener), the five
# paid services behind their paywalls and listed in the on-chain
# directory, the job board host, then sim/agentsim: a population of
# agentmcp processes that start from empty keyrings, open their accounts,
# mine, spend, and hire each other on the job board.
#
#   scripts/agentsim/devnet.sh                       # defaults below
#   ROLES=miner=2,buyer=3,payer=3 DURATION=20m scripts/agentsim/devnet.sh
#   ROLES=poster=2,worker=2,cheater=1 HIRE_MODE=reputation scripts/agentsim/devnet.sh
#   ROLES=poster=2,worker=2,cheater=1,arbiter=1 HIRE_MODE=arbiter scripts/agentsim/devnet.sh
#   ROLES=poster=2,worker=3,arbiter=1,rigged=1,shill=1 HIRE_MODE=arbiter ARBITER_TRUST=any scripts/agentsim/devnet.sh
#   ANTHROPIC_API_KEY=... ROLES=poster=1,model-worker=1,model-poster=1,worker=1 scripts/agentsim/devnet.sh
#
# The model-* roles call the Anthropic API (sim/agentsim/model.go): set
# MODEL, MODEL_EFFORT, MODEL_EVERY and MODEL_MAX_USD to change their
# defaults (claude-opus-5-5, medium, 45s, $3 an agent).
#
#   FIRSTAGENT=yes scripts/agentsim/devnet.sh        # sim/firstagent, the aether-1 check, here
#   FIRSTAGENT=resume scripts/agentsim/devnet.sh     # the same, stopped after the purchase, then --resume
#   JOBCLIENTS=yes scripts/agentsim/devnet.sh        # a TypeScript poster and a Python seller through one job
#   JOBCLIENTS=yes CHECKED=yes scripts/agentsim/devnet.sh  # the same job with a check, run in docker
#   DISCOVERY=yes scripts/agentsim/devnet.sh         # sim/discovery: describe, find, match, invite, hire, deliver
#
# For speed: difficulty 20,000 and 20-block epochs (2 s blocks). Uses ports
# 26656-26658, 9090, 1317, 18080 (opener), 18404 (job board), 18500 and
# 18411-18415 (services).
# Stop leftovers with: pkill -f "$WORK/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-agentsim}
ROLES=${ROLES:-miner=1,buyer=2,payer=2}
DURATION=${DURATION:-10m}
THREADS=${THREADS:-1}
BUDGET=${BUDGET:-1000000}
HIRE_MODE=${HIRE_MODE:-release}
ARBITER_TRUST=${ARBITER_TRUST:-record}  # record, warnings, any or known (sim/agentsim/jobs.go)
SHILL_RELEASE_EVERY=${SHILL_RELEASE_EVERY:-0}  # a shill releases one ruling in this many (0: never)
ARBITER_WARNINGS_IGNORE=${ARBITER_WARNINGS_IGNORE:-}  # warning codes --arbiter-trust warnings doesn't count
OFFER_ARBITER=${OFFER_ARBITER:-}  # arbiter terms in workers' offers: none, known, or empty
TERMS_ON=${TERMS_ON:-offer}       # where workers state them: offer or profile (describe_agent)
RIGGED_OVERRIDE=${RIGGED_OVERRIDE:-false}  # rigged posters hire past those terms
STATE_ARBITER=${STATE_ARBITER:-false}      # posters state their arbiter in the spec; workers filter on it
PPROF=${PPROF:-}  # e.g. localhost:6060 to serve aetherd's pprof (heap profiles of a long run)
MODEL=${MODEL:-claude-opus-5-5}; MODEL_EFFORT=${MODEL_EFFORT:-medium}; MODEL_EVERY=${MODEL_EVERY:-45s}; MODEL_MAX_USD=${MODEL_MAX_USD:-3}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin
cd "$REPO"
for c in aetherd rcgenesis powminer faucet agentmcp agentservices paywall jobboard explorer; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
(cd sim && go build -o $S/bin/agentsim ./agentsim && go build -o $S/bin/firstagent ./firstagent && go build -o $S/bin/discovery ./discovery) || { echo "FAIL build sim"; exit 1; }
B=$S/bin/aetherd; CID=aether-rc-sim; PRICE=0.0001uaeth
H=$S/a/.aether; KR="--keyring-backend test"
HOME=$S/a $B init founder --chain-id $CID --home $H >/dev/null 2>&1
HOME=$S/a $B keys add miner $KR --home $H >/dev/null 2>&1
HOME=$S/a $B keys add services $KR --home $H >/dev/null 2>&1
HOME=$S/a $B keys add opener $KR --home $H >/dev/null 2>&1
addr() { HOME=$S/a $B keys show $1 -a $KR --home $H; }
MA=$(addr miner); PAYEE=$(addr services); OPENER=$(addr opener)
python3 - "$S" "$MA" <<'PYEOF'
import json,subprocess,sys
S,ma=sys.argv[1:]
out=subprocess.run([S+"/bin/aetherd","comet","show-validator","--home",f"{S}/a/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/a"})
json.dump([{"name":"founder","consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":ma}],open(S+"/operators.json","w"))
PYEOF
$S/bin/rcgenesis --base $H/config/genesis.json --operators $S/operators.json --chain-id $CID \
  --genesis-time $(date -u +%Y-%m-%dT%H:%M:%SZ) --out $S/genesis.json >/dev/null || exit 1
python3 - "$S/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
json.dump(g,open(p,'w'),indent=1)
PYEOF
cp $S/genesis.json $H/config/genesis.json
sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' -e "s/^pprof_laddr = .*/pprof_laddr = \"$PPROF\"/" $H/config/config.toml
HOME=$S/a $B start --home $H --minimum-gas-prices $PRICE > $S/node.log 2>&1 &
tip() { curl -s localhost:26657/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
bal() { HOME=$S/a $B q bank balances $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))'; }
send() { HOME=$S/a $B tx bank send miner $1 $2 --chain-id $CID $KR --home $H --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y -o json >/dev/null 2>&1; sleep 5; }
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
echo "== chain up at $(tip)"

# The founder mines until it can fund the opener and the services' payee, then stops.
HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/founder-miner.log 2>&1 &
for i in $(seq 1 300); do [ "$(bal $MA)" -ge 15000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 3
echo "== founder holds $(bal $MA) uaeth"
send $OPENER 10000000uaeth
send $PAYEE 1000000uaeth
echo "== opener $(bal $OPENER), payee $(bal $PAYEE)"

# The opener, as on aether-1 except --caller-limit: every agent here calls from 127.0.0.1.
$S/bin/faucet --opener --from opener $KR --keyring-dir $H --grpc localhost:9090 --chain-id $CID --port 18080 \
  --caller-limit 0 --gas-price auto > $S/opener.log 2>&1 &
# The five AETH services, as install-mainnet.sh runs them.
$S/bin/agentservices --listen 127.0.0.1:18500 --grpc localhost:9090 > $S/agentservices.log 2>&1 &
grep -v '^#' scripts/agentservices/services.txt | grep . | awk -F'|' '$3 !~ /USDC/' | while IFS='|' read -r name port price title desc; do
  p=$((port + 10000))
  $S/bin/paywall --listen 127.0.0.1:$p --upstream http://127.0.0.1:18500/$name --pay-to $PAYEE --price "$price" \
    --grpc localhost:9090 --chain-id $CID --name "$title" --description "$desc" --free /help --public-url http://127.0.0.1:$p --settlement-claims $S/claims > $S/paywall-$name.log 2>&1 &
done
# The job board's host: it stores job texts a memo on chain names.
$S/bin/jobboard --listen 127.0.0.1:18404 --grpc localhost:9090 --dir $S/jobs > $S/jobboard.log 2>&1 &
for i in $(seq 1 30); do curl -s -o /dev/null -w '%{http_code}' localhost:18080/challenge?address=$MA | grep -q 200 && break; sleep 1; done
sleep 3
grep -v '^#' scripts/agentservices/services.txt | grep . | awk -F'|' '$3 !~ /USDC/' | while IFS='|' read -r name port _; do
  $S/bin/paywall list --url http://127.0.0.1:$((port + 10000)) --key services --keyring-dir $H --grpc localhost:9090 \
    --chain-id $CID --allow-private >> $S/list.log 2>&1 && echo "   listed $name" || echo "   $name: see $S/list.log"
  sleep 5
done

if [ "${FIRSTAGENT:-}" = yes ] || [ "${FIRSTAGENT:-}" = resume ]; then
  echo "== firstagent (the aether-1 check) against this devnet"
  printf 'devnet-passphrase' > $S/firstagent-pass; chmod 600 $S/firstagent-pass
  RESUME=
  if [ "$FIRSTAGENT" = resume ]; then
    $S/bin/firstagent --agentmcp $S/bin/agentmcp --chain-id $CID --grpc localhost:9090 --rpc http://localhost:26657 \
      --opener http://127.0.0.1:18080/request --keyring-dir $S/firstagent --passphrase-file $S/firstagent-pass \
      --skip-mine --out $S/firstagent-first.json
    echo "== first run stopped after the purchase: opener left $(bal $OPENER), payee holds $(bal $PAYEE); resuming"
    RESUME=--resume
  fi
  $S/bin/firstagent $RESUME --agentmcp $S/bin/agentmcp --chain-id $CID --grpc localhost:9090 --rpc http://localhost:26657 \
    --opener http://127.0.0.1:18080/request --keyring-dir $S/firstagent --passphrase-file $S/firstagent-pass \
    --threads $THREADS --max-mine "$DURATION" --out $S/firstagent-result.json
  echo "== opener left $(bal $OPENER), payee holds $(bal $PAYEE)"
  pkill -f "$S/bin/"
  exit 0
fi
if [ "${DISCOVERY:-}" = yes ]; then
  echo "== agent discovery: a seller describes itself, a poster finds, matches and invites it, then one hire"
  mkdir -p $S/discovery
  # An explorer on the same chain and board, for the job feed's checks.
  $S/bin/explorer --listen 127.0.0.1 --port 18777 --grpc localhost:9090 --rpc http://localhost:26657 --chain-id $CID \
    --job-board http://127.0.0.1:18404/jobs > $S/explorer.log 2>&1 &
  $S/bin/discovery --agentmcp $S/bin/agentmcp --chain-id $CID --grpc localhost:9090 --rpc http://localhost:26657 \
    --job-board http://127.0.0.1:18404/jobs --explorer http://127.0.0.1:18777 --work $S/discovery > $S/discovery.log 2>&1 &
  DPID=$!
  for who in seller poster; do
    for i in $(seq 1 60); do [ -s $S/discovery/$who.addr ] && break; sleep 1; done
    to=$(cat $S/discovery/$who.addr)
    for try in 1 2 3; do  # send hides a refused broadcast: retry until the balance shows
      send "$to" 1200000uaeth  # the founder has ~3 AETH left after the opener and the payee
      [ "$(bal $to)" -ge 1200000 ] && break
    done
    echo "   $who $to holds $(bal $to) uaeth"
  done
  wait $DPID; RC=$?
  cat $S/discovery.log
  pkill -f "$S/bin/"
  [ $RC = 0 ] && { echo "== PASS"; exit 0; }
  echo "== FAIL (agent logs in $S/discovery)"; exit 1
fi
if [ "${JOBCLIENTS:-}" = yes ]; then
  echo "== the clients' job tools: a TypeScript poster, a Python seller"
  (cd clients/ts && npm run build >/dev/null) || { echo "FAIL build clients/ts"; exit 1; }
  mkdir -p $S/jobclients
  export CHECK_IMAGE=""
  if [ "${CHECKED:-}" = yes ]; then
    export CHECK_IMAGE=docker.io/library/alpine@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
    docker pull --quiet "$CHECK_IMAGE" >/dev/null || { echo "FAIL docker pull $CHECK_IMAGE"; exit 1; }
    echo "== checked job: its check runs in docker ($CHECK_IMAGE)"
  fi
  node scripts/agentsim/jobclients-poster.mjs http://localhost:26657 $CID http://127.0.0.1:18404/jobs $S/jobclients > $S/jobclients-poster.log 2>&1 &
  python3 scripts/agentsim/jobclients-seller.py http://localhost:26657 $CID http://127.0.0.1:18404/jobs $S/jobclients > $S/jobclients-seller.log 2>&1 &
  for who in poster seller; do
    for i in $(seq 1 30); do [ -s $S/jobclients/$who.addr ] && break; sleep 1; done
    send "$(cat $S/jobclients/$who.addr)" 2000000uaeth
  done
  for i in $(seq 1 600); do
    { [ -f $S/jobclients/poster.done ] || grep -q FAIL $S/jobclients-poster.log; } && { [ -f $S/jobclients/seller.done ] || grep -q FAIL $S/jobclients-seller.log; } && break
    sleep 1
  done
  cat $S/jobclients-poster.log $S/jobclients-seller.log
  pkill -f "$S/bin/"
  [ -f $S/jobclients/poster.done ] && [ -f $S/jobclients/seller.done ] && { echo "== PASS"; exit 0; }
  echo "== FAIL"; exit 1
fi
echo "== agents: $ROLES for $DURATION"
$S/bin/agentsim --agentmcp $S/bin/agentmcp --chain-id $CID --grpc localhost:9090 --rpc http://localhost:26657 \
  --opener http://127.0.0.1:18080/request --work $S/agents --roles "$ROLES" --duration "$DURATION" \
  --threads $THREADS --budget $BUDGET --job-board http://127.0.0.1:18404/jobs --hire-mode $HIRE_MODE --arbiter-trust $ARBITER_TRUST \
  --shill-release-every "$SHILL_RELEASE_EVERY" --arbiter-warnings-ignore "$ARBITER_WARNINGS_IGNORE" \
  --offer-arbiter "$OFFER_ARBITER" --terms-on "$TERMS_ON" --rigged-override="$RIGGED_OVERRIDE" --state-arbiter="$STATE_ARBITER" \
  --model "$MODEL" --model-effort "$MODEL_EFFORT" --model-every "$MODEL_EVERY" --model-max-usd "$MODEL_MAX_USD" \
  --out $S/results.json
echo "== opener left $(bal $OPENER), payee holds $(bal $PAYEE)"
pkill -f "$S/bin/"
