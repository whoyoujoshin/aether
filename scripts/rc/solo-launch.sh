#!/bin/bash
# A solo launch on an aether-rc devnet (docs/SOLO-LAUNCH.md): the founder
# (A) is the only genesis validator and mines lightly. Three miners (B, C,
# D), nodes that weren't in genesis, are opened by the founder (1 AETH
# each), register their own consensus keys and mine at the same duty. We
# expect the chain to run on A alone, each newcomer to gain power through
# the seat rule (at most 10 points an epoch), and the spread lock to
# refuse a treasury spend until four validators are seated and none holds
# over a third, then to accept it. Once the three are mining, the founder
# turns its duty down to 0.05, so the set can spread.
# For speed only: difficulty 20,000 and 20-block epochs (2 s blocks).
# Takes about 30 minutes on 4 cores, and uses ports 26157-26358,
# 26656-26658, 9090-9390 and 1317-1417.
#
#   scripts/rc/solo-launch.sh            # work dir: $TMPDIR/aether-solo
#   WORK=/some/dir scripts/rc/solo-launch.sh
#
# Stop leftovers with: pkill -f "aether-solo/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-solo}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin
cd "$REPO"
for c in aetherd rcgenesis powminer validatorkeygen; do go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }; done
B=$S/bin/aetherd; CID=aether-rc-solo; PRICE=0.0005uaeth
OPS="a b c d"

for op in $OPS; do
  H=$S/$op/.aether
  HOME=$S/$op $B init $op --chain-id $CID --home $H >/dev/null 2>&1
  HOME=$S/$op $B keys add miner --keyring-backend test --home $H >/dev/null 2>&1
  HOME=$S/$op $B keys show miner -a --keyring-backend test --home $H > $S/m$op
done
MA=$(cat $S/ma)
python3 - "$S" "$MA" <<'PYEOF'
import json,subprocess,sys
S,ma=sys.argv[1:]
out=subprocess.run([S+"/bin/aetherd","comet","show-validator","--home",f"{S}/a/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/a"})
json.dump([{"name":"founder","consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":ma}],open(S+"/operators.json","w"),indent=1)
PYEOF
GT=$(date -u +%Y-%m-%dT%H:%M:%SZ)
$S/bin/rcgenesis --base $S/a/.aether/config/genesis.json --operators $S/operators.json --chain-id $CID --genesis-time $GT --out $S/genesis.json || exit 1
python3 - "$S/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
json.dump(g,open(p,'w'),indent=1)
PYEOF
for op in $OPS; do cp $S/genesis.json $S/$op/.aether/config/genesis.json; done

# Ports: A on the defaults, B +100, C +200, D +300.
off() { case $1 in a) echo 0;; b) echo 1;; c) echo 2;; d) echo 3;; esac; }
for op in $OPS; do sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' -e 's/^addr_book_strict = .*/addr_book_strict = false/' -e 's/^allow_duplicate_ip = .*/allow_duplicate_ip = true/' $S/$op/.aether/config/config.toml; done
IDA=$(HOME=$S/a $B comet show-node-id --home $S/a/.aether 2>&1 | tail -1)
for op in b c d; do
  o=$(off $op); C=$S/$op/.aether/config
  sed -i -e "s#laddr = \"tcp://127.0.0.1:26657\"#laddr = \"tcp://127.0.0.1:26${o}57\"#" -e "s#laddr = \"tcp://0.0.0.0:26656\"#laddr = \"tcp://0.0.0.0:26${o}56\"#" -e "s#^proxy_app = .*#proxy_app = \"tcp://127.0.0.1:26${o}58\"#" \
    -e "s#^persistent_peers = .*#persistent_peers = \"$IDA@127.0.0.1:26656\"#" $C/config.toml
  sed -i -e "s#address = \"localhost:9090\"#address = \"localhost:9${o}90\"#" -e "s#address = \"0.0.0.0:9090\"#address = \"0.0.0.0:9${o}90\"#" -e "s#address = \"tcp://localhost:1317\"#address = \"tcp://localhost:1${o}17\"#" -e "s#address = \"tcp://0.0.0.0:1317\"#address = \"tcp://0.0.0.0:1${o}17\"#" $C/app.toml
done
for op in $OPS; do HOME=$S/$op $B start --home $S/$op/.aether --minimum-gas-prices $PRICE > $S/$op.log 2>&1 & done

