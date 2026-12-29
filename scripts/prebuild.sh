#!/usr/bin/env bash
# Builds what the seed runs, on a workstation: never on a validator
# (CLAUDE.md, "Never build on a validator": compiling on sync3 halted the
# chain for 27 minutes on 2026-10-17). Static linux/amd64 binaries, the
# explorer and x402 gateway frontends, the commit and a SHA256SUMS file,
# in one folder:
#
#   bash scripts/prebuild.sh                 # from a clean checkout of what you deploy
#   scp -r dist/prebuilt-<commit> root@<seed>:/root/
#
# then on the seed, from /root/aether-src at the same commit:
#
#   PREBUILT=/root/prebuilt-<commit> bash scripts/agentservices/sandbox.sh
#   PREBUILT=/root/prebuilt-<commit> PAY_TO=... bash scripts/agentservices/install.sh
#   PREBUILT=/root/prebuilt-<commit> bash scripts/deploy-explorer.sh
#
# Each checks SHA256SUMS before installing anything. NO_WEB=1 skips the
# explorer and x402 gateway frontends (they need npm); deploy-explorer.sh
# then refuses the folder.
#
# The Go binaries are reproducible, as scripts/rc/build-aetherd.sh's are:
# Go is the version go.mod names, fetched by Go itself (GOTOOLCHAIN)
# whatever Go the machine has, with no VCS stamp and an empty build ID.
# Two clean checkouts of one commit give the same sha256 on any machine,
# so a deploy can be checked against anyone else's build.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
[ -z "$(git status --porcelain --untracked-files=no)" ] || { echo "local changes: build from a clean checkout of what you deploy" >&2; exit 1; }
COMMIT=$(git rev-parse --short HEAD)
GO_VERSION=$(awk '$1 == "go" { print $2; exit }' go.mod)
export GOTOOLCHAIN="go${GO_VERSION}" CGO_ENABLED=0 GOFLAGS=-mod=readonly
OUT=${1:-dist/prebuilt-$COMMIT}
mkdir -p "$OUT"
echo "== Building $(git log -1 --format='%h %s') into $OUT with $(go version)"
for c in agentmcp agentservices paywall facilitator jobboard explorer aetherd chainwatch wallet faucet powminer outbound inbound relayer ibcwatch erc8004attest notary historyd jobcheckd x402gateway rpcfilter payoutd; do
  GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags="-buildid= -X main.buildCommit=$COMMIT" -o "$OUT/$c" "./cmd/$c"
  echo "   $c"
done
# The Arbiter is its own module (arbiter/), so the Anthropic SDK it uses
# stays out of the main module and aetherd's bytes don't move.
out_abs=$(cd "$OUT" && pwd)
(cd arbiter && GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags="-buildid=" -o "$out_abs/arbiter" .)
echo "   arbiter"
if [ -z "${NO_WEB:-}" ]; then
  web=$(cd "$OUT" && pwd)/explorer-web-dist
  (cd explorer-web && npm ci --no-audit --no-fund && npm run build -- --outDir "$web" --emptyOutDir)
  [ -f "$web/index.html" ] || { echo "frontend build produced no index.html" >&2; exit 1; }
  echo "   explorer-web-dist"
  gwweb=$(cd "$OUT" && pwd)/x402gateway-web-dist
  (cd x402gateway-web && npm ci --no-audit --no-fund && npm run build -- --outDir "$gwweb" --emptyOutDir)
  [ -f "$gwweb/index.html" ] || { echo "x402gateway frontend build produced no index.html" >&2; exit 1; }
  echo "   x402gateway-web-dist"
fi
git rev-parse HEAD > "$OUT/COMMIT"
(cd "$OUT" && rm -f SHA256SUMS && find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS)
echo "== Done: $(wc -l < "$OUT/SHA256SUMS") files, commit $(cat "$OUT/COMMIT")"
echo "   scp -r $OUT root@<seed>:/root/"
