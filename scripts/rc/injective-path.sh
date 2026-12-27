#!/bin/bash
# Rehearses docs/INJECTIVE-MAINNET.md steps 0 to 6 on two local chains:
# a one-validator aether-rc chain (fresh-chain rules, the inflow cap
# listing nothing, as aether-1) and counterpartyd as "injective-1"
# (eth_secp256k1 relayer key, as Injective; a USDC-like
# erc20:0xa00C... token in genesis).
#
#   step 0  relayer -preflight on both chains: passes, no path yet
#   step 1  relayer -new-cparty-key -cparty-key-algo eth_secp256k1 in an
#           encrypted file keyring; funded
#   step 2  relayer: handshake, round trip complete
#           relayer -preflight again: warns the path exists, nothing listed
#   step 3  outbound (onto the counterparty) and
#   step 4  inbound (onto Aether), both from file keyrings with
#           passphrase files, as on Tokyo
#   step 5  ibcwatch -once on both clients
#   step 6  AETH out and back, relayed only by outbound and inbound;
#           USDC from the counterparty refused by the inflow cap and
#           refunded there; Aether Pay's Send (walletapi) out, acked
#   step 7  inbound stopped: relayer -relay-onto-aether (dry run, then
#           for real) and relayer -update-client, signed on Aether
#
#   scripts/rc/injective-path.sh
#
# Uses ports 26656-26658, 9090 (Aether), 26556-26558, 9080 (counterparty),
# 18097 and 18098 (health), 18491 (walletapi). Stop leftovers with: pkill -f "$WORK/bin/"
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-injective-path}
pkill -f "$S/bin/" 2>/dev/null; sleep 1
rm -rf "${S:?}"; mkdir -p $S/bin
cd "$REPO"
for c in aetherd rcgenesis powminer counterpartyd relayer outbound inbound ibcwatch balancecheck walletapi; do
  go build -o $S/bin/$c ./cmd/$c || { echo "FAIL build $c"; exit 1; }
done
fail() { echo "FAIL: $*"; exit 1; }
B=$S/bin/aetherd; C=$S/bin/counterpartyd
ACID=aether-rc-inj; CCID=injective-1; PRICE=0.0001uaeth; CPRICE=0.0001stake
USDC=erc20:0xa00C59fF5a080D2b954d0c75e46E22a0c371235a
AH=$S/a/.aether; CH=$S/c/.cparty; KR="--keyring-backend test"
PASS=$S/pass; printf 'devnet-relayer-passphrase' > $PASS; chmod 600 $PASS

# --- Aether: one founder, fast epochs ---
HOME=$S/a $B init founder --chain-id $ACID --home $AH >/dev/null 2>&1
HOME=$S/a $B keys add miner $KR --home $AH >/dev/null 2>&1
MA=$(HOME=$S/a $B keys show miner -a $KR --home $AH)
python3 - "$S" "$MA" <<'PYEOF'
import json,subprocess,sys
S,ma=sys.argv[1:]
out=subprocess.run([S+"/bin/aetherd","comet","show-validator","--home",f"{S}/a/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/a"})
json.dump([{"name":"founder","consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":ma}],open(S+"/operators.json","w"))
PYEOF
$S/bin/rcgenesis --base $AH/config/genesis.json --operators $S/operators.json --chain-id $ACID \
  --genesis-time $(date -u +%Y-%m-%dT%H:%M:%SZ) --out $S/genesis.json >/dev/null || fail rcgenesis
python3 - "$S/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['pow']['params'].update(initial_difficulty=20000,min_difficulty=1000,difficulty=20000,epoch_length=20,target_block_time=2)
json.dump(g,open(p,'w'),indent=1)
PYEOF
cp $S/genesis.json $AH/config/genesis.json
sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' $AH/config/config.toml
HOME=$S/a $B start --home $AH --minimum-gas-prices $PRICE > $S/aether.log 2>&1 &

