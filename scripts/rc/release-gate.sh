#!/bin/bash
# The release gate: one command, run on the commit a release will be
# tagged at, before the tag and before anything is deployed from it.
# Every step reports PASS, FAIL or SKIP with how long it took; the gate
# exits non-zero if any step failed.
#
#   git checkout <release commit>
#   bash scripts/rc/release-gate.sh                 # everything (about 2 h on 4 cores)
#   bash scripts/rc/release-gate.sh --quick         # vet and unit tests only
#   bash scripts/rc/release-gate.sh --only rc-injective-path,rc-services
#   bash scripts/rc/release-gate.sh --skip rc-solo-launch,rc-tmkms
#   bash scripts/rc/release-gate.sh --list          # the steps, with what each needs
#
# Why it exists: unit tests run every chain in one process with one
# address prefix, so a relayer that checked an osmo1 signer against the
# wrong prefix passed them all and failed every cycle once deployed. The
# rehearsals below run the real binaries against real nodes with real
# prefixes, and a release isn't ready until they have been run on its
# commit. docs/RELEASE-GATE.md has the coverage table: which binary that
# signs or broadcasts is exercised by which step.
#
# Steps, in order:
#
#   build            scripts/rc/build-aetherd.sh for linux and windows (prints the hashes)
#   vet              go vet ./...
#   test             go test ./... -count=1; the only failures tolerated are the
#                    tests in ALLOWLIST below, which can't pass in a cloud container
#   arbiter-mod      arbiter/ (its own module): gofmt, vet, test
#   sim-mod          sim/ (its own module): vet, test
#   extension        extension/: npm ci, typecheck, test, build
#   client-ts        clients/ts: npm ci, npm test
#   client-python    clients/python: pip install into a throwaway venv, pytest
#   client-eliza     clients/eliza: npm ci, npm test (against clients/ts built here)
#   e2e              go test -tags=e2e ./e2e/ (facilitator, paywall, x402gateway,
#                    arbiter, jobcheckd and the job board against a local node)
#   rc-*             the rehearsals: each a devnet on this machine, one at a time
#
# Rehearsals run by default: injective-path, helicase, services, bonds-b,
# job-bond-take, notary, arbiter, history, agents, clients, halt-rescue, drills,
# staged-takeover, solo-launch, tmkms. Not by default: rc-cometbft-swap, which rehearses
# one past upgrade and needs OLD_REF, a commit still on CometBFT
# v0.38.26 (name it with --only to run it).
#
# A step whose tool is missing (PostgreSQL server binaries, cargo, npm)
# is a SKIP with the reason, and a SKIP doesn't fail the gate unless
# --strict is given. A release run should use --strict on a machine that
# has them all.
#
# Options:
#   --only a,b       run only these steps        --skip a,b   leave these out
#   --quick          vet, test, arbiter-mod, sim-mod
#   --strict         a SKIP for a missing tool fails the gate
#   --no-allowlist   tolerate no test failure at all (a workstation that
#                    isn't root and runs a local node)
#   --out DIR        where logs and work folders go
#                    (default $TMPDIR/aether-release-gate/<commit>-<time>)
#   --keep-work      keep each rehearsal's work folder (chain data) after a PASS
#   --list           print the steps and exit
#
# Environment: GATE_TIMEOUT_SCALE (default 1; 2 doubles every timeout on a
# slow machine), GATE_CACHE (default ~/.cache/aether-release-gate; holds
# the tmkms build), OLD_REF (rc-cometbft-swap), HISTORY_PG_BIN (rc-history).
#
# Each step runs in its own session with a timeout. When it ends, however
# it ends, every process still in that session is stopped, then anything
# started from the step's work folder, so a failed devnet never holds the
# next one's ports. Rehearsals share ports (26656-26658 and 9090 above
# all): the gate never runs two at once and checks a rehearsal's ports
# are free before it starts. Logs: <out>/logs/<step>.log; the summary is
# also written to <out>/summary.txt.
set -u

# The tests that can't pass in a cloud container, as package:Test. The
# two facilitator tests need a folder the process can't write to, and a
# container runs as root, which can write anywhere. The three wallet
# tests need a node at localhost:9090 holding a funded account.
ALLOWLIST="
github.com/whoyoujoshin/aether/cmd/facilitator:TestPrepareClaimsRefusesAnUnwritableDirectory
github.com/whoyoujoshin/aether/cmd/facilitator:TestHealthzFailsClosedWhenClaimsUnwritable
github.com/whoyoujoshin/aether/wallet:TestClient_GetBalance_ReturnsRealBalance
github.com/whoyoujoshin/aether/wallet:TestClient_GetAccountInfo_ReturnsRealSequenceAndAccountNumber
github.com/whoyoujoshin/aether/wallet:TestWallet_BuildSignAndBroadcast_RealTransferSucceeds
"

