#!/bin/bash
# Clock skew on one node: a validator (or full node) whose clock is wrong.
#
# aether-1 has not had this incident. Three things read the clock:
#   - block time is the power-weighted median of the validators' precommit
#     timestamps (CometBFT v0.38.27, aether-1 since v1.0.28, takes the
#     earliest time with strictly more than half the power at or before
#     it), so a wrong clock with enough power moves the chain's time;
#   - CometBFT v0.38.27 refuses a block whose time is more than
#     block_time_tolerance (60 s by default, config.toml [consensus])
#     ahead of the node's own clock;
#   - the reward schedule and IBC clients read block time.
#
# A static Go binary reads the clock through the vDSO, so it can't be
# faked from outside. The skewed node runs an aetherd built from the same
# source by a copy of the Go toolchain with one change: time.Now() adds
# $CHAOS_CLOCK_SKEW to the wall clock (the monotonic clock is untouched,
# as with a clock that is simply set wrong). The copy lives in the work
# dir; nothing in the repository or the installed toolchain changes.
# Every other node runs the real aetherd.
#   Part 1: four equal validators and a full node; v1's clock, then the
#           full node's, off by up to 10 minutes either way.
#   Part 2: the skewed validator holds over half the power.
#   Part 3: the skewed validator holds over two thirds.
#
#   scripts/rc/chaos/run.sh clock-skew      # about 35 minutes
. "$(dirname "$0")/../lib.sh"
BLOCKS=${BLOCKS:-40}; ROW_S=${ROW_S:-100}; PARTS=" ${PARTS:-1 2 3} "   # PARTS="2 3" runs only those
chaos_init clock-skew

GOV=go$(awk '$1 == "go" { print $2; exit }' "$REPO/go.mod")
GR=$(cd "$REPO" && GOTOOLCHAIN=$GOV go env GOROOT)
SK=$CHAOS_WORK/skew-toolchain
if [ ! -x $SK/aetherd-skew ] || [ "$(cat $SK/commit 2>/dev/null)" != "$(cd $REPO && git rev-parse HEAD)" ]; then
  rm -rf $SK; mkdir -p $SK; cp -r "$GR" $SK/goroot; chmod -R u+w $SK/goroot
  cat > $SK/goroot/src/time/chaos_skew.go <<'GOEOF'
package time

import "syscall"

// chaosSkewSec is the resilience harness's wall-clock error for this
// process, from $CHAOS_CLOCK_SKEW (a duration).
var chaosSkewSec = func() int64 {
	s, ok := syscall.Getenv("CHAOS_CLOCK_SKEW")
	if !ok {
		return 0
	}
	d, err := ParseDuration(s)
	if err != nil {
		return 0
	}
	return int64(d / Second)
}()
GOEOF
  grep -q 'sec, nsec, mono := runtimeNow()' $SK/goroot/src/time/time.go || { echo "FAIL: time.Now() has changed shape in $GOV"; exit 1; }
  sed -i '0,/\tsec, nsec, mono := runtimeNow()/s//\tsec, nsec, mono := runtimeNow()\n\tsec += chaosSkewSec/' $SK/goroot/src/time/time.go
  (cd "$REPO" && GOTOOLCHAIN=local GOROOT=$SK/goroot CGO_ENABLED=0 $SK/goroot/bin/go build -trimpath -buildvcs=false -o $SK/aetherd-skew ./cmd/aetherd) || { echo "FAIL: skewed build"; exit 1; }
  (cd $REPO && git rev-parse HEAD) > $SK/commit; rm -rf $SK/goroot
fi
SKEWBIN=$SK/aetherd-skew
say "skewed aetherd $(sha256sum $SKEWBIN | cut -c1-12)… (real: $(sha256sum $B | cut -c1-12)…)"