rpcp() { case $1 in a) echo 26657;; *) echo 26$(off $1)57;; esac; }
grpcp() { echo 9$(off $1)90; }
tip() { curl -s localhost:26657/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
vals() { python3 - <<'PYEOF' 2>/dev/null
import json,urllib.request
v=json.load(urllib.request.urlopen("http://localhost:26657/validators?per_page=50"))["result"]
t=sum(int(x["voting_power"]) for x in v["validators"])
print(v["block_height"], len(v["validators"]), "validators:", " ".join("%s=%.1f%%"%(x["address"][:6],100*int(x["voting_power"])/t) for x in v["validators"]))
PYEOF
}
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
echo "tip $(tip), the founder alone: $(vals)"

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
DEPOSIT=5000000
bal() { HOME=$S/a $B q bank balances $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))'; }
# propose: a 1 uaeth treasury spend from the founder; prints the CheckTx/DeliverTx code and log.
# The founder's powminer signs its finds from the same account, so a find
# waiting in the mempool can take the sequence the CLI just read ("account
# sequence mismatch", SDK code 32). That's the race, not the lock: retry.
propose() {
  local r i
  for i in 1 2 3 4 5; do
    r=$(HOME=$S/a $B tx governance submit-proposal $MA 1 $DEPOSIT --from miner --chain-id $CID --keyring-backend test --home $S/a/.aether \
      --node tcp://localhost:26657 --fees 200uaeth --gas 400000 -y -o json 2>&1)
    case $r in *"account sequence mismatch"*) echo "sequence race with the founder's miner, retrying ($i)"; sleep 3;; *) break;; esac
  done
  local h; h=$(echo "$r" | python3 -c 'import json,sys
try: r=json.loads(sys.stdin.read()); print(r.get("txhash","")) if r.get("code",0)==0 else print("CHECKTX", r.get("code"), r.get("raw_log","")[:160])
except Exception: print("CHECKTX not json")')
  case $h in CHECKTX*) echo "$h"; return;; esac
  sleep 6
  HOME=$S/a $B q tx $h --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys
r=json.load(sys.stdin); print("code", r.get("code"), r.get("raw_log","")[:200])'
}

# The founder mines and takes its genesis seat over.
mine a 0.25
# A proposal carries an initial deposit, and one find (4.25 AETH) is less than
# it. The founder mines the deposit before it registers: once its miner holds
# a seat, its rewards fill the validator bond (up to the 1,000 AETH floor)
# instead of its balance. A refused proposal takes no deposit, so it keeps it.
for i in $(seq 1 300); do [ "$(bal $MA)" -gt $((DEPOSIT + 100000)) ] && break; sleep 2; done
echo "founder balance $(bal $MA)"
[ "$(bal $MA)" -gt $((DEPOSIT + 100000)) ] || { echo "FAIL the founder didn't mine the deposit in 10 minutes"; exit 1; }
register a
echo "tip $(tip): $(vals)"
echo "--- a treasury spend with the founder alone (expect governance code 13, the spread lock)"
propose

# Three miners join: the founder opens each account, then each registers and mines.
for op in b c d; do
  # The founder's miner signs from the same account, so the send can lose the
  # sequence to a find: send again until the account exists.
  for i in 1 2 3 4 5 6; do
    HOME=$S/a $B tx bank send miner $(cat $S/m$op) 10000uaeth --chain-id $CID --keyring-backend test --home $S/a/.aether --node tcp://localhost:26657 --fees 200uaeth --gas 400000 -y -o json >/dev/null 2>&1
    sleep 6; [ "$(bal $(cat $S/m$op))" -gt 0 ] && break
  done
  echo "$op account opened: $(bal $(cat $S/m$op)) uaeth"
  [ "$(bal $(cat $S/m$op))" -gt 0 ] || { echo "FAIL: $op's account was never opened"; exit 1; }
  register $op
  mine $op 0.25
done
# The founder started first and gets a bigger share of the shared cores,
# so on one machine it would hold ~40% of the work and the lock (rightly)
# stays shut. Turn its duty down so the set can spread.
pkill -f "powminer --miner $MA"; sleep 1; mine a 0.05

spread() { python3 - <<'PYEOF' 2>/dev/null
import json,urllib.request
v=json.load(urllib.request.urlopen("http://localhost:26657/validators?per_page=50"))["result"]["validators"]
p=[int(x["voting_power"]) for x in v]; t=sum(p)
print("yes" if len(p)>=4 and max(p)*3<=t else "no")
PYEOF
}
for i in $(seq 1 60); do
  sleep 20; echo "tip $(tip): $(vals)"
  [ "$(spread)" = yes ] && break
done
echo "founder balance $(bal $MA)"
[ "$(spread)" = yes ] || { echo "FAIL: the set never spread (four validators, none over a third)"; exit 1; }
echo "--- a treasury spend once the set is spread (expect code 0)"
# Epochs are 20 blocks here, so a boundary can move the set between the look
# above and the proposal's block. If the lock refuses and the set is spread
# when we look again, that was the boundary: try again.
for i in 1 2 3 4; do
  r=$(propose)
  case $(echo "$r" | tail -1) in
    "code 13"*) echo "set moved at a boundary, retrying ($i): $r"
      for j in $(seq 1 30); do sleep 10; [ "$(spread)" = yes ] && break; done;;
    *) break;;
  esac
done
echo "$r"
echo "The devnet keeps running; stop it with: pkill -f \"$S/bin/\""
