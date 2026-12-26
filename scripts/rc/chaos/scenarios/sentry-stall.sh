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
# public node behind s1 only. Every miner submits through v3, which is
# never faulted, so the powers hold through the faults. Part 1 replays the stall with lon's link to
# both sentries and then with lon's link to s2 cut (one sentry); the
# stall is a frozen process (SIGSTOP: sockets stay open, nothing
# answers), 8 s of delay on every link of s1, or s1's links cut. How long
# a node takes to find its sentry again afterwards is the reconnect
# scenario.
#
#   scripts/rc/chaos/run.sh sentry-stall      # about 25 minutes
. "$(dirname "$0")/../lib.sh"
FAULT_S=${FAULT_S:-90}

EPOCH=${EPOCH_SENTRY:-40}
chaos_init sentry-stall
NODES="lon s1 s2 v2 v3 v4 pub"
VALIDATORS="lon:44 v2:19 v3:19 v4:18"
LINKS="lon>s1 lon>s2 v2>s1 v3>s1 v4>s1 v2>s2 v3>s2 v4>s2 v2>v3 v3>v4 v2>v4 s1>s2 pub>s1"
TIPNODES="v2 lon v3"
net_build; start_all
wait_height 3 90 || { echo "FAIL: no blocks"; exit 1; }
MINE_VIA=v3 TOL=5 seat_settle "$VALIDATORS"
sampler 1
# cmd/chainwatch, as it runs beside aether-1 (there: 30 s polls, stall
# after 3 minutes), here with 5 s polls and stall after 30 s; each event
# is stamped with the time it was printed.
chaos_build_extra chainwatch
( $BIN/chainwatch --node lon=http://127.0.0.1:$(rpcp lon) --node v3=http://127.0.0.1:$(rpcp v3) --node pub=http://127.0.0.1:$(rpcp pub) \
    --interval 5s --stall-after 30s --behind-blocks 10 --unreachable-after 3 --unsafe-stop-alerts=false 2>/dev/null | while read -r l; do echo "$(date +%s) $l"; done > $S/chainwatch.jsonl ) &

report "The sentry stalls for $FAULT_S s."
report ""
report "Powers when the faults began: $(vals | sed 's/^height [0-9]*: //')."
report ""
report "| Sentries lon can reach | lon's share | Fault on s1 | Blocks made during the fault | Longest gap between blocks (s) | First block after the fault ended (s) | Blocks decided after round 0 | lon's precommits: commit / nil / absent | Public node behind s1: most blocks behind | chainwatch alerts (s after the fault began) |"
report "|---|---|---|---|---|---|---|---|---|---|"

alerts() { # from to: each kind of chainwatch event first seen in the window
  python3 - $S/chainwatch.jsonl $1 $2 <<'PYEOF'
import json,sys
f,a,b=sys.argv[1],float(sys.argv[2]),float(sys.argv[3]); seen={}
for l in open(f):
    t,_,j=l.partition(" ")
    try: t=float(t); e=json.loads(j)
    except Exception: continue
    if a<=t<=b:
        k=(e.get("event") or e.get("type") or "?")+((" "+e["node"]) if e.get("node") else "")
        seen.setdefault(k,int(t-a))
print(", ".join("%s +%d"%(k,v) for k,v in sorted(seen.items(),key=lambda x:x[1])) or "none")
PYEOF
}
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
  report "| $1 | $p% | $2 | $((h1-h0)) | $(echo "$j" | python3 -c 'import json,sys;j=json.load(sys.stdin);d=j["validators"]["lon"];print("%s | REC | %d (highest round %d) | %d / %d / %d"%(j["max_gap_s"],j["late_round_blocks"],j["max_round"],d["commit"],d["nil"],d["absent"]))' | sed "s/REC/$rec/") | $lag | $(alerts $t0 $t1) |"
}

phase "two (s1, s2)" "process frozen" "freeze s1" "thaw s1"
phase "two (s1, s2)" "8 s delay on every link" 'px "node=s1&delay=8000"' 'px "node=s1&delay=0"'
phase "two (s1, s2)" "links cut" 'px "node=s1&down=1"' 'px "node=s1&down=0"'
# Wait for lon to hold both sentries again before taking one away.
for i in $(seq 1 600); do [ "$(curl -s -m 1 127.0.0.1:$(rpcp lon)/net_info | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["n_peers"])' 2>/dev/null)" = 2 ] && break; sleep 1; done
px "link=lon>s2&down=1"; sleep 5
wait_power lon 37 62
phase "one (s1)" "process frozen" "freeze s1" "thaw s1"
wait_power lon 37 62
phase "one (s1)" "8 s delay on every link" 'px "node=s1&delay=8000"' 'px "node=s1&delay=0"'
wait_power lon 37 62
phase "one (s1)" "links cut" 'px "node=s1&down=1"' 'px "node=s1&down=0"'
report ""
report "App hashes at the end: $(apphashes $(( $(tip) - 2 )))"
chaos_done
