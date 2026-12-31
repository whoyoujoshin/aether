#!/usr/bin/env bash
# npm-audit.sh: npm's advisory check over every package-lock.json in the
# repository, counting only what each package ships (--omit=dev). It
# fails on any moderate, high or critical advisory unless ALLOW names it
# with a reason. Reads the lockfiles only: nothing is installed.
#
#   bash scripts/rc/npm-audit.sh
#
# It needs registry.npmjs.org. Build tools (electron-builder, vite and
# the like) are dev dependencies and aren't counted: they don't reach
# users or servers.
set -euo pipefail

# Advisories we accept, one per line: the GHSA ID, then why.
ALLOW="
"

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

dirs=$(git ls-files '*package-lock.json' | xargs -n1 dirname | sort)
for d in $dirs; do
  name=${d//\//_}
  # npm audit exits 1 when it finds advisories; the JSON is what counts.
  (cd "$d" && npm audit --omit=dev --json >"$work/$name.json" 2>"$work/$name.err") || true
  if ! python3 -I -c 'import json,sys; json.load(open(sys.argv[1]))' "$work/$name.json" 2>/dev/null; then
    echo "npm audit failed in $d:" >&2
    cat "$work/$name.err" >&2
    exit 1
  fi
done

NPM_ALLOW="$ALLOW" NPM_DIRS="$dirs" python3 -I - "$work" <<'PYEOF'
import json, os, sys

work = sys.argv[1]
allow = {}
for line in os.environ["NPM_ALLOW"].strip().splitlines():
    line = line.strip()
    if line:
        gid, _, why = line.partition(" ")
        allow[gid] = why

gated = {"moderate", "high", "critical"}
failed, seen = False, set()
for d in os.environ["NPM_DIRS"].split():
    data = json.load(open(os.path.join(work, d.replace("/", "_") + ".json")))
    vulns = data.get("vulnerabilities", {})
    print(f"\n{d}:")
    direct = []
    for pkg, v in sorted(vulns.items()):
        for via in v.get("via", []):
            if isinstance(via, dict):  # an advisory, not a package it came through
                direct.append((pkg, v.get("severity", "?"), via))
    if not direct:
        print("  no advisory in what it ships")
        continue
    for pkg, sev, via in direct:
        gid = via.get("url", "").rsplit("/", 1)[-1] or str(via.get("source"))
        seen.add(gid)
        if gid in allow:
            mark = "allowed"
        elif via.get("severity", sev) in gated:
            mark, failed = "FAIL", True
        else:
            mark = "low"
        print(f"  {mark:8} {gid} {pkg} {via.get('range', '')} ({via.get('severity', sev)}): {via.get('title', '')}")

stale = sorted(set(allow) - seen)
if stale:
    print("\nAllowed but no longer found (drop them from ALLOW):", ", ".join(stale))
if failed:
    print("\nnpm-audit: FAILED. Update the package or its lockfile (npm update <pkg> --package-lock-only,"
          " or an override in package.json when the parent pins the old version), or, only when"
          " no fix exists and nothing we ship can be harmed, add it to ALLOW with the reason.")
    sys.exit(1)
print("\nnpm-audit: passed")
PYEOF
