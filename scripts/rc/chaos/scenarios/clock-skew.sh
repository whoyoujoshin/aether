#!/bin/bash
# Clock skew on one node: a validator whose clock is wrong.
#
# aether-1 has not had this incident, but two of its rules read block
# time: the reward schedule (a year is 365.25 days of block time since
# genesis) and IBC (a counterparty's client refuses a header too far
# ahead of its own clock). Block time is the power-weighted median of
# the validators' precommit timestamps, so what matters is how much power
# the wrong clock holds: CometBFT v0.38.27 (aether-1 since v1.0.28)
# takes the earliest time with strictly more than half the power at or
# before it.
#
# A Go binary reads the clock through the vDSO, so the node's clock can't
# be faked from outside. The skewed node runs an aetherd built from the
# same source with one change: CometBFT's types/time.Now() adds
# $CHAOS_CLOCK_SKEW. It is built against a patched copy of the CometBFT
# module through a module file in the work dir (go build -modfile), so
# nothing in the repository changes. Every other node runs the real
# aetherd.
#   Part 1: four equal validators, v1's clock off by 2 s to 10 minutes
#           either way.
#   Part 2: the skewed validator holds over half the power.
#
#   scripts/rc/chaos/run.sh clock-skew      # about 25 minutes
. "$(dirname "$0")/../lib.sh"
BLOCKS=${BLOCKS:-50}
chaos_init clock-skew
MOD=$(cd "$REPO" && go list -m -f '{{.Dir}}' github.com/cometbft/cometbft)
GOV=go$(awk '$1 == "go" { print $2; exit }' "$REPO/go.mod")
mkdir -p $S/skew && cp -r "$MOD" $S/skew/cometbft && chmod -R u+w $S/skew/cometbft
python3 - "$S/skew/cometbft/types/time/time.go" <<'PYEOF'
import sys
p=sys.argv[1]; s=open(p).read()
assert "return Canonical(time.Now())" in s
s=s.replace("return Canonical(time.Now())","return Canonical(time.Now().Add(chaosSkew))")
s=s.replace('import (\n','import (\n\t"os"\n',1)
s+='\n// chaosSkew is the resilience harness\'s clock error for this node.\nvar chaosSkew = func() time.Duration { d, _ := time.ParseDuration(os.Getenv("CHAOS_CLOCK_SKEW")); return d }()\n'
open(p,"w").write(s)
PYEOF
cp "$REPO/go.mod" "$REPO/go.sum" $S/skew/
(cd "$REPO" && GOTOOLCHAIN=$GOV go mod edit -modfile=$S/skew/go.mod -replace github.com/cometbft/cometbft=$S/skew/cometbft \
  && GOTOOLCHAIN=$GOV CGO_ENABLED=0 GOFLAGS=-mod=mod go build -modfile=$S/skew/go.mod -trimpath -buildvcs=false -o $S/aetherd-skew ./cmd/aetherd) || { echo "FAIL: skewed build"; exit 1; }
rm -rf $S/skew/cometbft
say "skewed aetherd $(sha256sum $S/aetherd-skew | cut -c1-12)… (real: $(sha256sum $B | cut -c1-12)…)"

# drift: the newest block's header time minus this machine's clock.
drift() { python3 - "$(anyrpc "$TIPNODES")" <<'PYEOF'
import json,sys,time,urllib.request
from datetime import datetime,timezone
r=json.load(urllib.request.urlopen(f"http://127.0.0.1:{sys.argv[1]}/block"))["result"]["block"]["header"]
s=r["time"].rstrip("Z"); a,b=(s.split(".")+["0"])[:2]
t=datetime.strptime(a,"%Y-%m-%dT%H:%M:%S").replace(tzinfo=timezone.utc).timestamp()+float("0."+b)
print("%+.1f"%(t-time.time()))
PYEOF
}
skew_rows() { # node rows...
  local n=$1; shift
  for sk in "$@"; do
    stop $n; NODE_ENV[$n]="CHAOS_CLOCK_SKEW=$sk"; NODE_BIN[$n]=$S/aetherd-skew; : > $S/log/$n.log; start $n
    sleep 6; wait_blocks 4 300
    local h0; h0=$(tip); local p; p=$(powerof $n)
    wait_blocks $BLOCKS 900
    local d; d=$(drift)
    local j; j=$(python3 $CHAOS_DIR/measure.py blocks $(anyrpc "$TIPNODES") $((h0+1)) $(( $(tip) - 1 )) $S/names.json --json)
    local errs; errs=$(cat $S/log/*.log | sed 's/\x1b\[[0-9;]*m//g' | grep -c "invalid block time\|Invalid proposal\|prevote step: ProposalBlock is invalid\|CONSENSUS FAILURE")
    report "| $p% | $sk | $(echo "$j" | python3 -c "import json,sys
j=json.load(sys.stdin); d=j['validators']['$n']
print('%d | %.2f | %d (highest round %d) | %d / %d / %d | %d'%(j['blocks'],j['mean_s'],j['late_round_blocks'],j['max_round'],d['commit'],d['nil'],d['absent'],j['proposed'].get('$n',0)))") | $d | $errs |"
  done
}
thead() {
  report "| Skewed validator's share | Its clock error | Blocks | Mean block time by header (s) | Blocks decided after round 0 | Its precommits: commit / nil / absent | Blocks it proposed | Newest header's time minus the real time (s) | Refused-block lines in all logs |"
  report "|---|---|---|---|---|---|---|---|---|"
}

report "### Part 1: four equal validators, v1's clock wrong"
report ""
NODES="v1 v2 v3 v4"; VALIDATORS="v1:25 v2:25 v3:25 v4:25"
LINKS="v1>v2 v1>v3 v1>v4 v2>v3 v2>v4 v3>v4"; TIPNODES="v2 v3"
net_build; start_all
wait_height 3 90 || { echo "FAIL: no blocks"; exit 1; }
thead
skew_rows v1 0s 2s 30s 10m -30s -10m 0s
report ""
report "App hashes: $(apphashes $(( $(tip) - 2 )))"
chaos_stop_all; for n in $NODES; do rm -rf "$S/$n"; done

report ""
report "### Part 2: the skewed validator holds over half the power"
report ""
S0=$S; S=$S/majority; mkdir -p $S/pid $S/log; cp $S0/aetherd-skew $S/aetherd-skew
EPOCH=40
NODES="big a b"; VALIDATORS="big:60 a:20 b:20"
LINKS="big>a big>b a>b"; TIPNODES="a b"
net_build; start_all
wait_height 3 90 || { echo "FAIL: no blocks"; exit 1; }
MINE_VIA=a TOL=6 seat_settle "$VALIDATORS"
thead
skew_rows big 0s 30s 10m 0s -10m 0s
report ""
report "Reward per find before and after is read from block time; a clock 10 minutes ahead moves the schedule by 10 minutes, a year only after a year of error. App hashes: $(apphashes $(( $(tip) - 2 )))"
chaos_done
S=$S0; say "report: $REPORT"
