#!/bin/bash
# A rolling binary swap, double_sign_check_height, and a halt-height restart: aether-1's swaps (v1.0.4 to v1.0.28).
#
# aether-1: every release is swapped full nodes first, the founder's
# validator (London) last. London's restart has stopped the chain when it
# was the only validator (v1.0.4: 2 minutes, a script stopped it without
# starting it), and with double_sign_check_height = 10 it exited and was
# restarted by systemd for 70 s (12-11), 110 s (12-19) and 105 s (12-22)
# before it signed again; the setting had to be 0 while London held over
# a third.
#
# Here: lon (about 40%) behind sentries s1 and s2; v2, v3, v4 (about 20%
# each); a public node. All run aetherd "v1"; "v2" is the same code with
# another version string, so the same rules in different bytes.
#   1. Rolling swap in aether-1's order: pub, s1, s2, v2, v3, v4, lon.
#   2. double_sign_check_height = 10 on v2 (under a third), then on lon
#      (over a third), each under a supervisor that restarts it 5 s after
#      it exits (Restart=on-failure, RestartSec=5).
#   3. halt-height: every node halts at H; then they are started again,
#      lon last.
#
#   scripts/rc/chaos/run.sh swap-halt      # about 30 minutes
. "$(dirname "$0")/../lib.sh"
EPOCH=${EPOCH_SWAP:-40}; DIFF=${DIFF_SWAP:-5000}   # more finds an epoch: steadier shares
chaos_init swap-halt
(cd "$REPO" && GOTOOLCHAIN=go$(awk '$1 == "go" { print $2; exit }' go.mod) CGO_ENABLED=0 GOFLAGS=-mod=readonly go build -trimpath -buildvcs=false \
  -ldflags="-buildid= -X github.com/cosmos/cosmos-sdk/version.Version=chaos-v2" -o $BIN/aetherd-v2 ./cmd/aetherd) || exit 1
say "v1 $(sha256sum $BIN/aetherd | cut -c1-12)…  v2 $(sha256sum $BIN/aetherd-v2 | cut -c1-12)…"
NODES="lon s1 s2 v2 v3 v4 pub"
VALIDATORS="lon:40 v2:20 v3:20 v4:20"
LINKS="lon>s1 lon>s2 v2>s1 v3>s1 v4>s1 v2>s2 v3>s2 v4>s2 v2>v3 v3>v4 v2>v4 s1>s2 pub>s1"
TIPNODES="v3 v4 lon"
net_build
for n in $NODES; do cp $BIN/aetherd $S/aetherd-$n; NODE_BIN[$n]=$S/aetherd-$n; done
start_all
wait_height 3 90 || { echo "FAIL: no blocks"; exit 1; }
MINE_VIA=v3 TOL=6 seat_settle "$VALIDATORS"
sampler 1

report "### 1. Rolling swap, aether-1's order"
report ""
report "Powers: $(vals | sed 's/^height [0-9]*: //')."
report ""
report "| Node | Its share | Down for (s) | Blocks made while it was down | Longest gap between blocks around its swap (s) | Signing (or at the tip) again after start (s) |"
report "|---|---|---|---|---|---|"
for n in pub s1 s2 v2 v3 v4 lon; do
  wait_blocks 8 120
  h0=$(tip); p=-; is_validator $n && p="$(powerof $n)%"
  t0=$(date +%s.%N); stop $n; cp $BIN/aetherd-v2 $S/aetherd-$n; sleep ${SWAP_DOWN_S:-5}; hd=$(tip)
  start $n; t1=$(date +%s.%N)
  if is_validator $n; then
    for i in $(seq 1 600); do t=$(tip); [ "$(signed $n $((t-1)))" = commit ] && [ $t -gt $((hd+1)) ] && break; sleep 0.5; done
  else
    for i in $(seq 1 600); do t=$(tipof $n); [ "$t" != -1 ] && [ $t -ge $(( $(tip) - 1 )) ] && break; sleep 0.5; done
  fi
  t2=$(date +%s.%N); wait_blocks 3 60
  gap=$(python3 $CHAOS_DIR/measure.py blocks $(anyrpc "$TIPNODES") $((h0-2)) $(( $(tip) - 1 )) $S/names.json --json | python3 -c 'import json,sys;print(json.load(sys.stdin)["max_gap_s"])')
  report "| $n | $p | $(python3 -c "print('%.1f'%($t1-$t0))") | $((hd-h0)) | $gap | $(python3 -c "print('%.1f'%($t2-$t1))") |"
