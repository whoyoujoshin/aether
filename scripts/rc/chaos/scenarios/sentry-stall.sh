#!/bin/bash
# A sentry that stalls: aether-1 on 2026-12-17 (stall at 210,653) and
# 2026-12-19 (Tokyo down for seven hours).
#
# aether-1 then: the founder's validator (London, 44.5% of the power) was
# private, its only peer one sentry (Tokyo main); the other validators
# (55.5% between them) reached it through that sentry too. The sentry
# stalled under memory pressure and passed proposals 6 to 100 s late, so
# neither side saw 2/3 in time: no block for 24 minutes. After it London
# got a second private peer (sync4), and on 12-19 the same sentry's
# seven-hour outage stopped no blocks.
#
# Here: lon (about 44%) behind sentries s1 and s2, three other validators
# (v2, v3, v4) that peer with each other and with both sentries, and a
# public node behind s1 only. Once the powers have settled every miner
# stops, so they stay put through the faults. Part 1 replays the stall with lon's link to
# s2 cut (one sentry) and then with both; the stall is a frozen process
# (SIGSTOP: sockets stay open, nothing answers), 8 s of delay on every
# link of s1, or s1's links cut. Part 2 measures how long a node takes to
# find its sentry again after an outage, with CometBFT's default redial
# backoff and with persistent_peers_max_dial_period set.
#
#   scripts/rc/chaos/run.sh sentry-stall      # about 35 minutes
. "$(dirname "$0")/../lib.sh"
FAULT_S=${FAULT_S:-90}

chaos_init sentry-stall
NODES="lon s1 s2 v2 v3 v4 pub"
VALIDATORS="lon:44 v2:19 v3:19 v4:18"
LINKS="lon>s1 lon>s2 v2>s1 v3>s1 v4>s1 v2>s2 v3>s2 v4>s2 v2>v3 v3>v4 v2>v4 s1>s2 pub>s1"
TIPNODES="v2 lon v3"
net_build; start_all
wait_height 3 90 || { echo "FAIL: no blocks"; exit 1; }
TOL=5 seat_settle "$VALIDATORS"
seat_freeze
sampler 1

report "### Part 1: the sentry stalls for $FAULT_S s"
report ""
report "Powers when the faults began: $(vals | sed 's/^height [0-9]*: //')."
report ""
report "| Sentries lon can reach | lon's share | Fault on s1 | Blocks made during the fault | Longest gap between blocks (s) | First block after the fault ended (s) | Blocks decided after round 0 | lon's precommits: commit / nil / absent | Public node behind s1: most blocks behind |"
report "|---|---|---|---|---|---|---|---|---|"

phase() { # topology label start stop
  local h0 h1 rec t0 t1
  wait_blocks 10 120
  h0=$(tip); t0=$(now); local p; p=$(powerof lon)
  say "--- $1, $2: fault on (tip $h0)"
  eval "$3"; sleep $FAULT_S; h1=$(tip)
  say "    fault off (tip $h1)"
  eval "$4"; rec=$(next_block_after 600)
  wait_blocks 12 300; t1=$(now)
  local j; j=$(python3 $CHAOS_DIR/measure.py blocks $(anyrpc "$TIPNODES") $h0 $(( $(tip) - 1 )) $S/names.json --json)
  local lag; lag=$(stalls --from $t0 --to $t1 | awk '/^  pub / {print $4}')
  report "| $1 | $p% | $2 | $((h1-h0)) | $(echo "$j" | python3 -c 'import json,sys;j=json.load(sys.stdin);d=j["validators"]["lon"];print("%s | REC | %d (highest round %d) | %d / %d / %d"%(j["max_gap_s"],j["late_round_blocks"],j["max_round"],d["commit"],d["nil"],d["absent"]))' | sed "s/REC/$rec/") | $lag |"
}

px "link=lon>s2&down=1"; sleep 5
phase "one (s1)" "process frozen" "freeze s1" "thaw s1"
phase "one (s1)" "8 s delay on every link" 'px "node=s1&delay=8000"' 'px "node=s1&delay=0"'
phase "one (s1)" "links cut" 'px "node=s1&down=1"' 'px "node=s1&down=0"; px "link=lon>s2&down=1"'
px "link=lon>s2&down=0"; sleep 20
phase "two (s1, s2)" "process frozen" "freeze s1" "thaw s1"
phase "two (s1, s2)" "8 s delay on every link" 'px "node=s1&delay=8000"' 'px "node=s1&delay=0"'
phase "two (s1, s2)" "links cut" 'px "node=s1&down=1"' 'px "node=s1&down=0"'
report ""
report "App hashes after part 1: $(apphashes $(( $(tip) - 2 )))"
sampler_stop
chaos_stop_all; for n in $NODES; do rm -rf "$S/$n"; done

# Part 2: finding the sentry again. Four equal validators, lon behind s1
# only; s1's links are cut for OUT_S seconds, so lon is alone and the
# other three (75%) carry on. How long after the links are back does lon
# sign again?
OUT_S=${OUT_S:-260}
report ""
report "### Part 2: reconnecting after the sentry was unreachable for $OUT_S s"
report ""
report "| persistent_peers_max_dial_period | lon connected to s1 again after (s) | lon's precommit in a commit again after (s) | Dial attempts lon made during the outage |"
report "|---|---|---|---|"
for cap in 0s 10s; do
  S=$CHAOS_WORK/$SCN/reconnect-$cap; mkdir -p $S/pid $S/log
  NODES="lon s1 v2 v3 v4"; VALIDATORS="lon:25 v2:25 v3:25 v4:25"
  LINKS="lon>s1 v2>s1 v3>s1 v4>s1 v2>v3 v3>v4 v2>v4"; TIPNODES="v2 v3"
  net_build
  for n in $NODES; do cfg $n p2p persistent_peers_max_dial_period "\"$cap\""; done
  start_all; wait_height 5 90 || { echo "FAIL: no blocks"; exit 1; }
  say "--- cap $cap: s1's links cut at tip $(tip)"
  px "node=s1&down=1"; sleep $OUT_S
  dials=$(grep -c "Error reconnecting to peer\|Failed to reconnect" $S/log/lon.log)
  px "node=s1&down=0"; t0=$(date +%s)
  conn=none; sig=none
  for i in $(seq 1 900); do
    if [ $conn = none ] && [ "$(curl -s -m 1 127.0.0.1:$(rpcp lon)/net_info | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["n_peers"])' 2>/dev/null)" = 1 ]; then conn=$(( $(date +%s) - t0 )); fi
    t=$(tip); [ "$(signed lon $((t-1)))" = commit ] && { sig=$(( $(date +%s) - t0 )); break; }
    sleep 1
  done
  report "| $cap$([ $cap = 0s ] && echo ' (the default: exponential backoff)') | $conn | $sig | $dials |"
  chaos_stop_all; for n in $NODES; do rm -rf "$S/$n"; done
done
S=$CHAOS_WORK/$SCN
say "report: $REPORT"
