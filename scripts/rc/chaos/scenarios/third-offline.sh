#!/bin/bash
# A validator over a third goes offline; the signing proof and the downtime cap across boundaries.
#
# aether-1: on 2026-12-11 a validator holding 40.8% went offline and no
# block was made for 5 h 18 min, until it came back. Nothing on the chain
# can end such a halt: with no blocks nothing is removed. Under a third,
# x/pow has three rules for a validator that stops signing:
#   - liveness: missing over half of the last 1,440 blocks removes it,
#     but only while removals since the last boundary stay within 10% of
#     the power (the cap); its power is reserved and given back at the
#     next boundary if its miner has added work since;
#   - signing proof: a validator that signed under 90% of an epoch's
#     blocks can't gain share at the boundary;
#   - the seat rule itself: no seat work in the 3-epoch window, no seat.
#
# Here: four validators with miners, about 40 / 30 / 22 / 8% (EPOCH
# blocks an epoch; the liveness window is the chain's 1,440 blocks, so
# removal needs 721 missed blocks, as on aether-1).
#   1. d (under the 10% cap) stops while its miner keeps mining through
#      another node, for over 721 blocks.
#   2. c (over the cap, under a third) stops likewise.
#   3. c's miner stops too.
#   4. big (over a third) stops for 2 minutes.
#
#   scripts/rc/chaos/run.sh third-offline      # about 70 minutes
. "$(dirname "$0")/../lib.sh"
TC=${TC_OFF:-300ms}; EPOCH=${EPOCH_OFF:-60}; DIFF=${DIFF_OFF:-5000}
chaos_init third-offline
NODES="big b c d"
VALIDATORS="big:40 b:30 c:22 d:8"
# every pair lists the other as a persistent peer, so a node that comes back
# after a long outage is dialled at once (see the reconnect scenario)
LINKS="big>b big>c big>d b>c b>d c>d b>big c>big d>big c>b d>b d>c"
TIPNODES="big b"
net_build; start_all
wait_height 3 90 || { echo "FAIL: no blocks"; exit 1; }
TOL=5 SETTLE_TRIES=120 seat_settle "$VALIDATORS"
boundary_log; sampler 2
duty() { python3 -c "print(round($1/100,3))"; }

offline() { # node label blocks: stop node (its miner goes on through b), then watch
  local n=$1 h0; h0=$(tip)
  report ""
  report "**$2** $n stopped at height $h0 holding $(powerof $n)%; powers then: $(vals | sed 's/^height [0-9]*: //')."
  report ""
  : > $S/boundaries.txt
  wait_blocks $3 3600
  local h1; h1=$(tip)
  report '```'
  report "$(sed 's/^/boundary /' $S/boundaries.txt)"
  report '```'
  report ""
  report "$(blocks $((h0+2)) $((h1-1)))"
  report ""
  report "Removals logged: $(grep -h "exceeded liveness miss threshold" $S/log/b.log | sed 's/\x1b\[[0-9;]*m//g' | grep -o 'height=[0-9]*\|miner=[a-z0-9]*' | paste -sd' ' | cut -c1-400)"
}

# 1. d: under the cap. Its miner moves to node b before d stops.
mine_stop d; mine d $(duty 8) b; sleep 3
stop d
offline d "1. Under the cap (d), miner still mining." $(( 721 + 3 * EPOCH ))
back() { # node: start it, report when it signs, then the boundaries until it holds its share again
  local n=$1 t0 h
  : > $S/boundaries.txt
  report ""
  report "$n started again at height $(tip)."
  start $n; t0=$(date +%s)
  if h=$(wait_signs $n 900); then report "Its precommit was in the commit of block $h, $(( $(date +%s) - t0 )) s after the start."; else report "It did not sign within 900 s."; fi
  wait_blocks $(( 5 * EPOCH )) 900
  report '```'
  report "$(sed 's/^/boundary /' $S/boundaries.txt)"
  report '```'
  report ""
  report "$(blocks $(( $(tip) - 2 * EPOCH )) $(( $(tip) - 1 )))"
}
back d

# 2. c: over the cap, under a third; miner still mining.
mine_stop c; mine c $(duty 22) b; sleep 3
stop c
offline c "2. Over the cap, under a third (c), miner still mining." $(( 721 + 2 * EPOCH ))

# 3. c's miner stops too: the seat rule takes the seat once the window holds none of its work.
mine_stop c
report ""
report "**3. c's miner stops as well** at height $(tip)."
: > $S/boundaries.txt
wait_blocks $(( 6 * EPOCH )) 1800
report '```'
report "$(sed 's/^/boundary /' $S/boundaries.txt)"
report '```'
mine c $(duty 22) b; back c

# 4. big: over a third.
for i in $(seq 1 60); do python3 -c "import sys; sys.exit(0 if float('$(powerof big)' or 0)>34 else 1)" && break; sleep 10; done
TIPNODES="b c"
h0=$(tip); p=$(powerof big)
stop big; sleep 120; h1=$(tip)
start big; rec=$(next_block_after 600)
wait_blocks 20 300
report ""
report "**4. Over a third (big, $p%).** Stopped at height $h0 for 120 s: $((h1-h0)) block(s) made while it was down. Started again: the next block came $rec s later."
report ""
report "$(blocks $((h1+1)) $(( $(tip) - 1 )))"
report ""
report "App hashes: $(apphashes $(( $(tip) - 2 )))"
chaos_done
