#!/bin/bash
# tmkms (softsign) as an aether validator's remote signer, on a
# one-validator aether-rc-kms devnet (ports +20000 beside other devnets);
# docs/REMOTE-SIGNER.md. Builds aetherd and rcgenesis from this checkout,
# and tmkms with cargo (once, into $WORK/tmkms):
#
#   bash scripts/rc/tmkms-devnet.sh
set -u
REPO=$(cd "$(dirname "$0")/../.." && pwd)
S=${WORK:-${TMPDIR:-/tmp}/aether-tmkms}; mkdir -p $S/bin
B=$S/bin; T=$S/tmkms/bin/tmkms
(cd "$REPO" && go build -o $B/aetherd ./cmd/aetherd && go build -o $B/rcgenesis ./cmd/rcgenesis) || { echo "FAIL build"; exit 1; }
[ -x $T ] || CARGO_TARGET_DIR=$S/target cargo install tmkms --version 0.15.0 --features softsign --locked --root $S/tmkms || { echo "FAIL tmkms"; exit 1; }
pkill -f "$S/bin/aetherd" 2>/dev/null; pkill -f "$T start" 2>/dev/null; sleep 1
rm -rf $S/a $S/kms $S/*.log; mkdir -p $S/a $S/kms
CID=aether-rc-kms; AH=$S/a/.aether
HOME=$S/a $B/aetherd init v --chain-id $CID --home $AH >/dev/null 2>&1
HOME=$S/a $B/aetherd keys add miner --keyring-backend test --home $AH >/dev/null 2>&1
MA=$(HOME=$S/a $B/aetherd keys show miner -a --keyring-backend test --home $AH)
python3 - "$S" "$MA" <<'PY'
import json,subprocess,sys
S,ma=sys.argv[1:]
out=subprocess.run([S+"/bin/aetherd","comet","show-validator","--home",f"{S}/a/.aether"],capture_output=True,text=True,env={"HOME":f"{S}/a"})
json.dump([{"name":"v","consensus_pubkey":json.loads(out.stdout or out.stderr),"miner":ma}],open(S+"/operators.json","w"))
PY
$B/rcgenesis --base $AH/config/genesis.json --operators $S/operators.json --chain-id $CID --genesis-time $(date -u +%Y-%m-%dT%H:%M:%SZ) --out $AH/config/genesis.json.new >/dev/null || exit 1
mv $AH/config/genesis.json.new $AH/config/genesis.json
A=$AH/config
sed -i -e 's/^timeout_commit = .*/timeout_commit = "2s"/' -e 's/^pprof_laddr = .*/pprof_laddr = ""/' \
  -e 's#laddr = "tcp://127.0.0.1:26657"#laddr = "tcp://127.0.0.1:46657"#' -e 's#laddr = "tcp://0.0.0.0:26656"#laddr = "tcp://0.0.0.0:46656"#' \
  -e 's#^proxy_app = .*#proxy_app = "tcp://127.0.0.1:46658"#' \
  -e 's#^priv_validator_laddr = .*#priv_validator_laddr = "tcp://127.0.0.1:46659"#' $A/config.toml
sed -i -e 's#address = "localhost:9090"#address = "localhost:9290"#' -e 's#address = "0.0.0.0:9090"#address = "0.0.0.0:9290"#' \
  -e 's#address = "tcp://localhost:1317"#address = "tcp://localhost:1517"#' -e 's#address = "tcp://0.0.0.0:1317"#address = "tcp://0.0.0.0:1517"#' $A/app.toml

# The consensus key moves into tmkms; the node keeps none.
$T softsign import $A/priv_validator_key.json $S/kms/consensus.key >/dev/null
$T softsign keygen -t secret $S/kms/identity.key >/dev/null 2>&1 || $T softsign keygen $S/kms/identity.key
PUB=$(python3 -c "import json;print(json.load(open('$A/priv_validator_key.json'))['pub_key']['value'])")
mv $A/priv_validator_key.json $S/kms/priv_validator_key.json.moved
cat > $S/kms/tmkms.toml <<TOML
[[chain]]
id = "$CID"
key_format = { type = "bech32", account_key_prefix = "aetherpub", consensus_key_prefix = "aethervalconspub" }
state_file = "$S/kms/state.json"

[[validator]]
chain_id = "$CID"
addr = "tcp://127.0.0.1:46659"
secret_key = "$S/kms/identity.key"
protocol_version = "v0.38"
reconnect = true

[[providers.softsign]]
chain_ids = ["$CID"]
key_type = "consensus"
path = "$S/kms/consensus.key"
TOML
echo '{"height":"0","round":"0","step":0,"block_id":null}' > $S/kms/state.json

tip() { curl -s localhost:46657/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])' 2>/dev/null || echo 0; }
# tmkms first: it dials the node every second until the node listens.
$T start -c $S/kms/tmkms.toml > $S/kms.log 2>&1 &
sleep 1
HOME=$S/a $B/aetherd start --home $AH --minimum-gas-prices 0.0001uaeth > $S/a.log 2>&1 &
for i in $(seq 1 60); do [ "$(tip)" -ge 10 ] && break; sleep 1; done
echo "== with tmkms: tip $(tip) after ${i}s"
echo "   validator pubkey in genesis: $PUB"
echo "   pubkey the node reports:     $(curl -s localhost:46657/status | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["validator_info"]["pub_key"]["value"])')"
echo "   signatures in block 10's commit: $(curl -s 'localhost:46657/commit?height=10' | python3 -c 'import json,sys;s=json.load(sys.stdin)["result"]["signed_header"]["commit"]["signatures"];print([x["block_id_flag"] for x in s])')"
echo "   key file on the node (a decoy aetherd made, never used): $(python3 -c "import json;print(json.load(open('$A/priv_validator_key.json'))['pub_key']['value'])")"
echo "   tmkms state: $(cat $S/kms/state.json)"

echo "== stop tmkms: blocks stop"
pkill -f "$T start"; sleep 3; H1=$(tip); sleep 10; H2=$(tip)
echo "   tip $H1 then $H2 ten seconds later"
echo "== restart tmkms: blocks resume"
$T start -c $S/kms/tmkms.toml >> $S/kms.log 2>&1 &
sleep 15; echo "   tip $(tip)"
echo "== tmkms log (signing lines)"; grep -c "signed PreVote\|signed PreCommit\|signed Proposal" $S/kms.log | sed 's/^/   signed messages: /'
grep -i "error\|double" $S/kms.log | head -5
pkill -f "$S/bin/aetherd"; pkill -f "$T start"