done
report ""
report "Every node on v2: $(for n in $NODES; do printf '%s ' "$(sha256sum $S/aetherd-$n | cut -c1-8)"; done). App hashes: $(apphashes $(( $(tip) - 2 )))"

report ""
report "### 2. double_sign_check_height = 10"
report ""
report "| Validator | Its share | double_sign_check_height | Times it exited and was restarted | Blocks made in the first 90 s | Signing again after (s) |"
report "|---|---|---|---|---|---|"
dsc() { # node value
  local n=$1; wait_blocks 8 120
  cfg $n consensus double_sign_check_height $2
  local p; p=$(powerof $n); local h0; h0=$(tip)
  stop $n; sleep 2; : > $S/log/$n.log
  start $n; supervise $n; local t0; t0=$(date +%s); local sig="not in 90 s" b90=""
  for i in $(seq 1 180); do
    t=$(tip); [ $t -gt $((h0+2)) ] && [ "$(signed $n $((t-1)))" = commit ] && { sig=$(( $(date +%s) - t0 )); break; }
    [ $(( $(date +%s) - t0 )) -ge 90 ] && break
    sleep 0.5
  done
  while [ $(( $(date +%s) - t0 )) -lt 90 ] && [ "$sig" = "not in 90 s" ]; do sleep 1; done
  b90=$(( $(tip) - h0 ))
  report "| $n | $p% | $2 | $(cat $S/restarts.$n) | $b90$([ "$sig" != "not in 90 s" ] && echo ' (until it signed)') | $sig |"
  supervise_stop $n
  if [ "$sig" = "not in 90 s" ]; then
    report ""
    report "$n's log: \`$(grep -h -m1 -o 'found signature from the same key[^"]*\|double sign[^"]*' $S/log/$n.log | sed 's/\x1b\[[0-9;]*m//g' | cut -c1-160)\`. Set back to 0 and started: next block $(stop $n 2>/dev/null; kill9 $n 2>/dev/null; cfg $n consensus double_sign_check_height 0; start $n; next_block_after 300) s later."
    report ""
  fi
}
dsc v2 0
dsc v2 10
dsc lon 0
dsc lon 10
cfg v2 consensus double_sign_check_height 0

report ""
report "### 3. halt-height"
report ""
wait_blocks 10 120
HH=$(( $(tip) + 80 ))
for n in $NODES; do appcfg $n "" halt-height $HH; stop $n; start $n; sleep 6; done
say "halt-height $HH set on every node (tip $(tip))"
for i in $(seq 1 300); do
  a=0; for n in $NODES; do alive $n && a=$((a+1)); done
  t=$(tip); [ $t -ge $((HH-1)) ] && sleep 15 && break
  sleep 1
done
report "halt-height $HH on every node (set by a rolling restart). At H: $(for n in $NODES; do printf '%s %s (last block %s); ' $n "$(alive $n && echo 'process up' || echo exited)" "$(tipof $n)"; done)"
report ""
report "Log at the halt: \`$(grep -h -m1 -o 'halt per configuration[^"]*' $S/log/v3.log | sed 's/\x1b\[[0-9;]*m//g' | cut -c1-120)\`; CONSENSUS FAILURE lines: $(cat $S/log/*.log | grep -c 'CONSENSUS FAILURE')."
# the powers of the set that must come back: read from a halted node, whose RPC still answers
vals > $S/powers.before
report ""
report "Powers at the halt: $(sed 's/^height [0-9]*: //' $S/powers.before)."
for n in $NODES; do alive $n && stop $n; done
for n in $NODES; do appcfg $n "" halt-height 0; done
report ""
report "| Started (in this order) | Power back | Tip 20 s later |"
report "|---|---|---|"
back=0
for n in pub s1 s2 v2 v3 v4 lon; do
  start $n
  if is_validator $n; then
    pw=$(tr ' ' '\n' < $S/powers.before | grep -A1 -x "$n" | tail -1 | tr -d '%'); back=$(python3 -c "print(round($back+${pw:-0},1))")
  fi
  sleep 20
  report "| $n | $back% | $(tipof $n) |"
done 2>/dev/null
wait_blocks 15 120
report ""
report "$(blocks $((HH-3)) $(( $(tip) - 1 )))"
report ""
report "App hashes: $(apphashes $(( $(tip) - 2 )))"
chaos_done
