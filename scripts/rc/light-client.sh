#!/bin/bash
# A devnet for the light client (docs/LIGHT-CLIENT.md): three validators
# whose voting power moves across epoch boundaries, as on aether-1, with
# real signed headers and real state proofs to check.
#
# Operators A and B are genesis validators (cmd/rcgenesis); they register
# their keys and mine lightly. C, a node that wasn't in genesis, registers
# its own consensus key and mines flat out, so it enters the set at 10%
# and gains up to 10 points per epoch while A and B fall. For speed only:
# difficulty 20,000, 20-block epochs and 1 s blocks.
#
# Accounts for the state proofs: the miners (accounts with a key stored),
# "idle" (paid, never signed: no key stored), "absent" (never heard of),
# "rot" (a key rotation scheduled: a rotation record) and the treasury (a
# module account).
#
# Then, against node A's RPC:
#   - the TypeScript and Python light clients start from one trusted
#     header, follow the chain across the boundaries and check balances
#     and account keys against the app hash (clients/ts/test/live,
#     clients/python/tests/live_light_client.py);
#   - with RECORD=yes, the devnet half of clients/testdata/lightclient.json
#     is recorded again (headers, commits, validator sets and proofs).
#
# Takes about 6 minutes on 4 cores, and uses ports 26157-26258,
# 26656-26658, 9090, 9190, 9290 and 1317-1417.
#
#   scripts/rc/light-client.sh               # work dir: $TMPDIR/aether-lightclient
#   RECORD=yes scripts/rc/light-client.sh    # also rewrite the recorded vectors
#   KEEP=yes scripts/rc/light-client.sh      # leave the devnet running afterwards
#
# Stop leftovers with: pkill -f "aether-lightclient/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-lightclient}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin
cd "$REPO"
for c in aetherd rcgenesis powminer validatorkeygen wallet; do go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }; done
B=$S/bin/aetherd; CID=aether-rc-light; PRICE=0.0005uaeth

for op in a b c; do
  H=$S/$op/.aether
  HOME=$S/$op $B init $op --chain-id $CID --home $H >/dev/null 2>&1
  HOME=$S/$op $B keys add miner --keyring-backend test --home $H >/dev/null 2>&1
  HOME=$S/$op $B keys show miner -a --keyring-backend test --home $H > $S/m$op
done
# Two more accounts for the proofs: one that is paid and never signs (an
# account with no key stored), and one the chain never hears of.
for k in idle absent; do
  HOME=$S/a $B keys add $k --keyring-backend test --home $S/a/.aether >/dev/null 2>&1
  HOME=$S/a $B keys show $k -a --keyring-backend test --home $S/a/.aether > $S/$k
done
MA=$(cat $S/ma); MB=$(cat $S/mb); MC=$(cat $S/mc); IDLE=$(cat $S/idle); ABSENT=$(cat $S/absent)
python3 - "$S" "$MA" "$MB" <<'PYEOF'
import json,subprocess,sys
S,ma,mb=sys.argv[1:]
ops=[]
for op,m in (("a",ma),("b",mb)):
    out=subprocess.run([S+"/bin/aetherd","comet","show-validator","--home",f"{S}/{op}/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/{op}"})
    ops.append({"name":"operator-"+op,"consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":m})
json.dump(ops,open(S+"/operators.json","w"),indent=1)
PYEOF
GT=$(date -u +%Y-%m-%dT%H:%M:%SZ)
$S/bin/rcgenesis --base $S/a/.aether/config/genesis.json --operators $S/operators.json --chain-id $CID --genesis-time $GT --out $S/genesis.json >/dev/null || exit 1
python3 - "$S/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
json.dump(g,open(p,'w'),indent=1)
PYEOF
for op in a b c; do cp $S/genesis.json $S/$op/.aether/config/genesis.json; done

# Ports: A on the defaults, B +100, C +200.
for op in a b c; do sed -i -e 's/^timeout_commit = .*/timeout_commit = "1s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' -e 's/^addr_book_strict = .*/addr_book_strict = false/' -e 's/^allow_duplicate_ip = .*/allow_duplicate_ip = true/' $S/$op/.aether/config/config.toml; done
IDA=$(HOME=$S/a $B comet show-node-id --home $S/a/.aether 2>&1 | tail -1)
for op in b c; do
  case $op in b) o=1;; c) o=2;; esac
  C=$S/$op/.aether/config
  sed -i -e "s#laddr = \"tcp://127.0.0.1:26657\"#laddr = \"tcp://127.0.0.1:26${o}57\"#" -e "s#laddr = \"tcp://0.0.0.0:26656\"#laddr = \"tcp://0.0.0.0:26${o}56\"#" -e "s#^proxy_app = .*#proxy_app = \"tcp://127.0.0.1:26${o}58\"#" \
    -e "s#^persistent_peers = .*#persistent_peers = \"$IDA@127.0.0.1:26656\"#" $C/config.toml
  sed -i -e "s#address = \"localhost:9090\"#address = \"localhost:9${o}90\"#" -e "s#address = \"0.0.0.0:9090\"#address = \"0.0.0.0:9${o}90\"#" -e "s#address = \"tcp://localhost:1317\"#address = \"tcp://localhost:1${o}17\"#" -e "s#address = \"tcp://0.0.0.0:1317\"#address = \"tcp://0.0.0.0:1${o}17\"#" $C/app.toml
