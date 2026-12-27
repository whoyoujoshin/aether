#!/bin/bash
# Rehearses crossing the consensus hardening height
# (docs/UPGRADE-CONSENSUS-HARDENING.md) on a local devnet with the
# previous release's aetherd and this tree's, IBC included.
#
# The height on a devnet. gates.ConsensusHardeningHeight applies on
# aether-1 only, and on an aether-rc-* chain every rule of the release is
# on from block 1, so neither crosses anything. This script builds this
# tree's aetherd with
#   -X github.com/whoyoujoshin/aether/gates.rehearsalHardeningHeight=$HH
# which moves the release's rules, on aether-rc-* chains only, from block
# 1 to block HH (gates/hardening.go). The chain is an aether-rc chain, so
# every older rule is on for both binaries, as on aether-1 today; the
# previous release's binary is used unchanged and knows nothing of HH:
# what aether-1 will see at its own height.
#
#   OLD_AETHERD=/path/to/previous-release/aetherd scripts/rc/hardening-crossing.sh
#   SWAP="a b c d f" OLD_AETHERD=... scripts/rc/hardening-crossing.sh   # everyone swaps before HH
#
# Nodes: validators a b c d (25% each from cmd/rcgenesis; nobody
# registers a key, so the set stays as it is) and a full node f, all
# started on the previous release. A counterparty chain (counterpartyd)
# is connected with cmd/relayer and relayed by cmd/outbound and
# cmd/inbound.
#
#   before HH   two transfer paths opened (channel-0, channel-1), an
#               interchain-accounts controller channel left in INIT (a
#               channel on another port), AETH sent out and brought home,
#               a send to a 20-byte address refused; then the nodes in
#               SWAP (default "a b c": d and f stay behind) swap to the
#               new binary one at a time
#               with STRANGERS=n (default 0): n more transfer channels
#               are opened by MsgChannelOpenInit and left in INIT, as
#               anyone can; a transfer at the usual 400,000 gas then
#               runs out of gas (IBC-1 itself, with n over about 600),
#               and one with gas to spare shows what it costs. With n
#               over EscrowBackfillPerBlock (2,000) the index takes
#               more than one block to write
#   at HH       the new nodes write the release's state (the record of
#               consensus keys, the escrow index and its marker); nodes
#               left on the previous release stop; blocks go on
#   after HH    the index holds exactly the transfer channels; a third
#               path is opened and indexed as it opens; AETH out and
#               home again; the same send refused; the nodes left behind
#               recover (rollback, new binary) and agree on every app hash
#
# Takes about 25 minutes. Ports 26056-26458, 9090-9490, 1017-1417
# (Aether), 26556-26558 and 9080 (counterparty), 18097-18098 (health).
# Stop leftovers with: pkill -f "$WORK/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-hardening-crossing}
HH=${HH:-400}
SWAP=${SWAP:-"a b c"}
STRANGERS=${STRANGERS:-0}
OLD=${OLD_AETHERD:?set OLD_AETHERD to the previous release\'s aetherd (check its sha256 first)}
[ -x "$OLD" ] || { echo "FAIL: $OLD is not an executable"; exit 1; }
pkill -f "$S/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin
cd "$REPO"
for c in rcgenesis powminer counterpartyd relayer outbound inbound balancecheck; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
go build -trimpath -ldflags "-X github.com/whoyoujoshin/aether/gates.rehearsalHardeningHeight=$HH" -o $S/bin/aetherd-new ./cmd/aetherd || exit 1
cp "$OLD" $S/bin/aetherd-old
echo "previous release aetherd $(sha256sum $S/bin/aetherd-old | cut -d' ' -f1)"
echo "this tree, rules from block $HH on aether-rc-*: $(sha256sum $S/bin/aetherd-new | cut -d' ' -f1)"
fail() { echo "FAIL: $*"; exit 1; }
note() { echo "NOTE: $*"; }
B=$S/bin/aetherd-old; N=$S/bin/aetherd-new; C=$S/bin/counterpartyd
CID=aether-rc-harden; CCID=cparty-1; PRICE=0.0001uaeth; CPRICE=0.0001stake; KR="--keyring-backend test"
ALL="a b c d f"; VALS="a b c d"
off() { case $1 in a) echo 0;; b) echo 1;; c) echo 2;; d) echo 3;; f) echo 4;; esac; }
rpcp() { echo 26$(off $1)57; }
grpcp() { echo 9$(off $1)90; }
swapped() { case " $SWAP " in *" $1 "*) return 0;; esac; return 1; }
BEHIND=$(for n in $ALL; do swapped $n || printf '%s ' $n; done)

# --- the Aether devnet ---
for n in $ALL; do
  H=$S/$n/.aether
  HOME=$S/$n $B init $n --chain-id $CID --home $H >/dev/null 2>&1
  cp $B $S/$n/aetherd # each node runs its own copy, swapped in place
