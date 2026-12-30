#!/usr/bin/env bash
# vulncheck.sh: Go's own vulnerability check (govulncheck) over every Go
# module we ship, failing on any vulnerability our code calls that isn't
# in ALLOW below with a reason.
#
#   bash scripts/rc/vulncheck.sh            # check
#   GOVULNCHECK=/path/to/govulncheck bash scripts/rc/vulncheck.sh
#
# It needs vuln.go.dev (govulncheck's database). It installs govulncheck
# at the pinned version below when GOVULNCHECK isn't given and none is on
# PATH. Only findings with a call path from our code count: govulncheck
# also lists vulnerable modules we import but never call, which are
# printed for information and don't fail the check.
#
# bench/ is checked and printed but never fails the run: it stays on
# Go 1.25 on purpose (see CLAUDE.md) and is a benchmark run from a
# workstation, not a service or binary we ship.
set -euo pipefail

GOVULNCHECK_VERSION=v1.11.0

# Gated modules (directories with a go.mod).
MODULES=". arbiter sim worker"
# Report-only modules.
REPORT_ONLY="bench"

# Findings our code reaches that we accept, one per line: ID, then why.
# Each needs a reason that holds until it is removed; an entry that no
# longer appears is reported as stale so it can be dropped.
ALLOW="
GO-2026-5932 golang.org/x/crypto/openpgp: the Cosmos SDK keyring imports openpgp/armor for armored key import and export, of our own keys only. No fixed version exists while the SDK uses it.
GO-2023-1821 cosmos-sdk x/crisis does not halt the chain: no binary we ship links x/crisis (only relayer/relayertest, a test package); govulncheck reaches it through module.Manager's interface calls. No fixed version.
GO-2023-1881 cosmos-sdk x/crisis does not charge ConstantFee: same as GO-2023-1821, no binary we ship links x/crisis. No fixed version.
"

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

if [ -z "${GOVULNCHECK:-}" ]; then
  if command -v govulncheck >/dev/null 2>&1; then
    GOVULNCHECK=$(command -v govulncheck)
  else
    echo "== Installing govulncheck $GOVULNCHECK_VERSION"
    GOFLAGS= go install "golang.org/x/vuln/cmd/govulncheck@$GOVULNCHECK_VERSION"
    GOVULNCHECK="$(go env GOPATH)/bin/govulncheck"
  fi
fi
echo "== $("$GOVULNCHECK" -version 2>/dev/null | grep -E "^(Scanner|DB updated):" | tr "\n" " ")"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

scan() { # module dir -> $work/<name>.json
  local dir=$1 name=${1//\//_}
  [ "$name" = . ] && name=root
  echo "== Scanning $dir"
  # govulncheck exits 3 when it finds vulnerabilities; the JSON is what
  # counts. Any other failure (no database, a build error) stops the run.
  local rc=0
  (cd "$dir" && "$GOVULNCHECK" -format json ./... >"$work/$name.json") || rc=$?
  if [ "$rc" != 0 ] && [ "$rc" != 3 ]; then
    echo "govulncheck failed in $dir (exit $rc)" >&2
    exit 1
  fi
}

for m in $MODULES $REPORT_ONLY; do scan "$m"; done

VULN_ALLOW="$ALLOW" VULN_GATED="$MODULES" VULN_REPORT="$REPORT_ONLY" python3 -I - "$work" <<'PYEOF'
import json, os, sys

work = sys.argv[1]
allow = {}
for line in os.environ["VULN_ALLOW"].strip().splitlines():
    line = line.strip()
    if line:
        vid, _, why = line.partition(" ")
        allow[vid] = why

def name(m):
    return "root" if m == "." else m.replace("/", "_")

def read(path):
    """govulncheck -format json writes a stream of JSON objects."""
    s, dec, i, out = open(path).read(), json.JSONDecoder(), 0, []
    while True:
        while i < len(s) and s[i].isspace():
            i += 1
        if i >= len(s):
            return out
        obj, i = dec.raw_decode(s, i)
        out.append(obj)

def findings(module):
    called, imported, summary = {}, set(), {}
    for o in read(os.path.join(work, name(module) + ".json")):
        if "osv" in o:
            summary[o["osv"]["id"]] = o["osv"].get("summary", "")
        f = o.get("finding")
        if not f:
            continue
        trace = f.get("trace") or []
        if trace and trace[0].get("function"):
            fix = f.get("fixed_version", "") or "none"
            called[f["osv"]] = (trace[0].get("module", "?"), trace[0].get("version", "?"), fix)
        else:
            imported.add(f["osv"])
    return called, imported - set(called), summary

failed, seen = False, set()
for kind, mods in (("gated", os.environ["VULN_GATED"]), ("report", os.environ["VULN_REPORT"])):
    for m in mods.split():
        called, imported, summary = findings(m)
        print(f"\n{m} ({'checked' if kind == 'gated' else 'report only'}):")
        if kind == "report":
            # govulncheck takes a module's stdlib version from its go line, so
            # bench's "go 1.25.0" lists every Go fix since: a count is enough.
            print(f"  {len(called)} vulnerabilities its code calls (not checked; run govulncheck in {m}/ for the list)")
            continue
        if not called:
            print("  no vulnerability our code calls")
        for vid in sorted(called):
            mod, ver, fix = called[vid]
            seen.add(vid)
            if vid in allow:
                mark = "allowed"
            elif kind == "gated":
                mark = "FAIL"
                failed = True
            else:
                mark = "report"
            print(f"  {mark:8} {vid} {mod}@{ver} (fixed in {fix}): {summary.get(vid, '')[:100]}")
        if imported:
            print(f"  imported but not called: {', '.join(sorted(imported))}")

stale = sorted(set(allow) - seen)
if stale:
    print("\nAllowed but no longer found (drop them from ALLOW):", ", ".join(stale))
if failed:
    print("\nvulncheck: FAILED. Fix each FAIL above (update the module or toolchain),"
          " or, only when no fix exists and our code can't be harmed, add it to ALLOW"
          " in scripts/rc/vulncheck.sh with the reason.")
    sys.exit(1)
print("\nvulncheck: passed")
PYEOF
