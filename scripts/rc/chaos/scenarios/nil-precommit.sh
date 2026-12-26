#!/bin/bash
# Nil precommits beside a validator over two thirds: aether-1, 2026-12-07/08.
#
# aether-1 then: the founder's validator held over 2/3, so it committed
# every block on its own votes within milliseconds. The first outside
# validator, one hop away behind the sentry, showed in the commits as
# 92.6% nil, 7.1% commit, 0.4% absent over 3,318 blocks, and so never
# proved it signed. (Fixed on the chain's side: from 66,240 a nil
# precommit counts as signed.)
#
# Here: big behind sentry s1, small validators a and b behind the same
# sentry, a and b also peering with each other. First big holds about 60%
# (under 2/3: the control), then its miner's duty is raised until it
# holds over 2/3. Each row is BLOCKS blocks. Variants: the default
# config; 100 ms of delay on a's links; a and b also peering with big
# directly; peer_gossip_sleep_duration 10 ms (default 100 ms) on every
# node.
#
#   scripts/rc/chaos/run.sh nil-precommit      # about 30 minutes
. "$(dirname "$0")/../lib.sh"
BLOCKS=${BLOCKS:-80}
TC=${TC_NIL:-2s}
EPOCH=${EPOCH_NIL:-30}
chaos_init nil-precommit
NODES="big s1 a b"
VALIDATORS="big:60 a:20 b:20"
LINKS="big>s1 a>s1 b>s1 a>b a>big b>big"
TIPNODES="s1 a"
net_build; start_all
wait_height 3 90 || { echo "FAIL: no blocks"; exit 1; }
px "link=a>big&down=1"; px "link=b>big&down=1"
MINE_VIA=b TOL=6 seat_settle "$VALIDATORS"

report "| big's share of the power | Variant | Blocks | Mean block time (s) | a: commit / nil / absent | b: commit / nil / absent | Blocks decided after round 0 |"
report "|---|---|---|---|---|---|---|"
row() { # variant
  wait_blocks 5 120
  local h0; h0=$(tip); local p; p=$(powerof big)
  wait_blocks $BLOCKS 900
  local j; j=$(python3 $CHAOS_DIR/measure.py blocks $(anyrpc "$TIPNODES") $h0 $(( $(tip) - 1 )) $S/names.json --json)
  report "| $p% to $(powerof big)% | $1 | $(echo "$j" | python3 -c 'import json,sys
j=json.load(sys.stdin); v=j["validators"]
f=lambda n: "%d / %d / %d (%.0f%% nil)"%(v[n]["commit"],v[n]["nil"],v[n]["absent"],100*v[n]["nil"]/max(1,v[n]["seated"])) if n in v else "not seated"
print("%d | %.2f | %s | %s | %d"%(j["blocks"],j["mean_s"],f("a"),f("b"),j["late_round_blocks"]))') |"
}
row "default config, through the sentry (control: big under 2/3)"

say "raising big's duty until it holds over 2/3"
mine_stop big; mine_stop a; mine_stop b; sleep 1
mine big 0.9 b; mine a 0.08 b; mine b 0.08 b
for i in $(seq 1 90); do sleep 10; python3 -c "import sys; sys.exit(0 if float('$(powerof big)' or 0)>=72 else 1)" && break; done
say "powers: $(vals)"
row "default config, through the sentry"
px "node=a&delay=100"
row "100 ms of delay on a's links"
px "node=a&delay=0"
px "link=a>big&down=0"; px "link=b>big&down=0"; sleep 15
row "a and b also peer with big directly"
px "link=a>big&down=1"; px "link=b>big&down=1"
for n in $NODES; do cfg $n consensus peer_gossip_sleep_duration '"10ms"'; done
for n in s1 a b big; do stop $n; start $n; sleep 8; done
row "peer_gossip_sleep_duration 10 ms on every node, through the sentry"
report ""
report "Powers at the end: $(vals | sed 's/^height [0-9]*: //'). Seat work: a nil precommit counts as signed (x/pow/nil_signed.go), so a and b kept their seats throughout."
chaos_done