# --- the counterparty as injective-1 ---
HOME=$S/c $C init cval --chain-id $CCID --home $CH >/dev/null 2>&1
HOME=$S/c $C keys add val $KR --home $CH >/dev/null 2>&1
HOME=$S/c $C keys add user $KR --home $CH >/dev/null 2>&1
VA=$(HOME=$S/c $C keys show val -a $KR --home $CH); UA=$(HOME=$S/c $C keys show user -a $KR --home $CH)
HOME=$S/c $C genesis add-genesis-account $VA 1000000000000stake --home $CH >/dev/null 2>&1 || fail "cparty genesis account"
HOME=$S/c $C genesis add-genesis-account $UA 1000000000stake,50000000000$USDC --home $CH >/dev/null 2>&1 || fail "cparty user account"
HOME=$S/c $C genesis gentx val 500000000000stake --chain-id $CCID $KR --home $CH >/dev/null 2>&1 || fail gentx
HOME=$S/c $C genesis collect-gentxs --home $CH >/dev/null 2>&1 || fail collect-gentxs
python3 - "$CH/config/genesis.json" <<'PYEOF'
import json,sys
p=sys.argv[1]; g=json.load(open(p))
g['app_state']['staking']['params']['unbonding_time']='1814400s'   # Injective's 21 days
json.dump(g,open(p,'w'),indent=1)
PYEOF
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
HOME=$S/c $C start --home $CH --minimum-gas-prices $CPRICE > $S/cparty.log 2>&1 &