done
for n in $VALS; do
  HOME=$S/$n $B keys add miner $KR --home $S/$n/.aether >/dev/null 2>&1
  HOME=$S/$n $B keys show miner -a $KR --home $S/$n/.aether > $S/m$n
done
HOME=$S/a $B keys add user $KR --home $S/a/.aether >/dev/null 2>&1
MA=$(cat $S/ma); UA=$(HOME=$S/a $B keys show user -a $KR --home $S/a/.aether)
python3 - "$S" <<'PYEOF'
import json,subprocess,sys
S=sys.argv[1]; ops=[]
for op in "abcd":
    out=subprocess.run([S+"/bin/aetherd-old","comet","show-validator","--home",f"{S}/{op}/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/{op}"})
    ops.append({"name":"operator-"+op,"consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":open(f"{S}/m{op}").read().strip()})
json.dump(ops,open(S+"/operators.json","w"),indent=1)
PYEOF
GT=$(date -u -d '+15 seconds' +%Y-%m-%dT%H:%M:%SZ)
$S/bin/rcgenesis --base $S/a/.aether/config/genesis.json --operators $S/operators.json --chain-id $CID --genesis-time $GT --out $S/genesis.json >/dev/null || fail rcgenesis
python3 - "$S/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
json.dump(g,open(p,'w'),indent=1)
PYEOF
for n in $ALL; do
  o=$(off $n); CF=$S/$n/.aether/config
  cp $S/genesis.json $CF/genesis.json
  sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' -e 's/^addr_book_strict = .*/addr_book_strict = false/' -e 's/^allow_duplicate_ip = .*/allow_duplicate_ip = true/' \
    -e "s#laddr = \"tcp://127.0.0.1:26657\"#laddr = \"tcp://127.0.0.1:26${o}57\"#" -e "s#laddr = \"tcp://0.0.0.0:26656\"#laddr = \"tcp://0.0.0.0:26${o}56\"#" -e "s#^proxy_app = .*#proxy_app = \"tcp://127.0.0.1:26${o}58\"#" $CF/config.toml
  sed -i -e "s#address = \"localhost:9090\"#address = \"localhost:9${o}90\"#" -e "s#address = \"0.0.0.0:9090\"#address = \"0.0.0.0:9${o}90\"#" -e "s#address = \"tcp://localhost:1317\"#address = \"tcp://localhost:1${o}17\"#" -e "s#address = \"tcp://0.0.0.0:1317\"#address = \"tcp://0.0.0.0:1${o}17\"#" \
    -e "s/^minimum-gas-prices = .*/minimum-gas-prices = \"$PRICE\"/" $CF/app.toml
done
for n in $ALL; do echo "$(HOME=$S/$n $B comet show-node-id --home $S/$n/.aether 2>&1 | tail -1)@127.0.0.1:26$(off $n)56" > $S/id$n; done
for n in $ALL; do
  peers=$(for p in $ALL; do [ $p != $n ] && cat $S/id$p; done | paste -sd,)
  sed -i "s#^persistent_peers = .*#persistent_peers = \"$peers\"#" $S/$n/.aether/config/config.toml
  python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["address"])' $S/$n/.aether/config/priv_validator_key.json > $S/cons$n
done