# drift: the newest block's header time minus this machine's clock.
drift() { python3 - "$(anyrpc "$TIPNODES")" <<'PYEOF'
import json,sys,time,urllib.request
from datetime import datetime,timezone
r=json.load(urllib.request.urlopen(f"http://127.0.0.1:{sys.argv[1]}/block"))["result"]["block"]["header"]
s=r["time"].rstrip("Z"); a,b=(s.split(".")+["0"])[:2]
t=datetime.strptime(a,"%Y-%m-%dT%H:%M:%S").replace(tzinfo=timezone.utc).timestamp()+float("0."+b)
print("%+.0f"%(t-time.time()))
PYEOF
}
clean() { sed 's/\x1b\[[0-9;]*m//g' "$@"; }
count() { clean $S/log/$1.log 2>/dev/null | grep -c "$2"; }
# row NODE SKEW [TOLERANCE]: restart NODE with that clock error, watch ROW_S seconds.
row() {
  local n=$1 sk=$2 tol=${3:-}
  stop $n; NODE_ENV[$n]="CHAOS_CLOCK_SKEW=$sk"; NODE_BIN[$n]=$SKEWBIN
  cfg $n consensus block_time_tolerance "\"${tol:-1m0s}\""
  local f; for f in $NODES; do : > $S/log/$f.log; done
  start $n; sleep 8
  local h0 p t0; h0=$(tip); p=$(powerof $n); t0=$(date +%s)
  wait_blocks $BLOCKS $ROW_S; local el=$(( $(date +%s) - t0 )); local h1; h1=$(tip)
  local stats="- | - | - | -"
  if [ $((h1-h0)) -ge 3 ]; then
    stats=$(python3 $CHAOS_DIR/measure.py blocks $(anyrpc "$TIPNODES") $((h0+1)) $((h1-1)) $S/names.json --json | python3 -c "import json,sys
j=json.load(sys.stdin); d=j['validators'].get('$n')
v=('%d / %d / %d'%(d['commit'],d['nil'],d['absent'])) if d else '-'
print('%.2f | %d (highest round %d) | %s | %d'%(j['mean_s'],j['late_round_blocks'],j['max_round'],v,j['proposed'].get('$n',0)))")
  fi
  local others=0 o; for o in $NODES; do [ $o = $n ] || others=$(( others + $(count $o "too far in the future") )); done
  local fail=0; for o in $NODES; do fail=$(( fail + $(count $o "CONSENSUS FAILURE") )); done
  local lag=$(( h1 - $(tipof $n) ))
  report "| $n (${p:-0}%) | $sk${tol:+, tolerance $tol} | $((h1-h0)) in $el s | $stats | $(drift) | $(count $n "too far in the future") / $others | $fail | $lag |"
}
thead() {
  report "| Node (its share) | Its clock error | Blocks made | Mean block time by header (s) | Blocks decided after round 0 | Its precommits: commit / nil / absent | Blocks it proposed | Chain time minus real time (s) | \"Too far in the future\" refusals: it / the others | CONSENSUS FAILURE lines | It ends this many blocks behind |"
  report "|---|---|---|---|---|---|---|---|---|---|---|"
}
settle_clock() { # put NODE back on the real clock and wait until blocks are regular again
  local n=$1; stop $n; NODE_ENV[$n]=""; NODE_BIN[$n]=""; cfg $n consensus block_time_tolerance '"1m0s"'; start $n
  local i; for i in $(seq 1 90); do d=$(drift); [ "${d#[-+]}" -le 5 ] 2>/dev/null && wait_blocks 5 60 && return 0; sleep 10; done; return 1
}

if [[ "$PARTS" == *" 1 "* ]]; then
report "### Part 1: four equal validators and a full node"
report ""
NODES="v1 v2 v3 v4 full"; VALIDATORS="v1:25 v2:25 v3:25 v4:25"
LINKS="v1>v2 v1>v3 v1>v4 v2>v3 v2>v4 v3>v4 full>v2 full>v3"; TIPNODES="v2 v3"
net_build; start_all
wait_height 3 90 || { echo "FAIL: no blocks"; exit 1; }
thead
for sk in 0s 30s 10m -30s -50s -70s -10m; do row v1 $sk; done
row v1 -10m 15m
settle_clock v1
for sk in 10m -70s -10m; do row full $sk; done
settle_clock full
report ""
report "App hashes: $(apphashes $(( $(tip) - 2 )))"
chaos_stop_all; for n in $NODES; do rm -rf "$S/$n"; done
fi

part() { # title validators links tipnodes via tol rows...
  report ""; report "### $1"; report ""
  S=$S0/$7; mkdir -p $S/pid $S/log
  EPOCH=40; NODES=$2; VALIDATORS=$3; LINKS=$4; TIPNODES=$5
  net_build; start_all
  wait_height 3 90 || { echo "FAIL: no blocks"; exit 1; }
  MINE_VIA=$6 TOL=${8:-6} SETTLE_TRIES=80 TOTAL_DUTY=${TOTAL_DUTY:-0.6} seat_settle "$VALIDATORS"
  thead
}
S0=$S
if [[ "$PARTS" == *" 2 "* ]]; then
part "Part 2: the skewed validator holds over half the power" "big a b" "big:60 a:20 b:20" "big>a big>b a>b" "a b" a majority
for sk in 0s 30s 50s 90s; do wait_power big 51 66 30; row big $sk; done
settle_clock big; wait_power big 51 66 2>/dev/null
row big 10m
settle_clock big
row big -10m
settle_clock big
report ""
report "App hashes: $(apphashes $(( $(tip) - 2 )))"
chaos_stop_all; for n in $NODES; do rm -rf "$S/$n"; done
fi

if [[ "$PARTS" == *" 3 "* ]]; then
part "Part 3: the skewed validator holds over two thirds" "big a" "big:80 a:20" "big>a" "a" a twothirds 9
wait_power big 68 95 2>/dev/null
TIPNODES="big"
for sk in 0s 30s 90s; do row big $sk; done
report ""
report "a's log: \`$(clean $S/log/a.log | grep -m1 -o 'CONSENSUS FAILURE.*\|too far in the future[^"]*' | cut -c1-160)\`"
stop big; NODE_ENV[big]=""; NODE_BIN[big]=""; start big
sleep 100
report ""
report "big back on the real clock, 100 s later: big at height $(tipof big), a at height $(tipof a) (process $(alive a && echo up || echo exited)), chain time minus real time $(TIPNODES=big drift) s."
stop a; start a; sleep 30
report "a restarted: a at height $(tipof a), big at $(tipof big)."
fi
S=$S0
chaos_done