tip() { curl -s localhost:$1/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
for i in $(seq 1 90); do [ "$(tip 26657)" -ge 3 ] && [ "$(tip 26557)" -ge 3 ] && break; sleep 1; done
[ "$(tip 26557)" -ge 3 ] || fail "counterparty didn't start (see $S/cparty.log)"
[ "$(tip 26657)" -ge 3 ] || fail "aether didn't start (see $S/aether.log)"
echo "== both chains up: aether $(tip 26657), $CCID $(tip 26557)"

abal() { HOME=$S/a $B q bank balances $1 --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;d=sys.argv[1];b=json.load(sys.stdin)["balances"];print(next((x["amount"] for x in b if x["denom"]==d),"0"))' "$2"; }
# counterpartyd has no bank query command; balancecheck asks its gRPC.
cbal() { $S/bin/balancecheck --address $1 --grpc localhost:9080 --rpc http://localhost:26557 2>/dev/null | python3 -c 'import re,sys;d=sys.argv[1];print(next((m.group(1) for m in (re.match(r"^\s+(\d+)(\S+)$",l) for l in sys.stdin) if m and m.group(2)==d),"0"))' "$2"; }

# The founder mines a few AETH to pay the relayers.
HOME=$S/a nohup $S/bin/powminer --miner $MA --from miner $KR --chain-id $ACID --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth > $S/miner.log 2>&1 &
for i in $(seq 1 300); do [ "$(abal $MA uaeth)" -ge 12000000 ] && break; sleep 2; done
pkill -f "powminer --miner $MA"; sleep 3
echo "== founder holds $(abal $MA uaeth) uaeth"

R=$S/bin/relayer
RFLAGS="-aether-rpc http://127.0.0.1:26657 -aether-grpc 127.0.0.1:9090 -aether-chain-id $ACID -aether-gas-prices $PRICE
  -cparty-rpc http://127.0.0.1:26557 -cparty-grpc 127.0.0.1:9080 -cparty-chain-id $CCID -cparty-gas-prices $CPRICE"

echo "== step 0: preflight"
$R -preflight $RFLAGS > $S/preflight-1.txt 2>&1 || { cat $S/preflight-1.txt; fail "preflight before the handshake"; }
cat $S/preflight-1.txt
grep -q "no client of $CCID yet" $S/preflight-1.txt || fail "preflight didn't report no path"

echo "== step 1: keys (file keyrings, passphrase files)"
mkdir -p $S/keys/aether $S/keys/inj
printf 'devnet-relayer-passphrase\ndevnet-relayer-passphrase\n' | HOME=$S/a $B keys add relayer-inj --keyring-backend file \
  --keyring-dir $S/keys/aether >/dev/null 2>&1 || fail "aether relayer key"
AR=$(printf 'devnet-relayer-passphrase\n' | HOME=$S/a $B keys show relayer-inj -a --keyring-backend file --keyring-dir $S/keys/aether 2>/dev/null)
[ -n "$AR" ] || fail "aether relayer key address"
$R -new-cparty-key -cparty-key-algo eth_secp256k1 -cparty-key relayer -cparty-home $S/keys/inj -cparty-keyring-passphrase-file $PASS \
  -keyring-backend file > $S/newkey.txt 2>&1 || { cat $S/newkey.txt; fail "new-cparty-key"; }
cat $S/newkey.txt
grep -q "ethsecp256k1" $S/newkey.txt || fail "new key isn't eth_secp256k1"
$R -new-cparty-key -cparty-key-algo eth_secp256k1 -cparty-key relayer -cparty-home $S/keys/inj -cparty-keyring-passphrase-file $PASS \
  -keyring-backend file > /dev/null 2>&1 && fail "a second -new-cparty-key with the same name wasn't refused"
CR=$(awk '/^counterparty relayer: /{print $3}' $S/newkey.txt)
HOME=$S/a $B tx bank send miner $AR 3000000uaeth --chain-id $ACID $KR --home $AH --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y >/dev/null 2>&1
HOME=$S/c $C tx bank send val $CR 100000000stake --chain-id $CCID $KR --home $CH --node tcp://localhost:26557 --gas-prices $CPRICE -y >/dev/null 2>&1
sleep 6
echo "   aether relayer $AR: $(abal $AR uaeth) uaeth; $CCID relayer $CR: $(cbal $CR stake) stake"
[ "$(abal $AR uaeth)" -gt 0 ] && [ "$(cbal $CR stake)" -gt 0 ] || fail "relayer keys not funded"

echo "== step 2: handshake"
$R $RFLAGS -aether-key relayer-inj -aether-home $S/keys/aether -cparty-key relayer -cparty-home $S/keys/inj \
  -cparty-bech32-prefix cparty -keyring-backend file -aether-keyring-passphrase-file $PASS -cparty-keyring-passphrase-file $PASS \
  > $S/handshake.log 2>&1 || { tail -20 $S/handshake.log; fail handshake; }
grep -q "round trip complete" $S/handshake.log || fail "no round trip"
grep -E "created client|channel transfer|connection" $S/handshake.log
AETHER_CLIENT=$(awk '/created client .* on aether/{print $3}' $S/handshake.log)
CPARTY_CLIENT=$(awk '/created client .* on counterparty/{print $3}' $S/handshake.log)
ACH=$(awk '/^channel transfer\/channel-[0-9]+ on aether/{split($2,a,"/");print a[2]}' $S/handshake.log)
CCHAN=$(awk '/^channel transfer\/channel-[0-9]+ on counterparty/{split($2,a,"/");print a[2]}' $S/handshake.log)
echo "   aether $AETHER_CLIENT $ACH  <->  $CCID $CPARTY_CLIENT $CCHAN"

$R -preflight $RFLAGS > $S/preflight-2.txt 2>&1 || { cat $S/preflight-2.txt; fail "preflight after the handshake"; }
grep "existing paths" $S/preflight-2.txt
grep -q "A handshake would open a second path" $S/preflight-2.txt || fail "preflight didn't see the path"
grep -q "the inflow cap lets nothing in on it" $S/preflight-2.txt || fail "preflight didn't report an empty listing"

echo "== steps 3 and 4: outbound (onto $CCID) and inbound (onto Aether)"
# 2 s blocks make Aether's unbonding analog (43,200 blocks) 24 h, so
# the counterparty's client of Aether trusts for 16 h here, not ~41 h
# as on aether-1: outbound's warning is lowered to match.
$S/bin/outbound --aether-rpc http://127.0.0.1:26657 --cparty-rpc http://127.0.0.1:26557 --cparty-grpc 127.0.0.1:9080 \
  --cparty-chain-id $CCID --cparty-home $S/keys/inj --cparty-key relayer --cparty-gas-prices $CPRICE \
  --keyring-backend file --keyring-passphrase-file $PASS --client-id $CPARTY_CLIENT --interval 3s --listen 127.0.0.1:18097 \
  --expiry-warning 8h \
  > $S/outbound.log 2>&1 &
AETHER_KEYRING_PASSPHRASE_FILE=$PASS $S/bin/inbound --aether-rpc http://127.0.0.1:26657 --aether-grpc 127.0.0.1:9090 \
  --aether-chain-id $ACID --aether-home $S/keys/aether --aether-key relayer-inj --keyring-backend file \
  --cparty-rpc http://127.0.0.1:26557 --cparty-chain-id $CCID --client-id $AETHER_CLIENT --interval 3s --listen 127.0.0.1:18098 \
  > $S/inbound.log 2>&1 &
sleep 12
for p in 18097 18098; do echo "   healthz $p: $(curl -s 127.0.0.1:$p/healthz | head -c 300)"; done

echo "== step 5: ibcwatch"
$S/bin/ibcwatch -once -watch "aether's client of $CCID,http://127.0.0.1:26657,$AETHER_CLIENT" \
  -watch "$CCID's client of aether,http://127.0.0.1:26557,$CPARTY_CLIENT" 2>&1 | tail -4

echo "== step 6: AETH out and back, relayed only by outbound and inbound"
VOUCHER=$(python3 -c "import hashlib,sys;print('ibc/'+hashlib.sha256(('transfer/'+sys.argv[1]+'/uaeth').encode()).hexdigest().upper())" $CCHAN)
HOME=$S/a $B tx ibc-transfer transfer transfer $ACH $UA 2000000uaeth --from miner --chain-id $ACID $KR --home $AH --node tcp://localhost:26657 \
  --gas-prices $PRICE --gas 400000 -y >/dev/null 2>&1 || fail "aether send"
for i in $(seq 1 60); do [ "$(cbal $UA $VOUCHER)" = 2000000 ] && break; sleep 1; done
[ "$(cbal $UA $VOUCHER)" = 2000000 ] || fail "2 AETH didn't arrive on $CCID"
echo "   2 AETH arrived on $CCID as $VOUCHER after ${i}s"
for i in $(seq 1 60); do
  n=$(HOME=$S/a $B q ibc channel packet-commitments transfer $ACH --node tcp://localhost:26657 -o json 2>/dev/null | python3 -c 'import json,sys;print(len(json.load(sys.stdin).get("commitments",[])))')
  [ "$n" = 0 ] && break; sleep 1
done
[ "$n" = 0 ] || fail "the acknowledgement never cleared Aether's commitment"
echo "   inbound brought the acknowledgement back; Aether's commitment cleared"
before=$(abal $MA uaeth)
HOME=$S/c $C tx ibc-transfer transfer transfer $CCHAN $MA 1000000$VOUCHER --chain-id $CCID $KR --home $CH --node tcp://localhost:26557 \
  --from user --gas-prices $CPRICE -y >/dev/null 2>&1 || fail "send home"
for i in $(seq 1 60); do [ "$(abal $MA uaeth)" -gt "$before" ] && break; sleep 1; done
[ "$(abal $MA uaeth)" -gt "$before" ] || fail "AETH didn't come home"
echo "   1 AETH came home after ${i}s: native AETH passes the inflow cap"

echo "== step 6: USDC from $CCID, not listed on Aether: refused and refunded"
ubefore=$(cbal $UA $USDC)
HOME=$S/c $C tx ibc-transfer transfer transfer $CCHAN $MA 1000000$USDC --chain-id $CCID $KR --home $CH --node tcp://localhost:26557 \
  --from user --gas-prices $CPRICE -y >/dev/null 2>&1 || fail "usdc send"
sleep 3
mid=$(cbal $UA $USDC)
[ "$mid" -lt "$ubefore" ] || fail "the USDC send didn't leave the user's account"
for i in $(seq 1 60); do [ "$(cbal $UA $USDC)" = "$ubefore" ] && break; sleep 1; done
[ "$(cbal $UA $USDC)" = "$ubefore" ] || fail "the refused USDC wasn't refunded on $CCID"
VUSDC=$(python3 -c "import hashlib,sys;print('ibc/'+hashlib.sha256(('transfer/'+sys.argv[1]+'/'+sys.argv[2]).encode()).hexdigest().upper())" $ACH $USDC)
[ "$(abal $MA $VUSDC)" = 0 ] || fail "USDC was minted on Aether"
echo "   refused on Aether (nothing minted), refunded on $CCID after ${i}s"
echo "== step 6: the relayer's own key sends with -send (the live checks on aether-1; no Aether keyring opened)"
# With -send-to the relayer opens only the counterparty keyring, so a
# wrong Aether passphrase file must not matter.
echo wrong-passphrase > $S/wrong-pass; chmod 600 $S/wrong-pass
SFLAGS="-cparty-rpc http://127.0.0.1:26557 -cparty-grpc 127.0.0.1:9080 -cparty-chain-id $CCID -cparty-gas-prices $CPRICE
  -cparty-bech32-prefix cparty -cparty-key relayer -cparty-home $S/keys/inj -keyring-backend file
  -cparty-keyring-passphrase-file $PASS -aether-keyring-passphrase-file $S/wrong-pass -send-channel $CCHAN -send-to $AR"
# The relayer key also pays outbound's fees, so the refund is checked as
# "back up by nearly all of it", with nothing minted on Aether.
sbefore=$(cbal $CR stake)
$R $SFLAGS -send 10000000stake > $S/send-stake.txt 2>&1 || { cat $S/send-stake.txt; fail "-send 10000000stake"; }
cat $S/send-stake.txt
sleep 3
smid=$(cbal $CR stake)
# (cbal reads two blocks behind the tip, so wait on the balance itself.)
for i in $(seq 1 60); do safter=$(cbal $CR stake); [ "$(( safter - smid ))" -gt 9990000 ] && break; sleep 1; done
[ "$(( safter - smid ))" -gt 9990000 ] || fail "the refused 10000000stake wasn't refunded (before $sbefore, after sending $smid, now $safter)"
VSTAKE=$(python3 -c "import hashlib,sys;print('ibc/'+hashlib.sha256(('transfer/'+sys.argv[1]+'/stake').encode()).hexdigest().upper())" $ACH)
[ "$(abal $AR $VSTAKE)" = 0 ] || fail "stake was minted on Aether"
echo "   10000000stake refused on Aether (nothing minted) and refunded to the relayer key on $CCID after ${i}s"
HOME=$S/c $C tx bank send user $CR 100000$VOUCHER --chain-id $CCID $KR --home $CH --node tcp://localhost:26557 --gas-prices $CPRICE -y >/dev/null 2>&1
sleep 4
abefore=$(abal $AR uaeth)
$R $SFLAGS -send 100000$VOUCHER > $S/send-voucher.txt 2>&1 || { cat $S/send-voucher.txt; fail "-send the voucher home"; }
cat $S/send-voucher.txt
# $AR also pays inbound's fees on Aether: up by nearly all of it.
for i in $(seq 1 60); do [ "$(abal $AR uaeth)" -gt "$(( abefore + 99000 ))" ] && break; sleep 1; done
[ "$(abal $AR uaeth)" -gt "$(( abefore + 99000 ))" ] || fail "the voucher sent with -send didn't come home"
echo "   0.1 AETH sent home with -send arrived on Aether after ${i}s"

grep -c "relayed" $S/inbound.log >/dev/null && echo "   inbound: $(grep -c 'relayed' $S/inbound.log) relay lines; outbound: $(grep -c 'relayed' $S/outbound.log) relay lines"
for p in 18097 18098; do curl -s 127.0.0.1:$p/healthz | python3 -c 'import json,sys;d=json.load(sys.stdin);r=d.get("relayed",{});print("   healthz", sys.argv[1], "ok" if d.get("ok") else "NOT OK: "+str(d.get("last_error")), r)' $p 2>/dev/null; done
for p in 18097 18098; do curl -s 127.0.0.1:$p/healthz | grep -q '"ok":true' || fail "health $p not ok"; done
echo "== step 6: Aether Pay's Send to the other chain (walletapi /api/ibc/send), relayed by outbound and inbound"
PAYTOKEN=devnet-wallet-token; PAYAPI=http://127.0.0.1:18491
AETHER_WALLET_TOKEN=$PAYTOKEN $S/bin/walletapi --keyring-dir $S/pay --keyring-backend test --grpc localhost:9090 --rpc http://localhost:26657 \
  --chain-id $ACID --explorer "" --osmosis-channel $ACH --osmosis-prefix cparty --port 18491 > $S/walletapi.log 2>&1 &
papi() { local m=$1 p=$2; shift 2; curl -s -m 60 -X $m -H "X-Wallet-Token: $PAYTOKEN" -H 'Content-Type: application/json' "$PAYAPI$p" "$@"; }
pget() { python3 -c 'import json,sys
try: print(json.load(sys.stdin).get(sys.argv[1], ""))
except Exception: print("")' "$1"; }
for i in $(seq 1 30); do [ "$(curl -s -o /dev/null -w '%{http_code}' $PAYAPI/api/version)" != 000 ] && break; sleep 1; done
PAYADDR=$(papi POST /api/accounts/create -d '{"name":"pay"}' | pget address)
[ -n "$PAYADDR" ] || { tail -5 $S/walletapi.log; fail "walletapi made no account"; }
HOME=$S/a $B tx bank send miner $PAYADDR 1000000uaeth --chain-id $ACID $KR --home $AH --node tcp://localhost:26657 --gas-prices $PRICE --gas 400000 -y >/dev/null 2>&1
for i in $(seq 1 20); do [ "$(abal $PAYADDR uaeth)" = 1000000 ] && break; sleep 1; done
[ "$(abal $PAYADDR uaeth)" = 1000000 ] || fail "walletapi's account wasn't funded"
vbefore=$(cbal $UA $VOUCHER)
r=$(papi POST /api/ibc/send -d "{\"from\":\"pay\",\"to\":\"$UA\",\"amount\":\"200000\"}")
PAYTX=$(echo "$r" | pget tx_hash)
[ -n "$PAYTX" ] || fail "walletapi /api/ibc/send: $(echo "$r" | cut -c1-300)"
for i in $(seq 1 90); do st=$(papi GET "/api/ibc/status?tx=$PAYTX" | pget status); [ "$st" = acked ] && break; sleep 1; done
[ "$st" = acked ] || fail "walletapi's send was never acknowledged (status: $st)"
[ "$(cbal $UA $VOUCHER)" = "$(( vbefore + 200000 ))" ] || fail "walletapi's 0.2 AETH didn't arrive on $CCID"
echo "   0.2 AETH from $PAYADDR arrived on $CCID and was acknowledged on Aether after ${i}s ($PAYTX)"
r=$(papi POST /api/ibc/send -d "{\"from\":\"pay\",\"to\":\"$MA\",\"amount\":\"1000\"}")
echo "$r" | grep -qi "cparty1" || fail "walletapi sent to an address of the wrong chain: $(echo "$r" | cut -c1-200)"
echo "   a recipient with Aether's prefix is refused before signing"
pkill -f "$S/bin/walletapi"

echo "== step 7: with inbound stopped, the relayer's one-shot modes (docs/INJECTIVE-MAINNET.md, If something goes wrong)"
# What an operator runs by hand when inbound or Helicase is down: both
# sign on Aether from the relayer's encrypted keyring, in a fresh process.
pkill -f "$S/bin/inbound"; sleep 2
OFLAGS="$RFLAGS -aether-key relayer-inj -aether-home $S/keys/aether -cparty-bech32-prefix cparty -keyring-backend file
  -aether-keyring-passphrase-file $PASS -cparty-keyring-passphrase-file $PASS"
before=$(abal $MA uaeth)
HOME=$S/c $C tx ibc-transfer transfer transfer $CCHAN $MA 300000$VOUCHER --chain-id $CCID $KR --home $CH --node tcp://localhost:26557 \
  --from user --gas-prices $CPRICE -y >/dev/null 2>&1 || fail "send home for the one-shot relay"
sleep 8
[ "$(abal $MA uaeth)" = "$before" ] || fail "the transfer arrived with inbound stopped: something else relays onto Aether"
$R $OFLAGS -relay-onto-aether $AETHER_CLIENT -relay-dry-run > $S/relay-dry.txt 2>&1 || { cat $S/relay-dry.txt; fail "-relay-onto-aether -relay-dry-run"; }
cat $S/relay-dry.txt
grep -q "1 packets" $S/relay-dry.txt || fail "the dry run didn't find the one pending packet"
grep -q "dry run: nothing signed or sent" $S/relay-dry.txt || fail "the dry run didn't say it sent nothing"
[ "$(abal $MA uaeth)" = "$before" ] || fail "the dry run relayed"
$R $OFLAGS -relay-onto-aether $AETHER_CLIENT > $S/relay-onto.txt 2>&1 || { cat $S/relay-onto.txt; fail "-relay-onto-aether"; }
cat $S/relay-onto.txt
grep -q "relayed in one transaction signed by $AR" $S/relay-onto.txt || fail "-relay-onto-aether didn't relay as $AR"
for i in $(seq 1 30); do [ "$(abal $MA uaeth)" = "$(( before + 300000 ))" ] && break; sleep 1; done
[ "$(abal $MA uaeth)" = "$(( before + 300000 ))" ] || fail "0.3 AETH relayed by hand didn't arrive"
echo "   0.3 AETH arrived, relayed by -relay-onto-aether alone"
sleep 5
$R $OFLAGS -update-client $AETHER_CLIENT > $S/update-client.txt 2>&1 || { cat $S/update-client.txt; fail "-update-client"; }
cat $S/update-client.txt
grep -q "$AETHER_CLIENT is at the counterparty's tip" $S/update-client.txt || fail "-update-client didn't reach the tip"
grep -qE "$AETHER_CLIENT: [0-9]+ -> [0-9]+" $S/update-client.txt || fail "-update-client sent no update"
pkill -f "$S/bin/"
echo "PASS: injective path rehearsal ($S)"