# id | timeout (s) | default (yes/no) | ports a rehearsal listens on | what it is
STEPS="
build|900|yes||scripts/rc/build-aetherd.sh, linux and windows
vet|1800|yes||go vet ./...
test|3600|yes||go test ./... -count=1 with the allowlist
arbiter-mod|1200|yes||arbiter/: gofmt, vet, test
sim-mod|1200|yes||sim/: vet, test
extension|900|yes||extension/: npm ci, typecheck, test, build (needs npm)
client-ts|900|yes||clients/ts: npm ci, npm test (needs npm)
client-python|900|yes||clients/python: pytest in a throwaway venv (needs python3 with venv)
client-eliza|900|yes||clients/eliza: npm ci, npm test (needs npm)
e2e|2400|yes||go test -tags=e2e ./e2e/
rc-injective-path|1500|yes|26656 26657 26658 9090 26556 26557 26558 9080 18097 18098 18491|relayer, outbound, inbound, ibcwatch, walletapi send on two chains with two prefixes
rc-helicase|1200|yes|26656 26657 26658 9090 26556 26557 26558 9080|Helicase: the proposer's own relaying, two chains
rc-services|1800|yes|26656 26657 26658 9090 18080 18336 18490|the wallet CLI, walletapi (Aether Pay's back end), the opener, auxpowd
rc-bonds-b|900|yes|26656 26657 26658 9090|bonds version B through real transactions
rc-job-bond-take|1200|yes|26656 26657 26658 9090 8404|agentmcp: a job from post to an arbiter's refund that takes the seller's bond
rc-notary|900|yes|26656 26657 26658 9090 8501 8516|notary and its paywall
rc-arbiter|1200|yes|26656 26657 26658 9090 8404 8502 8517 8599|the Arbiter, job board host and paywall
rc-check-quorum|1200|yes|26656 26657 26658 9090 8404 8502 8511 8512 8513|the Arbiter's 2-of-3 check-runner quorum, three local jobcheckd (needs openssl)
rc-history|1500|yes|26656 26657 26658 26666 26667 26668 9090 9190 9095 8099|historyd against PostgreSQL (needs PostgreSQL 16 server binaries)
rc-agents|1800|yes|26656 26657 26658 9090 1317 18080 18404 18500 18411 18412 18413 18414 18415|agentmcp, the opener, paid services: firstagent, then a short agent run
rc-clients|1500|yes|26656 26657 26658 9090 1317 18080 18404 18500 18411 18412 18413 18414 18415|the TypeScript and Python clients sign a whole job against a real node (needs npm and python3 with venv)
rc-halt-rescue|900|yes|27157 27257 27357 27457 9391 9392 9393 9394|halt recovery, four nodes
rc-drills|2400|yes|26057 26157 26257 26357 9090 9190 9290 9390|rolling swap and planned halt, four operators
rc-staged-takeover|2400|yes|26656 26657 26658 26157 26257 9090 9190 9290|minerwatch alerts during a takeover
rc-solo-launch|3600|yes|26656 26657 26658 26157 26257 26357 9090 9190 9290 9390|solo launch and the spread lock
rc-tmkms|2700|yes|46656 46657 46658|tmkms as remote signer (needs cargo, or a tmkms already built in GATE_CACHE)
rc-cometbft-swap|3000|no|26057 26157 26257 26357 26457|CometBFT v0.38.26 to v0.38.27 rolling swap (needs OLD_REF)
"

QUICK="vet test arbiter-mod sim-mod"

REPO=$(cd "$(dirname "$0")/../.." && pwd)
cd "$REPO" || exit 2

step_field() { echo "$STEPS" | awk -F'|' -v id="$1" -v n="$2" '$1 == id { print $n; exit }'; }
all_ids() { echo "$STEPS" | awk -F'|' 'NF > 1 { print $1 }'; }

# ---------------------------------------------------------------------------
# The steps. Each runs with the repository as its directory, GATE_WORK set
# to its own work folder, and its output going to its log. A step SKIPs by
# exiting 77 after printing "SKIP: <reason>".
# ---------------------------------------------------------------------------
skip() { echo "SKIP: $*"; exit 77; }
need() { command -v "$1" >/dev/null 2>&1 || skip "$1 isn't installed"; }

step_build() {
  bash scripts/rc/build-aetherd.sh || return 1
  GOOS=windows bash scripts/rc/build-aetherd.sh || return 1
}

step_vet() { go vet ./...; }

step_test() {
  # -json so the verdict comes from the test events, not from scraping
  # text: a package that fails with no failing test (a build error, a
  # panic, a timeout) is never tolerated.
  go test ./... -count=1 -json -timeout 50m > "$GATE_WORK/test.json" 2> "$GATE_WORK/test.stderr"
  echo "go test exit code: $?"
  [ -s "$GATE_WORK/test.stderr" ] && { echo "--- stderr"; cat "$GATE_WORK/test.stderr"; }
  GATE_ALLOWLIST="$ALLOWLIST" python3 - "$GATE_WORK/test.json" <<'PYEOF'
import json, os, sys
allow = set(l.strip() for l in os.environ["GATE_ALLOWLIST"].splitlines() if l.strip())
if os.environ.get("GATE_NO_ALLOWLIST") == "yes":
    allow = set()
failed_tests, failed_pkgs, passed_pkgs, skipped_pkgs = set(), set(), set(), set()
out = {}       # package -> its output lines, kept to show a failure
panicked = set()
bad_lines = 0
for line in open(sys.argv[1], errors="replace"):
    line = line.strip()
    if not line:
        continue
    try:
        e = json.loads(line)
    except ValueError:
        bad_lines += 1
        print("not a test event:", line[:300])
        continue
    pkg, test, act = e.get("Package", e.get("ImportPath", "?")), e.get("Test"), e.get("Action")
    if act in ("output", "build-output"):
        text = e.get("Output", "")
        out.setdefault(pkg, []).append(text)
        if text.startswith("panic:") or "test timed out" in text:
            panicked.add(pkg)
    elif act in ("fail", "build-fail"):
        if test:
            failed_tests.add((pkg, test.split("/")[0]))
        else:
            failed_pkgs.add(pkg)
    elif act == "pass" and not test:
        passed_pkgs.add(pkg)
    elif act == "skip" and not test:
        skipped_pkgs.add(pkg)
tolerated = sorted(t for t in failed_tests if "%s:%s" % t in allow)
refused = sorted(t for t in failed_tests if "%s:%s" % t not in allow)
# A failed package is explained only if every failing test in it is
# allowlisted, it has at least one, and nothing panicked or timed out.
unexplained = []
for p in sorted(failed_pkgs):
    mine = [t for t in failed_tests if t[0] == p]
    if not mine or p in panicked or any("%s:%s" % t not in allow for t in mine):
        unexplained.append(p)
print("packages: %d passed, %d failed, %d with no tests" % (len(passed_pkgs), len(failed_pkgs), len(skipped_pkgs)))
for t in tolerated:
    print("tolerated (allowlist): %s %s" % t)
for t in refused:
    print("FAIL: %s %s" % t)
for p in unexplained:
    if not any(t[0] == p for t in refused):
        print("FAIL: %s (no failing test names it: a build error, a panic or a timeout)" % p)
for p in unexplained:
    print("--- output of %s (last 60 lines)" % p)
    sys.stdout.write("".join(out.get(p, []))[-12000:])
if not passed_pkgs and not failed_pkgs:
    print("FAIL: no package ran")
    sys.exit(1)
if bad_lines:
    print("FAIL: %d lines of go test's output weren't test events (see above)" % bad_lines)
    sys.exit(1)
if refused or unexplained:
    sys.exit(1)
print("NOTE: %d of %d allowlisted tests failed, nothing else" % (len(tolerated), len(allow)))
PYEOF
}

step_arbiter_mod() {
  cd arbiter || return 1
  unformatted=$(gofmt -l .)
  [ -z "$unformatted" ] || { echo "FAIL: gofmt: $unformatted"; return 1; }
  go vet ./... || return 1
  go test ./... -count=1 -timeout 15m
}

step_sim_mod() {
  cd sim || return 1
  go vet ./... || return 1
  go test ./... -count=1 -timeout 15m
}

step_extension() {
  need npm
  cd extension || return 1
  npm ci --no-audit --no-fund || return 1
  npm run typecheck || return 1
  npm test || return 1
  npm run build
}

step_client_ts() {
  need npm
  cd clients/ts || return 1
  npm ci --no-audit --no-fund || return 1
  npm test
}

step_client_python() {
  need python3
  python3 -m venv "$GATE_WORK/venv" || skip "python3 has no venv module"
  # Installed from a copy, because pip leaves build folders beside what
  # it installs; tested in place, because the tests read vectors from
  # elsewhere in the checkout.
  mkdir -p "$GATE_WORK/src" && cp -a clients/python "$GATE_WORK/src/" || return 1
  "$GATE_WORK/venv/bin/python" -m pip install -q --upgrade pip pytest || return 1
  "$GATE_WORK/venv/bin/python" -m pip install -q "$GATE_WORK/src/python" || return 1
  cd clients/python || return 1
  "$GATE_WORK/venv/bin/python" -m pytest -q -p no:cacheprovider
}

step_client_eliza() {
  need npm
  (cd clients/ts && npm ci --no-audit --no-fund && npm run build) || return 1
  cd clients/eliza || return 1
  npm ci --no-audit --no-fund || return 1
  npm test
}

step_e2e() { go test -tags=e2e ./e2e/ -count=1 -timeout 35m -v; }

rehearsal() { WORK="$GATE_WORK" bash "$@"; }

step_rc_injective_path() { rehearsal scripts/rc/injective-path.sh; }
step_rc_helicase() { rehearsal scripts/rc/helicase.sh; }
step_rc_services() { rehearsal scripts/rc/services.sh; }
step_rc_bonds_b() { rehearsal scripts/rc/bonds-b.sh; }
step_rc_job_bond_take() { rehearsal scripts/rc/job-bond-take.sh; }
step_rc_notary() { rehearsal scripts/rc/notary.sh; }
step_rc_arbiter() { rehearsal scripts/rc/arbiter.sh; }
step_rc_check_quorum() { rehearsal scripts/rc/check-quorum.sh; }
step_rc_halt_rescue() { rehearsal scripts/rc/halt-rescue.sh; }
step_rc_drills() { rehearsal scripts/rc/drills.sh; }
step_rc_staged_takeover() { rehearsal scripts/rc/staged-takeover.sh; }
step_rc_solo_launch() { rehearsal scripts/rc/solo-launch.sh; }

step_rc_history() {
  pgb=${HISTORY_PG_BIN:-$(ls -d /usr/lib/postgresql/*/bin 2>/dev/null | sort | tail -1)}
  [ -x "$pgb/initdb" ] || skip "no PostgreSQL server binaries (set HISTORY_PG_BIN)"
  if [ "$(id -u)" = 0 ]; then
    id postgres >/dev/null 2>&1 || skip "running as root with no postgres user to run PostgreSQL as"
    # history.sh runs PostgreSQL as postgres, which must be able to reach
    # the work folder.
    d="$GATE_WORK"; while [ "$d" != / ]; do chmod o+x "$d" 2>/dev/null; d=$(dirname "$d"); done
  fi
  rehearsal scripts/rc/history.sh
}

step_rc_agents() {
  # sim/firstagent, the check run against aether-1 itself: one agentmcp
  # opens an account through the opener, buys the cheapest paid service
  # and mines to its first find. Then a short population run: agents that
  # mine, buy and pay at once.
  WORK="$GATE_WORK" FIRSTAGENT=yes DURATION=6m THREADS=2 bash scripts/agentsim/devnet.sh || return 1
  echo "=== firstagent result"; cat "$GATE_WORK/firstagent-result.json" 2>/dev/null || echo "FAIL: firstagent wrote no result"
  echo
  echo "=== agent run"
  WORK="$GATE_WORK" ROLES=miner=1,buyer=1,payer=1,poster=1,worker=1 DURATION=4m bash scripts/agentsim/devnet.sh || return 1
  echo "=== agent run results"; cat "$GATE_WORK/results.json" 2>/dev/null || echo "FAIL: agentsim wrote no results"
  echo
}

step_rc_clients() {
  # The packages people install: a TypeScript poster and a Python seller
  # take one job from post to paid, each signing with its own key.
  need npm; need node; need python3
  python3 -m venv "$GATE_WORK/venv" || skip "python3 has no venv module"
  mkdir -p "$GATE_WORK/src" && cp -a clients/python "$GATE_WORK/src/" || return 1
  "$GATE_WORK/venv/bin/python" -m pip install -q --upgrade pip || return 1
  "$GATE_WORK/venv/bin/python" -m pip install -q "$GATE_WORK/src/python" || return 1
  (cd clients/ts && npm ci --no-audit --no-fund) || return 1
  # devnet.sh starts from an empty work folder, so it gets one of its own.
  PATH="$GATE_WORK/venv/bin:$PATH" WORK="$GATE_WORK/devnet" JOBCLIENTS=yes bash scripts/agentsim/devnet.sh
}

step_rc_tmkms() {
  # tmkms is built once and kept in GATE_CACHE (several minutes of cargo).
  [ -x "$GATE_WORK/tmkms/bin/tmkms" ] || need cargo
  rehearsal scripts/rc/tmkms-devnet.sh
}

step_rc_cometbft_swap() {
  [ -n "${OLD_REF:-}" ] || skip "OLD_REF isn't set (a commit on CometBFT v0.38.26)"
  OLD_REF="$OLD_REF" rehearsal scripts/rc/cometbft-swap.sh
}

# ---------------------------------------------------------------------------
# Checks. A rehearsal's exit code isn't enough: several were written to be
# read by a person, print what they saw and exit 0 whatever it was. Each
# check reads the step's log and prints one line per thing that is wrong.
# No output means the step passed.
# ---------------------------------------------------------------------------
has() { grep -qE -- "$2" "$1"; }
want() { has "$1" "$2" || echo "the log has no line matching: $2"; }
count() { grep -cE -- "$2" "$1"; }

# Every check starts here: a line a rehearsal itself marked FAIL.
check_common() {
  grep -nE '(^|[^A-Za-z_"])FAIL([^A-Za-z_"]|$)' "$1" | grep -vE 'tolerated|^[0-9]+:(---|===) |"FAIL"' | head -5 | sed 's/^/the log says: /'
}

check_build() {
  [ "$(count "$1" '^sha256  [0-9a-f]{64}$')" = 2 ] || echo "expected two sha256 lines (linux and windows)"
}
check_test() { want "$1" '^NOTE: [0-9]+ of [0-9]+ allowlisted tests failed, nothing else$'; }
check_e2e() { want "$1" '^ok  	github.com/whoyoujoshin/aether/e2e'; }
check_rc_injective_path() { want "$1" '^PASS: injective path rehearsal'; }
check_rc_helicase() { want "$1" '^PASS: helicase rehearsal'; }
check_rc_services() { want "$1" '^PASS: services rehearsal'; }
check_rc_bonds_b() { want "$1" '^PASS: bonds version B'; }
check_rc_job_bond_take() { want "$1" '^PASS: job bond take on'; }
check_rc_notary() { want "$1" '^PASS: notary on'; }
check_rc_arbiter() { want "$1" '^PASS: arbiter on'; }
check_rc_history() { want "$1" '^PASS$'; }
check_rc_clients() { want "$1" '^== PASS$'; }

check_rc_agents() {
  python3 - "$1" <<'PYEOF'
import json, sys
log = open(sys.argv[1], errors="replace").read()
def block(start, end):
    i = log.find(start)
    if i < 0:
        return None
    j = log.find(end, i) if end else -1
    text = log[i + len(start):j if j > 0 else len(log)]
    try:
        return json.JSONDecoder().raw_decode(text[text.index("{"):])[0]
    except ValueError:
        return None
first = block("=== firstagent result", "=== agent run")
if not isinstance(first, dict) or not isinstance(first.get("steps"), list):
    print("no firstagent result in the log")
else:
    done = {s.get("step"): s.get("ok") for s in first["steps"]}
    for step in ("open_account", "fetch_paid", "first_find"):
        if done.get(step) is not True:
            print("firstagent: %s %s" % (step, "failed" if step in done else "never ran"))
    for step, ok in done.items():
        if ok is not True:
            print("firstagent: %s failed" % step)
run = block("=== agent run results", None)
if not isinstance(run, dict) or not run.get("agents"):
    print("no agent run results in the log")
else:
    # The run stops at its deadline with calls still in flight; each of those
    # ends as a TRANSPORT "context deadline exceeded" in the run's last second.
    # That is the run ending, not a failure, so take them out of the counts.
    events = run.get("events") or []
    end = max([e.get("t", 0) for e in events] or [0])
    cut = {}
    for e in events:
        if (not e.get("ok") and e.get("code") == "TRANSPORT" and e.get("t", 0) >= end - 1
                and "context deadline exceeded" in e.get("detail", "")):
            cut[e.get("agent")] = cut.get(e.get("agent"), 0) + 1
    for a in run["agents"]:
        n = a.get("name")
        for key in ("purchaseFailures", "paymentFailures", "jobFailures"):
            f = a.get(key) or {}
            left = cut.get(n, 0)
            for code in [c for c in f if c.split()[-1] == "TRANSPORT"]:
                if f[code] <= left:
                    left -= f[code]
                    del f[code]
            a[key] = f
    for a in run["agents"]:
        n, role = a.get("name"), a.get("role")
        if a.get("openedAfterSeconds", -1) < 0:
            print("%s never opened its account" % n)
        if a.get("accepted", 0) < 1:
            print("%s had no find accepted" % n)
        if role == "buyer" and (a.get("purchases", 0) < 1 or a.get("purchaseFailures")):
            print("%s: %s purchases, failures %s" % (n, a.get("purchases"), a.get("purchaseFailures")))
        if role == "payer" and (a.get("payments", 0) < 1 or a.get("paymentFailures")):
            print("%s: %s payments, failures %s" % (n, a.get("payments"), a.get("paymentFailures")))
        if role == "poster" and (a.get("jobsPosted", 0) < 1 or a.get("hires", 0) < 1 or a.get("releases", 0) < 1 or a.get("jobFailures")):
            print("%s: %s jobs posted, %s hires, %s releases, failures %s" % (n, a.get("jobsPosted"), a.get("hires"), a.get("releases"), a.get("jobFailures")))
        if role == "worker" and (a.get("offers", 0) < 1 or a.get("deliveries", 0) < 1 or a.get("jobFailures")):
            print("%s: %s offers, %s deliveries, failures %s" % (n, a.get("offers"), a.get("deliveries"), a.get("jobFailures")))
PYEOF
}

check_rc_halt_rescue() {
  want "$1" '^== done$'
  want "$1" 'x/pow active validators: 2 \(was 3\)'
  [ "$(grep -E 'app hash at [0-9]+ on node [1-4]: ' "$1" | awk '{print $NF}' | sort -u | wc -l)" = 1 ] || echo "the four nodes' app hashes differ, or are missing"
  [ "$(count "$1" 'app hash at [0-9]+ on node [1-4]: [0-9A-F]{16}')" = 4 ] || echo "expected an app hash from each of four nodes"
}

check_rc_drills() {
  want "$1" 'invariant breaks logged across all nodes: 0$'
  [ "$(count "$1" '^  [a-d] on v2, signed block [0-9]+')" = 4 ] || echo "rolling swap: expected all four operators signing on v2"
  [ "$(count "$1" '^  [a-d] restarted with halt-height [0-9]+, signed block')" = 4 ] || echo "planned halt: expected all four restarted with halt-height"
  [ "$(count "$1" '^  [a-d] log: halt per configuration')" = 4 ] || echo "planned halt: expected every node to log the halt"
  [ "$(count "$1" '^  [a-d] signed block [0-9]+$')" = 4 ] || echo "after the halt: expected all four operators signing again"
  has "$1" 'block [0-9]+ stored on a: no$' && echo "planned halt: block H wasn't stored"
  # The app hash lines: one hash from each of the four nodes, all equal.
  grep -E '^a [0-9A-F?]+  b ' "$1" | awk '{ if (NF != 8 || $2 != $4 || $2 != $6 || $2 != $8 || $2 !~ /^[0-9A-F]+$/) bad = 1; n++ } END { if (n < 2) print "expected app hashes after each drill"; if (bad) print "the nodes\x27 app hashes differ" }'
}

check_rc_staged_takeover() {
  want "$1" 'validator_new'
  want "$1" 'power_concentrated'
}

check_rc_solo_launch() {
  python3 - "$1" <<'PYEOF'
import re, sys
lines = open(sys.argv[1], errors="replace").read().splitlines()
def verdict(header):
    # The line the rehearsal prints after a spend: "code N <log>" from the
    # block, or "CHECKTX N <log>" when the node refused it outright.
    for i, l in enumerate(lines):
        if l.startswith(header):
            for m in lines[i + 1:i + 8]:
                if m.startswith("sequence race") or m.startswith("set moved at a boundary"):
                    continue
                return m
            return ""
    return None
# While the founder is alone the spend must be refused by the spread lock
# (governance code 13); once four are seated and none is over a third it
# must be accepted (code 0).
alone = verdict("--- a treasury spend with the founder alone")
spread = verdict("--- a treasury spend once the set is spread")
if alone is None:
    print("never reached the treasury spend with the founder alone")
elif not re.match(r"code 13\b", alone):
    print("the spend with the founder alone wasn't refused with governance code 13: %s" % alone[:160])
if spread is None:
    print("never reached the treasury spend after the set spread")
elif not re.match(r"code 0\b", spread):
    print("the spend after the set spread wasn't accepted with code 0: %s" % spread[:160])
PYEOF
}

check_rc_tmkms() {
  python3 - "$1" <<'PYEOF'
import re, sys
log = open(sys.argv[1], errors="replace").read()
m = re.search(r"== with tmkms: tip (\d+)", log)
if not m or int(m.group(1)) < 10:
    print("the chain didn't reach block 10 signed by tmkms")
g = re.search(r"validator pubkey in genesis: (\S+)", log); n = re.search(r"pubkey the node reports:\s+(\S+)", log)
if not g or not n or g.group(1) != n.group(1):
    print("the node doesn't sign with the genesis validator key held by tmkms")
d = re.search(r"key file on the node \(a decoy.*\): (\S+)", log)
if d and g and d.group(1) == g.group(1):
    print("the node's own key file is the validator key: tmkms isn't the signer")
s = re.search(r"tip (\d+) then (\d+) ten seconds later", log)
if not s or s.group(1) != s.group(2):
    print("blocks didn't stop while tmkms was stopped")
r = re.search(r"== restart tmkms: blocks resume\n\s+tip (\d+)", log)
if not r or not s or int(r.group(1)) <= int(s.group(2)):
    print("blocks didn't resume when tmkms came back")
k = re.search(r"signed messages: (\d+)", log)
if not k or int(k.group(1)) == 0:
    print("tmkms logged no signed messages")
PYEOF
}

check_rc_cometbft_swap() {
  want "$1" 'invariant breaks logged across all nodes: 0;'
  want "$1" 'fresh node at [0-9]+ .*; 0 bad-block lines in its log'
  [ "$(count "$1" '^  [a-d] on v2, signed block [0-9]+')" = 4 ] || echo "expected all four operators signing on v2"
}

# ---------------------------------------------------------------------------
# Internal: run one step's body. The gate calls itself this way so that the
# step has a session of its own to be stopped by.
# ---------------------------------------------------------------------------
if [ "${1:-}" = --run-step ]; then
  fn="step_$(echo "$2" | tr - _)"
  declare -F "$fn" >/dev/null || { echo "no such step: $2"; exit 2; }
  "$fn"
  exit $?
fi

# ---------------------------------------------------------------------------
# The gate itself. It is one function, called on the last line, so that
# the shell has read the whole file before anything runs: a checkout or
# an edit under a running gate can't change what it does half way.
# ---------------------------------------------------------------------------
main() {
ONLY=""; SKIPS=""; STRICT=no; KEEP=no; OUT=""; export GATE_NO_ALLOWLIST=no
while [ $# -gt 0 ]; do
  case "$1" in
    --only) ONLY="$ONLY $(echo "${2:?--only needs a list}" | tr ',' ' ')"; shift 2;;
    --only=*) ONLY="$ONLY $(echo "${1#--only=}" | tr ',' ' ')"; shift;;
    --skip) SKIPS="$SKIPS $(echo "${2:?--skip needs a list}" | tr ',' ' ')"; shift 2;;
    --skip=*) SKIPS="$SKIPS $(echo "${1#--skip=}" | tr ',' ' ')"; shift;;
    --quick) ONLY="$ONLY $QUICK"; shift;;
    --strict) STRICT=yes; shift;;
    --no-allowlist) GATE_NO_ALLOWLIST=yes; shift;;
    --keep-work) KEEP=yes; shift;;
    --out) OUT="${2:?--out needs a folder}"; shift 2;;
    --out=*) OUT="${1#--out=}"; shift;;
    --list)
      printf '%-20s %-8s %-8s %s\n' STEP TIMEOUT DEFAULT WHAT
      echo "$STEPS" | awk -F'|' 'NF > 1 { printf "%-20s %-8s %-8s %s\n", $1, $2 "s", $3, $5 }'
      exit 0;;
    -h|--help) sed -n '2,/^set -u$/p' "$0" | sed -e '$d' -e 's/^# \{0,1\}//'; exit 0;;
    *) echo "release-gate: unknown option $1 (see --help)" >&2; exit 2;;
  esac
done
for id in $ONLY $SKIPS; do
  [ -n "$(step_field "$id" 1)" ] || { echo "release-gate: no step named $id (see --list)" >&2; exit 2; }
done
for c in go git python3 setsid timeout; do
  command -v $c >/dev/null 2>&1 || { echo "release-gate: $c is needed" >&2; exit 2; }
done

SCALE=${GATE_TIMEOUT_SCALE:-1}
COMMIT=$(git rev-parse --short=12 HEAD)
TREE=$(git rev-parse 'HEAD^{tree}')
OUT=${OUT:-${TMPDIR:-/tmp}/aether-release-gate/$COMMIT-$(date -u +%Y%m%dT%H%M%SZ)}
mkdir -p "$OUT/logs" "$OUT/work" || exit 2
OUT=$(cd "$OUT" && pwd)
CACHE=${GATE_CACHE:-$HOME/.cache/aether-release-gate}

# The Go that go.mod names, as CI and build-aetherd.sh use, whatever Go
# this machine has.
GO_VERSION=$(awk '$1 == "go" { print $2; exit }' go.mod)
export GOTOOLCHAIN="go${GO_VERSION}"
# Rehearsals poll with curl and gRPC on localhost; a proxy must not sit
# in between.
export NO_PROXY="localhost,127.0.0.1,::1${NO_PROXY:+,$NO_PROXY}" no_proxy="localhost,127.0.0.1,::1${no_proxy:+,$no_proxy}"

DIRTY=$(git status --porcelain --untracked-files=no | wc -l)
{
  echo "release gate: commit $COMMIT, tree $TREE$([ "$DIRTY" != 0 ] && echo " (with $DIRTY uncommitted changes)")"
  echo "              $(go env GOVERSION 2>/dev/null) on $(uname -sm), $(nproc 2>/dev/null || echo '?') cores; logs in $OUT"
} | tee "$OUT/summary.txt"

selected() {
  local id=$1
  case " $SKIPS " in *" $id "*) return 1;; esac
  if [ -n "$ONLY" ]; then case " $ONLY " in *" $id "*) return 0;; *) return 1;; esac; fi
  [ "$(step_field "$id" 3)" = yes ]
}

port_busy() {
  python3 - "$@" <<'PYEOF'
import socket, sys
busy = []
for p in sys.argv[1:]:
    s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    try:
        s.bind(("127.0.0.1", int(p)))
    except OSError:
        busy.append(p)
    finally:
        s.close()
print(" ".join(busy))
PYEOF
}

# Stops what a step left behind: its session first, then anything started
# from its work folder (a daemon that left the session).
stop_step() {
  local sid=$1 work=$2 sig
  for sig in TERM KILL; do
    [ -n "$sid" ] && pkill -$sig -s "$sid" 2>/dev/null
    pkill -$sig -f "$work/" 2>/dev/null
    sleep 2
  done
}

fmt_dur() { printf '%dm%02ds' $(( $1 / 60 )) $(( $1 % 60 )); }

RESULTS=""; FAILS=0; SKIPPED=0; RAN=0
T_START=$(date +%s)
trap 'echo; echo "release-gate: interrupted"; [ -n "${CUR_SID:-}" ] && stop_step "$CUR_SID" "$CUR_WORK"; exit 130' INT TERM

for id in $(all_ids); do
  selected "$id" || continue
  RAN=$((RAN + 1))
  log="$OUT/logs/$id.log"; work="$OUT/work/$id"
  [ "$id" = rc-tmkms ] && work="$CACHE/tmkms-devnet"
  mkdir -p "$work"
  tmo=$(( $(step_field "$id" 2) * SCALE ))
  ports=$(step_field "$id" 4)
  printf '== %-20s ' "$id"
  t0=$(date +%s); verdict=""; note=""

  if [ -n "$ports" ]; then
    busy=$(port_busy $ports)
    if [ -n "$busy" ]; then
      verdict=FAIL; note="ports in use before it started: $busy"
      echo "ports in use before the step started: $busy" > "$log"
    fi
  fi

  if [ -z "$verdict" ]; then
    rm -f "$work/.gate-sid"
    CUR_WORK=$work
    GATE_WORK="$work" ALLOWLIST="$ALLOWLIST" setsid --wait bash -c 'echo $$ > "$GATE_WORK/.gate-sid"; exec timeout -k 30 "$1" bash "$2" --run-step "$3"' \
      gate "$tmo" "$REPO/scripts/rc/release-gate.sh" "$id" > "$log" 2>&1 < /dev/null &
    wait_pid=$!
    for _ in 1 2 3 4 5 6 7 8 9 10; do [ -s "$work/.gate-sid" ] && break; sleep 0.2; done
    CUR_SID=$(cat "$work/.gate-sid" 2>/dev/null)
    wait $wait_pid; rc=$?
    stop_step "$CUR_SID" "$work"; CUR_SID=""
    case $rc in
      0) problems=$( { check_common "$log"; fn="check_$(echo "$id" | tr - _)"; declare -F "$fn" >/dev/null && "$fn" "$log"; } 2>&1 )
         if [ -z "$problems" ]; then verdict=PASS; else
           verdict=FAIL; note=$(echo "$problems" | head -1)
           { echo; echo "--- release-gate: the step exited 0, but:"; echo "$problems"; } >> "$log"
         fi;;
      77) verdict=SKIP; note=$(grep -m1 '^SKIP: ' "$log" | sed 's/^SKIP: //');;
      124|137) verdict=FAIL; note="timed out after ${tmo}s";;
      *) verdict=FAIL; note=$(grep -E '(^|[^A-Za-z_"])FAIL([^A-Za-z_"]|$)' "$log" | grep -v 'tolerated' | tail -1 | cut -c1-160); [ -n "$note" ] || note="exit code $rc";;
    esac
  fi

  if [ -n "$ports" ] && [ "$verdict" != SKIP ]; then
    busy=$(port_busy $ports)
    [ -n "$busy" ] && { sleep 5; busy=$(port_busy $ports); }
    if [ -n "$busy" ]; then
      echo "release-gate: ports still in use after $id: $busy" >> "$log"
      [ "$verdict" = PASS ] && { verdict=FAIL; note="left ports in use: $busy"; }
    fi
  fi
  dur=$(( $(date +%s) - t0 ))
  case $verdict in
    FAIL) FAILS=$((FAILS + 1));;
    SKIP) SKIPPED=$((SKIPPED + 1));;
    PASS) [ "$KEEP" = yes ] || case $id in rc-tmkms) ;; rc-*|client-python) find "$work" -mindepth 1 -maxdepth 1 ! -name '*.log' ! -name '*.txt' ! -name '*.json' ! -name '*.jsonl' -exec rm -rf {} + 2>/dev/null;; esac;;
  esac
  [ "$id" = build ] && [ "$verdict" = PASS ] && note=$(grep -E '^(go |sha256 )' "$log" | awk '$1 == "go" { os = $3 } $1 == "sha256" { printf "%s %s  ", os, $2 }')
  [ "$id" = test ] && [ "$verdict" = PASS ] && note=$(grep -m1 '^NOTE: ' "$log" | sed 's/^NOTE: //')
  echo "$verdict  $(fmt_dur $dur)${note:+  $note}"
  RESULTS="$RESULTS$id|$verdict|$(fmt_dur $dur)|$note
"
done
trap - INT TERM

TOTAL=$(( $(date +%s) - T_START ))
{
  echo
  printf '%-20s %-7s %-8s %s\n' STEP RESULT TIME NOTE
  printf '%-20s %-7s %-8s %s\n' -------------------- ------ ------- ----
  echo "$RESULTS" | awk -F'|' 'NF > 1 { printf "%-20s %-7s %-8s %s\n", $1, $2, $3, $4 }'
  echo
  # Steps of the default gate that this run left out; a step that is
  # never run by default (rc-cometbft-swap) isn't one.
  notrun=$(for id in $(all_ids); do selected "$id" || { [ "$(step_field "$id" 3)" = yes ] && printf '%s ' "$id"; }; done)
  [ -n "$notrun" ] && echo "not run: $notrun"
  echo "total $(fmt_dur $TOTAL): $RAN steps, $((RAN - FAILS - SKIPPED)) passed, $FAILS failed, $SKIPPED skipped"
  if [ "$RAN" = 0 ]; then echo "RELEASE GATE: nothing ran"
  elif [ "$FAILS" != 0 ]; then echo "RELEASE GATE: FAIL (commit $COMMIT, tree $TREE)"
  elif [ "$SKIPPED" != 0 ] && [ "$STRICT" = yes ]; then echo "RELEASE GATE: FAIL, steps were skipped and --strict was given (commit $COMMIT, tree $TREE)"
  elif [ -n "$notrun" ] || [ "$SKIPPED" != 0 ]; then echo "RELEASE GATE: PASS for the steps run; not the whole gate (commit $COMMIT, tree $TREE)"
  else echo "RELEASE GATE: PASS (commit $COMMIT, tree $TREE)"; fi
} | tee -a "$OUT/summary.txt"

[ "$RAN" != 0 ] || exit 2
[ "$FAILS" = 0 ] || exit 1
[ "$SKIPPED" = 0 ] || [ "$STRICT" != yes ] || exit 1
exit 0
}
main "$@"
