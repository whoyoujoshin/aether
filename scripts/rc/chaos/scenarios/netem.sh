#!/bin/bash
# Latency, packet loss and a flaky link on one validator: peer-1's Wi-Fi on the testnet (October 2026).
#
# The testnet then: peer-1 was on a 2.4 GHz Wi-Fi link with 20% packet
# loss and pings up to 423 ms. Its precommits missed commits in bursts of
# 5 to 25 blocks (25 to 41% missed), and the liveness rule of the time
# (60 blocks) removed it again and again. On 5 GHz (no loss, 74 ms worst)
# it held its seat.
#
# Here: four equal validators, every pair peered; v1 is the one with the
# bad link (every link of v1 gets the fault; loss is emulated as TCP shows
# it: a retransmission timeout of delay, head of line). Each row is
# BLOCKS blocks at aether-1's timeout_commit (5 s); then the worst rows
# again at timeout_commit 1 s, the setting aether-1's first outside
# validator was advised to try.
#
#   scripts/rc/chaos/run.sh netem      # about 45 minutes
. "$(dirname "$0")/../lib.sh"
BLOCKS=${BLOCKS:-36}
TC=5s
chaos_init netem
NODES="v1 v2 v3 v4"
VALIDATORS="v1:25 v2:25 v3:25 v4:25"
LINKS="v1>v2 v1>v3 v1>v4 v2>v3 v2>v4 v3>v4"
TIPNODES="v2 v3"
net_build; start_all
wait_height 3 90 || { echo "FAIL: no blocks"; exit 1; }

thead() {
  report ""
  report "**timeout_commit $1**"
  report ""
  report "| Fault on v1's links | Blocks | Mean block time (s) | Longest gap (s) | Blocks decided after round 0 | v1's precommits: commit / nil / absent | v1 missed | Blocks v1 proposed |"
  report "|---|---|---|---|---|---|---|---|"
}
row() { # label fault-query [blocks]
  px "node=v1&delay=0&jitter=0&loss=0&hold=0"; wait_blocks 3 120
  px "node=v1&$2"
  local h0; h0=$(tip)
  wait_blocks ${3:-$BLOCKS} 1800
  local j; j=$(python3 $CHAOS_DIR/measure.py blocks $(anyrpc "$TIPNODES") $((h0+1)) $(( $(tip) - 1 )) $S/names.json --json)
  px "node=v1&delay=0&jitter=0&loss=0&hold=0"
  report "| $1 | $(echo "$j" | python3 -c 'import json,sys
j=json.load(sys.stdin); d=j["validators"]["v1"]
print("%d | %.2f | %.1f | %d (highest round %d) | %d / %d / %d | %.0f%% | %d"%(j["blocks"],j["mean_s"],j["max_gap_s"],j["late_round_blocks"],j["max_round"],d["commit"],d["nil"],d["absent"],100*(d["nil"]+d["absent"])/max(1,d["seated"]),j["proposed"].get("v1",0)))') |"
}
flaky() { # hold v1's links H seconds out of every P, until the flag file goes
  ( while [ -f $S/flaky ]; do px "node=v1&hold=1"; sleep $1; px "node=v1&hold=0"; sleep $(( $2 - $1 )); done ) &
}
matrix() {
  row "none (baseline)" "delay=0"
  row "100 ms delay" "delay=100"
  row "300 ms delay, 100 ms jitter" "delay=300&jitter=100"
  row "1 s delay" "delay=1000"
  row "2.5 s delay" "delay=2500"
  row "50 ms delay, 5% loss" "delay=50&loss=5"
  row "200 ms delay, 200 ms jitter, 20% loss (peer-1's 2.4 GHz link)" "delay=200&jitter=200&loss=20&rto=400"
  touch $S/flaky; flaky 20 60
  row "link passes nothing for 20 s of every 60 s" "delay=40"
  rm -f $S/flaky; sleep 25
}
thead "5 s (aether-1)"
matrix
for n in $NODES; do cfg $n consensus timeout_commit '"1s"'; done
for n in $NODES; do stop $n; start $n; sleep 12; done
BLOCKS=$(( BLOCKS * 3 ))
thead "1 s"
row "none (baseline)" "delay=0"
row "300 ms delay, 100 ms jitter" "delay=300&jitter=100"
row "1 s delay" "delay=1000"
row "200 ms delay, 200 ms jitter, 20% loss (peer-1's 2.4 GHz link)" "delay=200&jitter=200&loss=20&rto=400"
touch $S/flaky; flaky 20 60
row "link passes nothing for 20 s of every 60 s" "delay=40"
rm -f $S/flaky; sleep 25
report ""
report "App hashes: $(apphashes $(( $(tip) - 2 )))"
chaos_done
