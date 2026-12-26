#!/bin/bash
# The resilience harness's runner: one scenario, on local aether-rc devnets
# of the real aetherd, with the faults aether-1 has met. Results and what
# they mean for aether-1: docs/RESILIENCE.md.
#
#   scripts/rc/chaos/run.sh list
#   scripts/rc/chaos/run.sh <scenario>        # e.g. sentry-stall
#   scripts/rc/chaos/run.sh all               # every scenario, one after another
#   scripts/rc/chaos/run.sh stop              # stop whatever a run left behind
#
# CHAOS_WORK is the work dir (default $TMPDIR/aether-chaos); chain data is
# removed when a scenario ends (CHAOS_KEEP=yes leaves the devnet running),
# and its report.md, logs and samples stay. CHAOS_SAVE=yes also copies the
# report to scripts/rc/chaos/results/<scenario>.md.
# Everything listens on 127.0.0.1 only; nothing reaches another machine.
set -u
D=$(cd "$(dirname "$0")" && pwd)
export CHAOS_WORK=${CHAOS_WORK:-${TMPDIR:-/tmp}/aether-chaos}
case "${1:-}" in
  ""|-h|--help|list)
    sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//'
    echo "Scenarios:"
    for f in "$D"/scenarios/*.sh; do printf "  %-16s %s\n" "$(basename $f .sh)" "$(sed -n '2p' $f | sed 's/^# //')"; done
    exit 0;;
  stop) # the scenario shells of this work dir first (a scenario left running would
        # go on acting on whatever is started there next), then their processes
        for p in /proc/[0-9]*; do
          [ "${p#/proc/}" = $$ ] && continue
          { tr '\0' '\n' < $p/cmdline; } 2>/dev/null | grep -q "^$D/scenarios/" || continue
          { tr '\0' '\n' < $p/environ; } 2>/dev/null | grep -qx "CHAOS_WORK=$CHAOS_WORK" && kill ${p#/proc/} 2>/dev/null
        done
        . "$D/lib.sh"; chaos_stop_all; exit 0;;
  all) rc=0; for f in "$D"/scenarios/*.sh; do "$0" "$(basename $f .sh)" || rc=1; done; exit $rc;;
esac
f="$D/scenarios/$1.sh"
[ -f "$f" ] || { echo "no scenario $1; try: $0 list"; exit 2; }
mkdir -p "$CHAOS_WORK"
bash "$f" "${@:2}" 2>&1 | tee "$CHAOS_WORK/$1.run.log"
rc=${PIPESTATUS[0]}
if [ "${CHAOS_SAVE:-}" = yes ] && [ -s "$CHAOS_WORK/$1/report.md" ]; then
  mkdir -p "$D/results"; cp "$CHAOS_WORK/$1/report.md" "$D/results/$1.md"; echo "saved scripts/rc/chaos/results/$1.md"
fi
exit $rc