done
for op in a b c; do HOME=$S/$op $B start --home $S/$op/.aether --minimum-gas-prices $PRICE > $S/$op.log 2>&1 & done

RPC=http://127.0.0.1:26657
tip() { curl -s $RPC/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
vals() { python3 - <<'PYEOF' 2>/dev/null
import json,urllib.request
v=json.load(urllib.request.urlopen("http://127.0.0.1:26657/validators?per_page=50"))["result"]
t=sum(int(x["voting_power"]) for x in v["validators"])
print(v["block_height"], " ".join("%s=%.1f%%"%(x["address"][:6],100*int(x["voting_power"])/t) for x in v["validators"]))
PYEOF
}
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
echo "tip $(tip): $(vals)"

rpcp() { case $1 in a) echo 26657;; b) echo 26157;; c) echo 26257;; esac; }
grpcp() { case $1 in a) echo 9090;; b) echo 9190;; c) echo 9290;; esac; }
mine() { # op duty
  local op=$1
  HOME=$S/$op nohup $S/bin/powminer --miner $(cat $S/m$op) --from miner --keyring-backend test --chain-id $CID \
    --rpc http://127.0.0.1:$(rpcp $op) --grpc localhost:$(grpcp $op) --auto-submit --loop --fees 0uaeth --duty $2 > $S/miner-$op.log 2>&1 &
}
register() { # op
  local op=$1
  local cmd; cmd=$($S/bin/validatorkeygen --miner $(cat $S/m$op) --home $S/$op/.aether --chain-id $CID --fees 200uaeth --keyring-backend test | grep '^aetherd tx pow register')
  cmd=${cmd#aetherd }
  HOME=$S/$op $B ${cmd} --node tcp://127.0.0.1:$(rpcp $op) --gas 400000 -o json 2>&1 | python3 -c 'import json,sys
try: r=json.loads(sys.stdin.read()); print("register code", r.get("code"), r.get("raw_log","")[:120])
except Exception as e: print("register: not json")'
}
bal() { HOME=$S/a $B q bank balances $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))'; }
send() { # to amount
  HOME=$S/a $B tx bank send miner $1 $2 --chain-id $CID --keyring-backend test --home $S/a/.aether --node tcp://localhost:26657 --fees 200uaeth --gas 400000 -y -o json >/dev/null 2>&1
  sleep 4
}

# A and B: mine lightly, register once they have a reward.
mine a 0.25; mine b 0.25
for op in a b; do
  for i in $(seq 1 120); do [ "$(bal $(cat $S/m$op))" -gt 1000 ] && break; sleep 2; done
  echo "$op balance $(bal $(cat $S/m$op))"; register $op
done
sleep 20
echo "tip $(tip) after A and B registered: $(vals)"

# The idle account is paid and never signs; C is opened, registers and mines flat out.
send $IDLE 250000uaeth
send $MC 1000000uaeth
echo "idle $(bal $IDLE) uaeth, C $(bal $MC) uaeth"
# An account that schedules a change of its key (cmd/wallet), for the rotation record.
WAL="$S/bin/wallet --keyring-dir $S/rot --keyring-backend test --chain-id $CID --grpc localhost:9090"
$WAL create rot >/dev/null 2>&1; $WAL create rotnext >/dev/null 2>&1
ROT=$($WAL list | awk '$1=="rot"{print $2}')
send $ROT 500000uaeth
$WAL rotate-key rot rotnext 2>&1 | tail -1
# The treasury's module account: the same address on every chain.
TREASURY=aether1vmafl8f3s6uuzwnxkqz0eza47v6ecn0tdhs46k
ACCOUNTS="$MA,$MC,$IDLE,$ABSENT,$ROT,$TREASURY"
register c
FROM=$(tip)
mine c 1
echo "C mining from tip $FROM"
SPAN=${SPAN:-70}
while [ "$(tip)" -lt $((FROM + SPAN + 2)) ]; do sleep 10; echo "tip $(tip): $(vals)"; done
TO=$((FROM + SPAN))

FAIL=0
if [ "${RECORD:-}" = yes ]; then
  echo "--- recording heights $FROM..$TO into clients/testdata/lightclient.json"
  go test ./clients/vectors -run TestLightClientVectors -count=1 -update-vectors \
    -lightclient-rpc $RPC -lightclient-from $FROM -lightclient-to $TO \
    -lightclient-accounts "$ACCOUNTS" || FAIL=1
fi
if [ "${CHECK:-yes}" = yes ]; then
  echo "--- TypeScript light client against the devnet"
  (cd clients/ts && npx tsc -p . && LIGHT_RPC=$RPC LIGHT_CHAIN=$CID LIGHT_FROM=$FROM LIGHT_ACCOUNTS="$ACCOUNTS" node dist/test/live/lightClientLive.js) || FAIL=1
  echo "--- Python light client against the devnet"
  (cd clients/python && LIGHT_RPC=$RPC LIGHT_CHAIN=$CID LIGHT_FROM=$FROM LIGHT_ACCOUNTS="$ACCOUNTS" python3 tests/live_light_client.py) || FAIL=1
fi
if [ "${KEEP:-}" = yes ]; then
  echo "The devnet keeps running (heights $FROM..$TO, accounts $ACCOUNTS); stop it with: pkill -f \"$S/bin/\""
else
  pkill -f "$S/bin/" 2>/dev/null
fi
[ $FAIL = 0 ] && echo "PASS" || { echo "FAIL"; exit 1; }
