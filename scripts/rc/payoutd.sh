#!/bin/bash
# The payout helper (cmd/payoutd, docs/PAYOUTD.md) against a real node: a
# one-validator aether-rc chain, the payout key made by `payoutd
# init-key` in an encrypted file keyring opened from a credential-style
# passphrase file, and a pool's calls made as JSON-RPC over HTTP.
#
#   1. getbalance, validateaddress (a 32-byte address valid, a 20-byte one not)
#   2. sendmany to 3 miners: one MsgMultiSend with 3 outputs, the memo,
#      each miner paid exactly, gettransaction confirms it
#   3. the same sendmany again, and again after a restart: the same txid,
#      nothing paid twice
#   4. refusals: a 20-byte address, over --max-per-send, a fraction of a uaeth
#   5. 50 recipients in one send, with the gas it used
#
#   scripts/rc/payoutd.sh
#
# Uses ports 26656-26658, 9090 and 8337. Stop leftovers with:
# pkill -f "$WORK/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-payoutd}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin $S/creds
cd "$REPO"
for c in aetherd rcgenesis powminer payoutd; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
fail() { echo "FAIL: $*"; tail -20 $S/payoutd.log 2>/dev/null; pkill -f "$S/bin/"; exit 1; }
B=$S/bin/aetherd; CID=aether-rc-payout; PRICE=0.0001uaeth
H=$S/a/.aether; KR="--keyring-backend test"

HOME=$S/a $B init founder --chain-id $CID --home $H >/dev/null 2>&1
HOME=$S/a $B keys add miner $KR --home $H >/dev/null 2>&1
MA=$(HOME=$S/a $B keys show miner -a $KR --home $H)
for r in r1 r2 r3; do HOME=$S/a $B keys add $r $KR --home $H >/dev/null 2>&1; done
R1=$(HOME=$S/a $B keys show r1 -a $KR --home $H); R2=$(HOME=$S/a $B keys show r2 -a $KR --home $H); R3=$(HOME=$S/a $B keys show r3 -a $KR --home $H)
python3 - "$S" "$MA" <<'PYEOF'
import json,subprocess,sys
S,ma=sys.argv[1:]
out=subprocess.run([S+"/bin/aetherd","comet","show-validator","--home",f"{S}/a/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/a"})
json.dump([{"name":"founder","consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":ma}],open(S+"/operators.json","w"))
PYEOF
$S/bin/rcgenesis --base $H/config/genesis.json --operators $S/operators.json --chain-id $CID \
  --genesis-time $(date -u +%Y-%m-%dT%H:%M:%SZ) --out $S/genesis.json >/dev/null || fail rcgenesis
python3 - "$S/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
json.dump(g,open(p,'w'),indent=1)
PYEOF
cp $S/genesis.json $H/config/genesis.json
sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' $H/config/config.toml
HOME=$S/a $B start --home $H --minimum-gas-prices $PRICE > $S/node.log 2>&1 &
tip() { curl -s localhost:26657/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
bal() { HOME=$S/a $B q bank balances $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]=="uaeth"),"0"))'; }
for i in $(seq 1 90); do [ "$(tip)" -ge 3 ] && break; sleep 1; done
echo "== chain up at $(tip)"

head -c 24 /dev/urandom | base64 > $S/creds/keyring; chmod 600 $S/creds/keyring
PA=$(CREDENTIALS_DIRECTORY=$S/creds $S/bin/payoutd init-key --keyring-dir $S/payout-kr | sed -n 's/^Payout key "payout": \(aether1[a-z0-9]*\)$/\1/p')
[ -n "$PA" ] || fail "init-key printed no address"
echo "== payout key $PA"

HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/miner.log 2>&1 &
for i in $(seq 1 300); do [ "$(bal $MA)" -ge 30000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 3
HOME=$S/a $B tx bank send miner $PA 20000000uaeth --chain-id $CID $KR --home $H --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y >/dev/null 2>&1
for i in $(seq 1 30); do [ "$(bal $PA)" -gt 0 ] && break; sleep 1; done
[ "$(bal $PA)" = 20000000 ] || fail "funding the payout key: $(bal $PA)"
echo "== payout key funded: 20 AETH"

printf 'pool:%s\n' "$(head -c 18 /dev/urandom | base64 | tr -d '/+=')" > $S/rpc-auth; chmod 600 $S/rpc-auth
AUTH=$(cat $S/rpc-auth)
start_payoutd() {
  CREDENTIALS_DIRECTORY=$S/creds nohup $S/bin/payoutd --grpc localhost:9090 --chain-id $CID --keyring-dir $S/payout-kr \
    --ledger $S/ledger.jsonl --rpc-auth-file $S/rpc-auth --max-per-send "5 AETH" --max-per-day "15 AETH" >> $S/payoutd.log 2>&1 &
  for i in $(seq 1 30); do [ "$(curl -s -o /dev/null -w '%{http_code}' -u "$AUTH" -d '{"method":"getblockcount","id":0}' localhost:8337/)" = 200 ] && return; sleep 1; done
  fail "payoutd didn't start"
}
rpc() { curl -s -u "$AUTH" -H 'Content-Type: application/json' -d "$1" localhost:8337/; }
start_payoutd

echo "== 1: getbalance, validateaddress"
[ "$(rpc '{"method":"getbalance","params":[],"id":1}' | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"])')" = 20.0 ] || fail getbalance
[ "$(curl -s -o /dev/null -w '%{http_code}' -d '{"method":"getbalance","id":1}' localhost:8337/)" = 401 ] || fail "an unauthenticated call wasn't refused"
SHORT=$(python3 -c '
CH="qpzry9x8gf2tvdw0s3jn54khce6mua7l"
def pm(v):
    g=[0x3b6a57b2,0x26508e6d,0x1ea119fa,0x3d4233dd,0x2a1462b3];c=1
    for x in v:
        b=c>>25;c=(c&0x1ffffff)<<5^x
        for i in range(5): c^=g[i] if (b>>i)&1 else 0
    return c
def enc(h,d):
    a=0;n=0;o=[]
    for x in d:
        a=a<<8|x;n+=8
        while n>=5: n-=5;o.append(a>>n&31)
    if n: o.append(a<<(5-n)&31)
    e=[ord(x)>>5 for x in h]+[0]+[ord(x)&31 for x in h]
    p=pm(e+o+[0]*6)^1
    return h+"1"+"".join(CH[x] for x in o+[(p>>5*(5-i))&31 for i in range(6)])
print(enc("aether",bytes(range(1,21))))')
v=$(rpc "{\"method\":\"validateaddress\",\"params\":[\"$R1\"],\"id\":1}")
echo "$v" | python3 -c 'import json,sys;assert json.load(sys.stdin)["result"]["isvalid"]' || fail "validateaddress $R1: $v"
v=$(rpc "{\"method\":\"validateaddress\",\"params\":[\"$SHORT\"],\"id\":1}")
echo "$v" | python3 -c 'import json,sys;r=json.load(sys.stdin)["result"];assert not r["isvalid"] and "20-byte" in r["error"],r' || fail "validateaddress of a 20-byte address: $v"
echo "   20 AETH; a 32-byte address valid, a 20-byte one not; no auth gets 401"

echo "== 2: sendmany to 3 miners"
SEND="{\"jsonrpc\":\"1.0\",\"id\":\"p\",\"method\":\"sendmany\",\"params\":[\"\",{\"$R1\":1.25,\"$R2\":\"0.5\",\"$R3\":0.000001},1,\"round 1\"]}"
TX=$(rpc "$SEND" | python3 -c 'import json,sys;r=json.load(sys.stdin);assert r["error"] is None,r;print(r["result"])') || fail "sendmany"
for i in $(seq 1 30); do
  c=$(rpc "{\"method\":\"gettransaction\",\"params\":[\"$TX\"],\"id\":2}" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["confirmations"])')
  [ "$c" -ge 1 ] 2>/dev/null && break; sleep 1
done
[ "$c" -ge 1 ] || fail "gettransaction never confirmed $TX ($c)"
[ "$(bal $R1)" = 1250000 ] && [ "$(bal $R2)" = 500000 ] && [ "$(bal $R3)" = 1 ] || fail "balances $(bal $R1) $(bal $R2) $(bal $R3)"
HOME=$S/a $B q tx $TX --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c '
import json,sys
t=json.load(sys.stdin); ms=t["tx"]["body"]["messages"]
assert t["code"]==0 and len(ms)==1 and ms[0]["@type"].endswith("MsgMultiSend"), (t["code"],ms)
assert len(ms[0]["outputs"])==3 and t["tx"]["body"]["memo"]=="round 1"
print("   one MsgMultiSend, 3 outputs, memo \"round 1\", gas used", t["gas_used"], "of", t["gas_wanted"])' || fail "the payout transaction"
echo "   $TX confirmed; miners got 1.25, 0.5 and 0.000001 AETH"

echo "== 3: the same sendmany again, and after a restart"
AGAIN=$(rpc "$SEND" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"])')
[ "$AGAIN" = "$TX" ] || fail "a retry sent $AGAIN instead of returning $TX"
pkill -f "$S/bin/payoutd"; sleep 1; start_payoutd
AGAIN=$(rpc "$SEND" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"])')
[ "$AGAIN" = "$TX" ] || fail "a retry after a restart sent $AGAIN"
sleep 5
[ "$(bal $R1)" = 1250000 ] || fail "R1 was paid twice: $(bal $R1)"
echo "   the same txid both times; nobody paid twice"

echo "== 4: refusals"
code() { python3 -c 'import json,sys;print(json.load(sys.stdin)["error"]["code"])'; }
[ "$(rpc "{\"method\":\"sendtoaddress\",\"params\":[\"$SHORT\",1],\"id\":3}" | code)" = -5 ] || fail "a 20-byte address wasn't refused"
[ "$(rpc "{\"method\":\"sendtoaddress\",\"params\":[\"$R1\",6],\"id\":3}" | code)" = -4 ] || fail "over --max-per-send wasn't refused"
[ "$(rpc "{\"method\":\"sendtoaddress\",\"params\":[\"$R1\",0.0000001],\"id\":3}" | code)" = -3 ] || fail "a fraction of a uaeth wasn't refused"
echo "   20-byte address -5, over the cap -4, a fraction of a uaeth -3"

echo "== 5: 50 recipients in one send"
python3 - "$S" <<'PYEOF'
import json,os,sys
S=sys.argv[1]
CH="qpzry9x8gf2tvdw0s3jn54khce6mua7l"
def pm(v):
    g=[0x3b6a57b2,0x26508e6d,0x1ea119fa,0x3d4233dd,0x2a1462b3];c=1
    for x in v:
        b=c>>25;c=(c&0x1ffffff)<<5^x
        for i in range(5): c^=g[i] if (b>>i)&1 else 0
    return c
def enc(h,d):
    a=0;n=0;o=[]
    for x in d:
        a=a<<8|x;n+=8
        while n>=5: n-=5;o.append(a>>n&31)
    if n: o.append(a<<(5-n)&31)
    e=[ord(x)>>5 for x in h]+[0]+[ord(x)&31 for x in h]
    p=pm(e+o+[0]*6)^1
    return h+"1"+"".join(CH[x] for x in o+[(p>>5*(5-i))&31 for i in range(6)])
amounts={enc("aether",os.urandom(32)):"0.0100%02d"%i for i in range(50)}
json.dump({"method":"sendmany","params":["",amounts,1,"round 2"],"id":5},open(S+"/send50.json","w"))
PYEOF
TX50=$(curl -s -u "$AUTH" -d @$S/send50.json localhost:8337/ | python3 -c 'import json,sys;r=json.load(sys.stdin);assert r["error"] is None,r;print(r["result"])') || fail "the 50-recipient send"
for i in $(seq 1 30); do
  c=$(rpc "{\"method\":\"gettransaction\",\"params\":[\"$TX50\"],\"id\":6}" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["confirmations"])')
  [ "$c" -ge 1 ] 2>/dev/null && break; sleep 1
done
[ "$c" -ge 1 ] || fail "the 50-recipient send never confirmed ($c)"
HOME=$S/a $B q tx $TX50 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c '
import json,sys
t=json.load(sys.stdin); m=t["tx"]["body"]["messages"][0]
assert t["code"]==0 and len(m["outputs"])==50
print("   50 outputs in one transaction: gas used", t["gas_used"], "of", t["gas_wanted"], "fee", t["tx"]["auth_info"]["fee"]["amount"])' || fail "the 50-recipient transaction"

pkill -f "$S/bin/"
echo "PASS"