start() { # node
  HOME=$S/$1 AETHER_INVARIANTS_EVERY=1 AETHER_INVARIANTS_HALT=yes nohup $S/$1/aetherd start --home $S/$1/.aether >> $S/$1.log 2>&1 &
  echo $! > $S/pid$1
}
stop() { # node
  local p; p=$(cat $S/pid$1); kill $p 2>/dev/null
  for i in $(seq 1 30); do kill -0 $p 2>/dev/null || return 0; sleep 1; done
  kill -9 $p 2>/dev/null
}
alive() { kill -0 $(cat $S/pid$1) 2>/dev/null && echo up || echo exited; }
tipof() { curl -s -m 3 localhost:$(rpcp $1)/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo -; }
Q=a # the node the helpers below ask; moved off a while a restarts
tip() { tipof $Q; }
waittip() { for i in $(seq 1 ${2:-600}); do t=$(tip); [ "$t" != - ] && [ "$t" -ge $1 ] && return 0; sleep 1; done; return 1; }
signers() { python3 - "$S" "$(rpcp $Q)" "$1" <<'PYEOF' 2>/dev/null
import json,sys,urllib.request
S,port,h=sys.argv[1:]
name={open(f"{S}/cons{o}").read().strip():o for o in "abcd"}
c=json.load(urllib.request.urlopen(f"http://localhost:{port}/commit?height={h}"))["result"]["signed_header"]["commit"]["signatures"]
print("".join(sorted(name.get(s["validator_address"],"?") for s in c if s.get("signature"))))
PYEOF
}
vals() { python3 - "$S" "$(rpcp $Q)" <<'PYEOF' 2>/dev/null
import json,sys,urllib.request
S,port=sys.argv[1:]
name={open(f"{S}/cons{o}").read().strip():o for o in "abcd"}
v=json.load(urllib.request.urlopen(f"http://localhost:{port}/validators?per_page=50"))["result"]
t=sum(int(x["voting_power"]) for x in v["validators"])
print("powers at", v["block_height"]+":", " ".join("%s %.1f%%"%(name.get(x["address"],x["address"][:6]),100*int(x["voting_power"])/t) for x in v["validators"]))
PYEOF
}
waitsigns() { # validator: until it signs a block made after this call, up to 180 s
  local t0; t0=$(tip)
  for i in $(seq 1 90); do t=$(tip); [ "$t" != - ] && [ "$t" -gt $((t0+1)) ] && signers $((t-1)) | grep -q $1 && { echo $((t-1)); return 0; }; sleep 2; done; return 1
}
apphash() { # height: every node's app hash in that block's header
  for n in $ALL; do printf "%s %s  " $n "$(curl -s -m 3 "localhost:$(rpcp $n)/block?height=$1" | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["block"]["header"]["app_hash"][:16])' 2>/dev/null || echo -)"; done; echo
}
agree() { # height: fail unless every node that has the block names the same app hash, and every node has it
  local hs; hs=$(apphash $1); echo "   app hash in block $1: $hs"
  echo "$hs" | grep -q ' -  ' && return 1
  [ "$(echo "$hs" | tr -s ' ' '\n' | awk 'NR%2==0' | sort -u | wc -l)" = 1 ]
}
abal() { HOME=$S/a $B q bank balances $1 --node tcp://localhost:$(rpcp a) -o json 2>/dev/null | python3 -c 'import json,sys;d=sys.argv[1];b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]==d),"0"))' "$2" 2>/dev/null || echo 0; }
cbal() { $S/bin/balancecheck --address $1 --grpc localhost:9080 --rpc http://localhost:26557 2>/dev/null | python3 -c 'import re,sys;d=sys.argv[1];print(next((m.group(1) for m in (re.match(r"^\s+(\d+)(\S+)$",l) for l in sys.stdin) if m and m.group(2)==d),"0"))' "$2"; }
# txres hash: "code gas_used height" once the transaction is in a block.
txres() { for i in $(seq 1 30); do
    r=$(curl -s -m 3 "localhost:$(rpcp a)/tx?hash=0x$1" | python3 -c 'import json,sys
r=json.load(sys.stdin).get("result")
if r: print(r["tx_result"].get("code",0), r["tx_result"]["gas_used"], r["height"])' 2>/dev/null)
    [ -n "$r" ] && { echo "$r"; return 0; }; sleep 1; done; echo "- - -"; }
txhash() { python3 -c 'import json,sys
try: print(json.loads(sys.stdin.read()).get("txhash",""))
except Exception: print("")'; }
# index node: the escrow index as the node stores it ("marker" then one
# "<escrow address hex> <channel>" per entry), read from x/inflowcap's
# store over ABCI, below any query handler.
index() { python3 - "$(rpcp $1)" <<'PYEOF'
import base64,json,sys,urllib.request
port=sys.argv[1]
def q(path,data):
    r=json.load(urllib.request.urlopen(f'http://localhost:{port}/abci_query?path="{path}"&data=0x{data}'))["result"]["response"]
    return base64.b64decode(r.get("value") or "")
def varint(b,i):
    n=s=0
    while True:
        c=b[i]; i+=1; n|=(c&0x7f)<<s; s+=7
        if c<0x80: return n,i
def fields(b):
    i=0
    while i<len(b):
        tag,i=varint(b,i); ln,i=varint(b,i); yield tag>>3,b[i:i+ln]; i+=ln
print("marker" if q("/store/inflowcap/key","05") else "no-marker")
for _,pair in fields(q("/store/inflowcap/subspace","04")):
    kv=dict(fields(pair)); print(kv[1][1:].hex(), kv[2].decode())
PYEOF
}
# channels: "<channel> <port> <state>" of every channel in state.
channels() { HOME=$S/a $N q ibc channel channels --limit 100000 --node tcp://localhost:$(rpcp a) -o json 2>/dev/null | python3 -c 'import json,sys
for c in sorted(json.load(sys.stdin)["channels"], key=lambda c:int(c["channel_id"].split("-")[1])): print(c["channel_id"], c["port_id"], c["state"])'; }
# indexmatches node: the node's index is exactly the transfer channels.
indexmatches() { python3 - <(index $1) <(channels) <<'PYEOF'
import hashlib,sys
idx=[l.split() for l in open(sys.argv[1]).read().splitlines()]
chans=[l.split() for l in open(sys.argv[2]).read().splitlines()]
def escrow(ch): # ICS-20: sha256("ics20-1" 0x00 "transfer/<channel>")[:20]
    return hashlib.sha256(b"ics20-1\x00"+("transfer/"+ch).encode()).digest()[:20].hex()
want={escrow(c[0]):c[0] for c in chans if c[1]=="transfer"}
got={l[0]:l[1] for l in idx if len(l)==2}
other=[c[0]+" on "+c[1] for c in chans if c[1]!="transfer"]
def names(d):
    l=sorted(d.values(), key=lambda c:int(c.split("-")[1]))
    return (" ".join(l) or "none") if len(l)<=12 else "%d of them, %s to %s"%(len(l),l[0],l[-1])
print("   marker:", idx[0][0] if idx else "?", "| transfer channels:", names(want),
      "| index entries:", names(got), "| other ports:", ", ".join(other) or "none")
sys.exit(0 if got==want and idx and idx[0][0]=="marker" else 1)
PYEOF
}

echo "=== genesis at $GT: a b c d and the full node f, all on the previous release"
for n in $ALL; do start $n; done
waittip 3 120 || fail "the devnet didn't start (see $S/a.log)"
echo "tip $(tip); block 2 signed by $(signers 2); $(vals)"

# --- the counterparty ---
CH=$S/c0/.cparty
HOME=$S/c0 $C init cval --chain-id $CCID --home $CH >/dev/null 2>&1
HOME=$S/c0 $C keys add val $KR --home $CH >/dev/null 2>&1
HOME=$S/c0 $C keys add user $KR --home $CH >/dev/null 2>&1
CVA=$(HOME=$S/c0 $C keys show val -a $KR --home $CH); CUA=$(HOME=$S/c0 $C keys show user -a $KR --home $CH)
HOME=$S/c0 $C genesis add-genesis-account $CVA 1000000000000stake --home $CH >/dev/null 2>&1 || fail "cparty genesis account"
HOME=$S/c0 $C genesis add-genesis-account $CUA 1000000000stake --home $CH >/dev/null 2>&1 || fail "cparty user account"
HOME=$S/c0 $C genesis gentx val 500000000000stake --chain-id $CCID $KR --home $CH >/dev/null 2>&1 || fail gentx
HOME=$S/c0 $C genesis collect-gentxs --home $CH >/dev/null 2>&1 || fail collect-gentxs
sed -i -e 's#^laddr = "tcp://127.0.0.1:26657"#laddr = "tcp://127.0.0.1:26557"#' -e 's#^laddr = "tcp://0.0.0.0:26656"#laddr = "tcp://0.0.0.0:26556"#' \
  -e 's#^proxy_app = .*#proxy_app = "tcp://127.0.0.1:26558"#' -e 's/^timeout_commit = .*/timeout_commit = "1s"/' \
  -e 's/^pprof_laddr = .*/pprof_laddr = ""/' $CH/config/config.toml
sed -i -e 's#address = "localhost:9090"#address = "localhost:9080"#' -e 's#address = "0.0.0.0:9090"#address = "0.0.0.0:9080"#' $CH/config/app.toml
python3 - "$CH/config/app.toml" <<'PYEOF'
import re,sys
p=sys.argv[1]; s=open(p).read()
s=re.sub(r'(\[api\]\s*\n(?:#.*\n|\s*\n)*enable = )true', r'\1false', s)
s=re.sub(r'(\[grpc-web\]\s*\n(?:#.*\n|\s*\n)*enable = )true', r'\1false', s)
open(p,'w').write(s)
PYEOF
HOME=$S/c0 nohup $C start --home $CH --minimum-gas-prices $CPRICE > $S/cparty.log 2>&1 &
ctip() { curl -s localhost:26557/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
for i in $(seq 1 90); do [ "$(ctip)" -ge 3 ] && break; sleep 1; done
[ "$(ctip)" -ge 3 ] || fail "the counterparty didn't start (see $S/cparty.log)"

# Operator a's miner mines (it registers no key, so it earns and seats
# nobody) to fund the user and the relayer.
mine() { HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $CID --rpc http://127.0.0.1:$(rpcp a) --grpc localhost:$(grpcp a) \
  --auto-submit --loop --fees 0uaeth "$@" >> $S/miner.log 2>&1 & }
mine
for i in $(seq 1 300); do [ "$(abal $MA uaeth)" -ge 12000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 5
[ "$(abal $MA uaeth)" -ge 12000000 ] || fail "the miner earned too little"
mkdir -p $S/keys/aether $S/keys/cparty
HOME=$S/a $B keys add relayer $KR --keyring-dir $S/keys/aether >/dev/null 2>&1 || fail "aether relayer key"
AR=$(HOME=$S/a $B keys show relayer -a $KR --keyring-dir $S/keys/aether)
R=$S/bin/relayer
RFLAGS="-aether-rpc http://127.0.0.1:$(rpcp a) -aether-grpc 127.0.0.1:$(grpcp a) -aether-chain-id $CID -aether-gas-prices $PRICE
  -cparty-rpc http://127.0.0.1:26557 -cparty-grpc 127.0.0.1:9080 -cparty-chain-id $CCID -cparty-gas-prices $CPRICE"
$R -new-cparty-key -cparty-key relayer -cparty-home $S/keys/cparty -keyring-backend test > $S/newkey.txt 2>&1 || { cat $S/newkey.txt; fail "new-cparty-key"; }
CR=$(awk '/^counterparty relayer: /{print $3}' $S/newkey.txt)
asend() { HOME=$S/a $B tx bank send $1 $2 $3 --chain-id $CID $KR --home $S/a/.aether --node tcp://localhost:$(rpcp a) --gas-prices $PRICE --gas 400000 -y -o json 2>/dev/null | txhash; }
asend miner $AR 4000000uaeth >/dev/null; sleep 5
asend miner $UA 6000000uaeth >/dev/null
HOME=$S/c0 $C tx bank send val $CR 300000000stake --chain-id $CCID $KR --home $CH --node tcp://localhost:26557 --gas-prices $CPRICE -y >/dev/null 2>&1
sleep 6
[ "$(abal $AR uaeth)" -gt 0 ] && [ "$(abal $UA uaeth)" -gt 0 ] && [ "$(cbal $CR stake)" -gt 0 ] || fail "keys not funded"
mine --duty 0.1 # finds keep landing through the rest of the run
echo "funded at tip $(tip): user $(abal $UA uaeth) uaeth, relayer $(abal $AR uaeth) uaeth"

handshake() { # n: opens a whole path (client, connection, channel) and says which channel
  $R $RFLAGS -aether-key relayer -aether-home $S/keys/aether -cparty-key relayer -cparty-home $S/keys/cparty \
    -cparty-bech32-prefix cparty -keyring-backend test > $S/handshake-$1.log 2>&1 || { tail -20 $S/handshake-$1.log; fail "handshake $1"; }
  grep -q "round trip complete" $S/handshake-$1.log || fail "handshake $1: no round trip"
  awk '/^channel transfer\/channel-[0-9]+ on aether/{split($2,a,"/");print a[2]}' $S/handshake-$1.log > $S/ach$1
  awk '/^channel transfer\/channel-[0-9]+ on counterparty/{split($2,a,"/");print a[2]}' $S/handshake-$1.log > $S/cch$1
  awk '/created client .* on aether/{print $3}' $S/handshake-$1.log > $S/acl$1
  awk '/created client .* on counterparty/{print $3}' $S/handshake-$1.log > $S/ccl$1
  echo "   path $1: aether $(cat $S/acl$1) $(cat $S/ach$1)  <->  counterparty $(cat $S/ccl$1) $(cat $S/cch$1) (tip $(tip))"
}
# roundtrip label path: 1 AETH out over the path's channel and 0.4 home,
# relayed by outbound and inbound; prints the transfer's gas.
roundtrip() {
  local ach cch v h res before n
  ach=$(cat $S/ach$2); cch=$(cat $S/cch$2)
  v=$(python3 -c "import hashlib,sys;print('ibc/'+hashlib.sha256(('transfer/'+sys.argv[1]+'/uaeth').encode()).hexdigest().upper())" $cch)
  before=$(cbal $CUA $v)
  h=$(HOME=$S/a $B tx ibc-transfer transfer transfer $ach $CUA 1000000uaeth --from user --chain-id $CID $KR --home $S/a/.aether \
    --node tcp://localhost:$(rpcp a) --gas-prices $PRICE --gas ${TGAS:-400000} -y -o json 2>/dev/null | txhash)
  res=$(txres $h); set -- $1 $2 $res
  [ "$3" = 0 ] || fail "$1: the transfer over $ach failed (code $3, tx $h)"
  echo "   $1: 1 AETH out over $ach in block $5: gas used $4"
  echo "$1 $ach $4 $5" >> $S/gas.txt
  for i in $(seq 1 90); do [ "$(cbal $CUA $v)" = $((before+1000000)) ] && break; sleep 1; done
  [ "$(cbal $CUA $v)" = $((before+1000000)) ] || fail "$1: the AETH didn't arrive on the counterparty"
  for i in $(seq 1 90); do
    n=$(HOME=$S/a $B q ibc channel packet-commitments transfer $ach --node tcp://localhost:$(rpcp a) -o json 2>/dev/null | python3 -c 'import json,sys;print(len(json.load(sys.stdin).get("commitments",[])))')
    [ "$n" = 0 ] && break; sleep 1
  done
  [ "$n" = 0 ] || fail "$1: the acknowledgement never cleared Aether's commitment"
  before=$(abal $UA uaeth)
  HOME=$S/c0 $C tx ibc-transfer transfer transfer $cch $UA 400000$v --chain-id $CCID $KR --home $CH --node tcp://localhost:26557 \
    --from user --gas-prices $CPRICE -y >/dev/null 2>&1 || fail "$1: send home"
  for i in $(seq 1 90); do [ "$(abal $UA uaeth)" = $((before+400000)) ] && break; sleep 1; done
  [ "$(abal $UA uaeth)" = $((before+400000)) ] || fail "$1: the AETH didn't come home"
  echo "   $1: arrived, acknowledged, and 0.4 AETH came home out of the escrow"
}
# refused label: a send to a 20-byte address that is no channel's escrow
# fails in its block, the recipient guard's answer.
PLAIN=$(python3 - <<'PYEOF'
CH="qpzry9x8gf2tvdw0s3jn54khce6mua7l"
def polymod(v):
    g=[0x3b6a57b2,0x26508e6d,0x1ea119fa,0x3d4233dd,0x2a1462b3]; c=1
    for x in v:
        b=c>>25; c=(c&0x1ffffff)<<5^x
        for i in range(5): c^=g[i] if (b>>i)&1 else 0
    return c
def enc(hrp,data):
    acc=bits=0; d=[]
    for b in data:
        acc=acc<<8|b; bits+=8
        while bits>=5: bits-=5; d.append(acc>>bits&31)
    if bits: d.append(acc<<(5-bits)&31)
    h=[ord(x)>>5 for x in hrp]+[0]+[ord(x)&31 for x in hrp]
    p=polymod(h+d+[0]*6)^1
    return hrp+"1"+"".join(CH[x] for x in d+[p>>5*(5-i)&31 for i in range(6)])
print(enc("aether",bytes(range(1,21))))
PYEOF
)
refused() {
  local h res; h=$(asend user $PLAIN 1000uaeth); res=$(txres $h); set -- $1 $res
  [ "$2" != 0 ] && [ "$2" != - ] || fail "$1: a send to the 20-byte address $PLAIN wasn't refused (code $2)"
  echo "   $1: a send to a 20-byte address that is no escrow was refused in block $4 (code $2, gas used $3)"
  echo "$1-refused - $3 $4" >> $S/gas.txt
}
# strangers n: n more transfer channels left in INIT, 50 a transaction,
# signed offline one sequence after another so many fit a block.
strangers() {
  local n=$1 acct seq k
  set -- $(python3 - "$(rpcp a)" $UA <<'PYEOF'
import base64,json,sys,urllib.request
port,addr=sys.argv[1:]
req=bytes([0x0a,len(addr)])+addr.encode()
r=json.load(urllib.request.urlopen(f'http://localhost:{port}/abci_query?path="/cosmos.auth.v1beta1.Query/Account"&data=0x{req.hex()}'))["result"]["response"]
b=base64.b64decode(r.get("value") or "")
def varint(b,i):
    n=s=0
    while True:
        c=b[i]; i+=1; n|=(c&0x7f)<<s; s+=7
        if c<0x80: return n,i
def fields(b):
    i=0; out={}
    while i<len(b):
        tag,i=varint(b,i)
        if tag&7==0: v,i=varint(b,i)
        else: ln,i=varint(b,i); v=b[i:i+ln]; i+=ln
        out[tag>>3]=v
    return out
acc=fields(fields(fields(b)[1])[2])  # the response's Any, its value, the account's number and sequence
print(acc.get(3,0), acc.get(4,0))
PYEOF
)
  acct=$1; seq=$2
  while [ $n -gt 0 ]; do
    k=$((n<50?n:50))
    python3 - $k $UA > $S/open.json <<'PYEOF'
import json,sys
k,signer=int(sys.argv[1]),sys.argv[2]
msg={"@type":"/ibc.core.channel.v1.MsgChannelOpenInit","port_id":"transfer","channel":{"state":"STATE_INIT","ordering":"ORDER_UNORDERED",
     "counterparty":{"port_id":"transfer","channel_id":""},"connection_hops":["connection-0"],"version":"ics20-1","upgrade_sequence":"0"},"signer":signer}
gas=100000*k+200000
print(json.dumps({"body":{"messages":[msg]*k,"memo":"","timeout_height":"0","extension_options":[],"non_critical_extension_options":[]},
  "auth_info":{"signer_infos":[],"fee":{"amount":[{"denom":"uaeth","amount":str(gas//10000+1)}],"gas_limit":str(gas),"payer":"","granter":""}},"signatures":[]}))
PYEOF
    HOME=$S/a $B tx sign $S/open.json --from user --chain-id $CID $KR --home $S/a/.aether --offline --account-number $acct --sequence $seq \
      --output-document $S/open.signed.json >/dev/null 2>&1 || fail "signing a channel-open transaction"
    HOME=$S/a $B tx broadcast $S/open.signed.json --node tcp://localhost:$(rpcp a) -o json 2>/dev/null | python3 -c 'import json,sys
r=json.loads(sys.stdin.read()); sys.exit(0 if r.get("code",0)==0 else 1)' || fail "broadcasting a channel-open transaction (sequence $seq)"
    seq=$((seq+1)); n=$((n-k))
  done
}
ntransfer() { channels | grep -c ' transfer '; }

echo "=== before $HH: two transfer paths, a channel on another port, transfers"
handshake 1
handshake 2
# An interchain-accounts controller channel: on its own port, left in
# INIT (the counterparty has no host). The index must never hold it.
h=$(HOME=$S/a $B tx interchain-accounts controller register connection-0 --from user --chain-id $CID $KR --home $S/a/.aether \
  --node tcp://localhost:$(rpcp a) --gas-prices $PRICE --gas 600000 \
  --version '{"version":"ics27-1","controller_connection_id":"connection-0","host_connection_id":"connection-0","encoding":"proto3","tx_type":"sdk_multi_msg"}' \
  -y -o json 2>/dev/null | txhash)
res=$(txres $h); echo "   interchain-accounts register on connection-0: code/gas/height $res"
channels | sed 's/^/   channel /'
channels | grep -qv ' transfer ' || note "no channel on another port was opened; the index is checked against transfer channels only"
$S/bin/outbound --aether-rpc http://127.0.0.1:$(rpcp a) --cparty-rpc http://127.0.0.1:26557 --cparty-grpc 127.0.0.1:9080 \
  --cparty-chain-id $CCID --cparty-home $S/keys/cparty --cparty-key relayer --cparty-gas-prices $CPRICE \
  --keyring-backend test --client-id $(cat $S/ccl1) --interval 3s --listen 127.0.0.1:18097 --expiry-warning 8h > $S/outbound.log 2>&1 &
$S/bin/inbound --aether-rpc http://127.0.0.1:$(rpcp a) --aether-grpc 127.0.0.1:$(grpcp a) \
  --aether-chain-id $CID --aether-home $S/keys/aether --aether-key relayer --keyring-backend test \
  --cparty-rpc http://127.0.0.1:26557 --cparty-chain-id $CCID --client-id $(cat $S/acl1) --interval 3s --listen 127.0.0.1:18098 > $S/inbound.log 2>&1 &
sleep 8
roundtrip before 1
refused before
if [ "$STRANGERS" -gt 0 ]; then
  was=$(ntransfer); strangers $STRANGERS
  for i in $(seq 1 120); do [ "$(ntransfer)" -ge $((was+STRANGERS)) ] && break; sleep 2; done
  [ "$(ntransfer)" = $((was+STRANGERS)) ] || fail "opened $(( $(ntransfer) - was )) of $STRANGERS strangers' channels"
  echo "   strangers: $STRANGERS more transfer channels opened and left in INIT (tip $(tip)); transfer channels in state: $(ntransfer)"
  ach=$(cat $S/ach1)
  h=$(HOME=$S/a $B tx ibc-transfer transfer transfer $ach $CUA 1000uaeth --from user --chain-id $CID $KR --home $S/a/.aether \
    --node tcp://localhost:$(rpcp a) --gas-prices $PRICE --gas 400000 -y -o json 2>/dev/null | txhash)
  res=$(txres $h); set -- $res
  echo "   crowded: a transfer over $ach with the usual 400,000 gas: code $1, gas used $2, block $3"
  echo "crowded-400000 $ach $2 $3 code=$1" >> $S/gas.txt
  [ "$STRANGERS" -lt 800 ] || [ "$1" = 11 ] || fail "with $STRANGERS strangers' channels a 400,000-gas transfer should run out of gas (code 11), got $1"
  TGAS=$((400000 + 400*STRANGERS)) roundtrip crowded 1
fi
echo "   index on a, below the height (nothing is written yet): $(index a | tr '\n' ' ')"
[ "$(index a | tr '\n' ' ')" = "no-marker " ] || fail "something was written to the index below the height"

echo "=== swapping to the new binary, one node at a time: $SWAP (staying behind: ${BEHIND:-nobody})"
[ "$(tip)" -lt $((HH-40)) ] || fail "tip $(tip) is too close to $HH to swap: run again with a larger HH"
for n in $SWAP; do
  t0=$(tip); [ $n = a ] && Q=b; stop $n; cp $N $S/$n/aetherd; start $n
  if [ $n = f ]; then
    for i in $(seq 1 60); do t=$(tipof f); [ "$t" != - ] && [ "$t" -gt "$t0" ] && break; sleep 2; done
    [ "$t" != - ] && [ "$t" -gt "$t0" ] && echo "   f (full node) on the new binary, following at $t" || fail "f didn't come back"
  else
    h=$(waitsigns $n) && echo "   $n on the new binary, signed block $h (stopped at $t0)" || fail "$n not signing after its swap"
    Q=a
  fi
done
S0=$(tip); agree $((S0-1)) || fail "nodes disagree before the height"

echo "=== crossing $HH (tip $(tip))"
waittip $((HH+8)) 1200 || fail "blocks stopped before $((HH+8)): tip $(tip)"
echo "tip $(tip); block $((HH-1)) signed by $(signers $((HH-1))), block $HH by $(signers $HH), block $((HH+5)) by $(signers $((HH+5)))"
for n in $SWAP; do
  grep -h -o 'indexing transfer channels by escrow address.*' $S/$n.log | sed 's/\x1b\[[0-9;]*m//g' | sed "s/^/   $n: /"
  echo "   $n: $(grep -h -o 'indexed transfer channels by escrow address.*' $S/$n.log | sed 's/\x1b\[[0-9;]*m//g' | head -1)"
  grep -q "indexed transfer channels by escrow address" $S/$n.log || fail "$n didn't write the index"
  [ "$(grep -c 'indexed transfer channels by escrow address' $S/$n.log)" = 1 ] || fail "$n wrote the index more than once"
done
grep -h -o 'validator-set guard: recorded[^"]*' $S/a.log | sed 's/\x1b\[[0-9;]*m//g' | head -1 | sed 's/^/   a: /'
for n in $BEHIND; do
  sleep 2
  echo "   $n (previous release): process $(alive $n), last block $(tipof $n)"
  grep -h -m1 -o 'CONSENSUS FAILURE.\{0,260\}' $S/$n.log | sed 's/\x1b\[[0-9;]*m//g' | sed "s/^/   $n: /"
  [ "$(tipof $n)" -lt $((HH+2)) ] || fail "$n, on the previous release, went past the height"
done
echo "--- the index on every swapped node"
for n in $SWAP; do indexmatches $n || fail "$n: the index isn't exactly the transfer channels"; done

echo "=== after $HH: a new path, transfers, the same refusal"
handshake 3
for n in $SWAP; do indexmatches $n || fail "$n: the index isn't exactly the transfer channels after a channel opened"; done
roundtrip after 1
refused after
pkill -f "$S/bin/outbound"; pkill -f "$S/bin/inbound"; sleep 2
$S/bin/outbound --aether-rpc http://127.0.0.1:$(rpcp a) --cparty-rpc http://127.0.0.1:26557 --cparty-grpc 127.0.0.1:9080 \
  --cparty-chain-id $CCID --cparty-home $S/keys/cparty --cparty-key relayer --cparty-gas-prices $CPRICE \
  --keyring-backend test --client-id $(cat $S/ccl3) --interval 3s --listen 127.0.0.1:18097 --expiry-warning 8h > $S/outbound-3.log 2>&1 &
$S/bin/inbound --aether-rpc http://127.0.0.1:$(rpcp a) --aether-grpc 127.0.0.1:$(grpcp a) \
  --aether-chain-id $CID --aether-home $S/keys/aether --aether-key relayer --keyring-backend test \
  --cparty-rpc http://127.0.0.1:26557 --cparty-chain-id $CCID --client-id $(cat $S/acl3) --interval 3s --listen 127.0.0.1:18098 > $S/inbound-3.log 2>&1 &
sleep 8
roundtrip after-new-channel 3

if [ -n "$BEHIND" ]; then
  echo "=== recovering the nodes left on the previous release"
  for n in $BEHIND; do
    stop $n
    if [ $n = f ]; then
      # First without a rollback, to see what an operator who only swaps the file gets.
      cp $N $S/f/aetherd; start f; sleep 25
      echo "   f, new binary without a rollback: process $(alive f), last block $(tipof f)"
      grep -h -o 'CONSENSUS FAILURE.\{0,200\}\|wrong Block.Header.AppHash.\{0,120\}\|error during handshake.\{0,200\}' $S/f.log | sed 's/\x1b\[[0-9;]*m//g' | tail -1 | sed 's/^/   f: /'
      stop f
      HOME=$S/f $N rollback --home $S/f/.aether 2>&1 | tail -1 | sed 's/^/   f rollback (new binary): /'
    else
      HOME=$S/$n $B rollback --home $S/$n/.aether 2>&1 | tail -1 | sed "s/^/   $n rollback (previous release's binary): /"
      cp $N $S/$n/aetherd
    fi
    start $n
    if [ $n = f ]; then
      for i in $(seq 1 90); do t=$(tipof f); [ "$t" != - ] && [ "$t" -ge "$(tip)" ] && break; sleep 2; done
      echo "   f caught up to $(tipof f) (tip $(tip))"
    else
      h=$(waitsigns $n) && echo "   $n on the new binary, signed block $h" || fail "$n not signing after its recovery"
    fi
    echo "   $n: $(grep -h -o 'indexed transfer channels by escrow address.*' $S/$n.log | sed 's/\x1b\[[0-9;]*m//g' | head -1)"
    indexmatches $n || fail "$n: the index isn't exactly the transfer channels after its recovery"
  done
fi

echo "=== agreement"
sleep 6; T=$(tip)
for h in $((HH-1)) $HH $((HH+1)) $((HH+2)) $((T-1)); do agree $h || fail "nodes disagree on block $h's app hash"; done
echo "block $((T-1)) signed by $(signers $((T-1))); $(vals)"
[ "$(signers $((T-1)))" = abcd ] || fail "not every validator signs at the end"
echo "transfer gas (label, channel, gas used, block):"; sed 's/^/   /' $S/gas.txt
echo "invariant breaks logged across all nodes: $(cat $S/?.log | grep -c 'invariant broken')"
[ "$(cat $S/?.log | grep -c 'invariant broken')" = 0 ] || fail "an invariant broke"
pkill -f "$S/" 2>/dev/null
echo "PASS: consensus hardening crossing at $HH, swapped before it: $SWAP; left behind and recovered: ${BEHIND:-nobody} ($S)"
