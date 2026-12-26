#!/bin/bash
# Finding a sentry again after it was away: Tokyo's public node on 2026-12-17 and 12-19.
#
# aether-1 then: after Tokyo main's 22-minute stall (12-17) the public
# RPC node, whose only peer it is, reconnected by itself 8 minutes after
# the restart; after the seven-hour outage (12-19) it had not reconnected
# 13 minutes after Tokyo main was back, and was restarted by hand.
#
# Why: a node with pex = false redials a lost persistent peer on a fixed
# schedule in CometBFT's switch (p2p/switch.go, reconnectToPeer): 20
# tries about 6.5 s apart, then waits of 3, 9, 27, 81, 243, 729, 2,187,
# 6,561, 19,683 and 59,049 s, then it gives up until it is restarted.
# persistent_peers_max_dial_period is read only by the PEX reactor.
#
# Here: four equal validators; lon is private behind sentry s1 (pex off
# everywhere except in F, as on aether-1's private nodes). s1 is killed, stays down
# OUT_S seconds (default 520: just after the 243 s wait ends, so the next
# try is 729 s away) and is started again. Six devnets run side by side:
#   A  lon dials s1 (aether-1's arrangement), defaults
#   B  the same with persistent_peers_max_dial_period = 10s on every node
#   C  s1 also lists lon as a persistent peer (each dials the other)
#   D  as A, with a watchdog on lon: no peers for 60 s, restart the node
#   E  as A, with a watchdog on lon that asks the node to dial s1 again
#      (/dial_peers, which needs [rpc] unsafe = true: only for a node
#      whose RPC is on localhost)
#   F  the public side (s1, v2, v3, v4) runs pex, lon stays private with
#      pex off, and s1 lists lon as a persistent peer
#
#   scripts/rc/chaos/run.sh reconnect      # about 25 minutes
. "$(dirname "$0")/../lib.sh"
OUT_S=${OUT_S:-520}; WAIT_S=${WAIT_S:-1100}
chaos_init reconnect
ROOT=$S
one() { # letter port-offset label links cap watchdog [pex]
  PORT_OFF=$2; PX=127.0.0.1:$(( $(port_base) + 999 ))
  S=$ROOT/$1; mkdir -p $S/pid $S/log
  NODES="lon s1 v2 v3 v4"; VALIDATORS="lon:25 v2:25 v3:25 v4:25"; TIPNODES="v2 v3"
  LINKS=$4
  net_build > /dev/null
  [ -n "$5" ] && for n in $NODES; do cfg $n p2p persistent_peers_max_dial_period "\"$5\""; done
  [ "$6" = dial ] && cfg lon rpc unsafe true
  if [ "${7:-}" = pex ]; then
    for n in s1 v2 v3 v4; do cfg $n p2p pex true; done
    cfg s1 p2p private_peer_ids "\"$(cat $S/id.lon)\""
  fi
  start_all; wait_height 5 120 || { echo "| $3 | FAIL: no blocks |" > $S/row; return; }
  peers() { curl -s -m 1 127.0.0.1:$(rpcp $1)/net_info | python3 -c 'import json,sys;print(json.load(sys.stdin)["result"]["n_peers"])' 2>/dev/null || echo -1; }
  local t0; t0=$(date +%s)
  stop s1
  # lon's redial tries, as seconds after s1 went down
  ( last=0; while sleep 1; do c=$(grep -c "Error reconnecting to peer\|Failed to reconnect" $S/log/lon.log); [ "$c" != "$last" ] && { echo $(( $(date +%s) - t0 )) >> $S/dials; last=$c; }; done ) & local dp=$!
  if [ -n "$6" ]; then
    ( z=0; while sleep 5; do
        if [ "$(peers lon)" = 0 ]; then z=$((z+5)); else z=0; fi
        [ $z -ge 60 ] || continue
        if [ "$6" = restart ]; then stop lon; start lon; sleep 10
        else curl -s -m 5 "127.0.0.1:$(rpcp lon)/dial_peers?persistent=true&peers=%5B%22$(cat $S/id.s1)@127.0.0.1:$(( $(port_base) + 500 ))%22%5D" > /dev/null; fi
        echo $(( $(date +%s) - t0 )) >> $S/watchdog; z=0
      done ) & local wp=$!
  fi
  sleep $OUT_S
  start s1; local t1; t1=$(date +%s)
  local conn=none sig=none
  while [ $(( $(date +%s) - t1 )) -lt $WAIT_S ]; do
    [ $conn = none ] && [ "$(peers lon)" -ge 1 ] && conn=$(( $(date +%s) - t1 ))
    if [ $conn != none ]; then t=$(tip); [ "$(signed lon $((t-1)))" = commit ] && { sig=$(( $(date +%s) - t1 )); break; }; fi
    sleep 1
  done
  kill $dp ${wp:-} 2>/dev/null
  local gaps; gaps=$(python3 -c "
d=[int(x) for x in open('$S/dials').read().split()] if __import__('os').path.exists('$S/dials') else []
late=[x for x in d if x>120]
print((', '.join(str(x) for x in late[:8])+(' … (%d in all)'%len(late) if len(late)>8 else '')) or 'none after 120 s')")
  echo "| $3 | $gaps | $conn | $sig | $([ -f $S/watchdog ] && wc -l < $S/watchdog || echo 0) |" > $S/row
  chaos_stop_all_in $S
}
chaos_stop_all_in() { # only this devnet's processes
  local f; for f in $1/pid/*; do kill "$(cat $f)" 2>/dev/null; done; sleep 2
  for f in $1/pid/*; do kill -9 "$(cat $f)" 2>/dev/null; done
  local n; for n in lon s1 v2 v3 v4; do rm -rf "$1/$n"; done
}
L="lon>s1 v2>s1 v3>s1 v4>s1 v2>v3 v3>v4 v2>v4"
one A 0    "A: lon dials s1, defaults" "$L" "" "" &
one B 1000 "B: A with persistent_peers_max_dial_period = 10s on every node" "$L" 10s "" &
one C 2000 "C: s1 also lists lon and the others as persistent peers" "$L s1>lon s1>v2 s1>v3 s1>v4" "" "" &
one D 3000 "D: A with a watchdog on lon: no peers for 60 s, restart aetherd" "$L" "" restart &
one E 4000 "E: A with a watchdog on lon: no peers for 60 s, /dial_peers (needs [rpc] unsafe = true)" "$L" "" dial &
one F 5000 "F: the other validators and s1 run pex (as aether-1's public side does), lon stays private, and s1 lists lon as a persistent peer" "$L s1>lon" "" "" pex &
wait
report "s1 was down for $OUT_S s. Times are seconds; lon's redial tries are counted from when s1 went down (the first 20, about 6.5 s apart, are left out)."
report ""
report "| Arrangement | lon's redial tries after the first two minutes (s after s1 went down; a restart begins the schedule again) | lon connected again, after s1 was back (s) | lon's precommit in a commit again (s) | Times the watchdog acted |"
report "|---|---|---|---|---|"
for x in A B C D E F; do report "$(cat $ROOT/$x/row 2>/dev/null || echo "| $x | no result |")"; done
S=$ROOT
say "report: $REPORT"
