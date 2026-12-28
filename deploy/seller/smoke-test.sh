#!/usr/bin/env bash
# Runs the seller kit against its stand-in API on this machine and checks
# what a buyer and the directory would see. Plain HTTP on a local port, no
# public hostname, no chain: nothing is paid or listed.
#
#   bash deploy/seller/smoke-test.sh            # builds the image first
#   IMAGE=aether-paywall:test bash deploy/seller/smoke-test.sh   # uses one already built
#
# Needs Docker with compose, curl and python3.
set -euo pipefail
cd "$(dirname "$0")"

IMAGE="${IMAGE:-}"
PORT="${PORT:-18080}"
project=aether-seller-smoke
work=$(mktemp -d)
compose() { docker compose -p "$project" --env-file "$work/env" -f compose.yaml -f compose.demo.yaml "$@"; }
cleanup() { compose down -v >/dev/null 2>&1 || true; rm -rf "$work"; }
trap cleanup EXIT
say() { printf '\n== %s\n' "$*"; }
die() { echo "FAIL: $*" >&2; compose logs --tail 40 >&2 || true; exit 1; }

if [ -z "$IMAGE" ]; then
  IMAGE=aether-paywall:smoke
  say "build $IMAGE"
  docker build -f Dockerfile -t "$IMAGE" ../..
fi

say "image"
docker run --rm "$IMAGE" id
[ "$(docker run --rm "$IMAGE" id -u)" != 0 ] || die "the image runs as root"

say "a payee key (throwaway, test keyring)"
payee=$(docker run --rm "$IMAGE" aetherd keys add payee --keyring-backend test --keyring-dir /tmp/k 2>&1 | awk '/^Address:/ { print $2 }')
[ -n "$payee" ] || die "aetherd keys add printed no address"
echo "$payee"

cat > "$work/env" <<ENV
PAYWALL_IMAGE=$IMAGE
UPSTREAM=http://demo-upstream:8000
NAME="Kit smoke test"
DESCRIPTION="Stand-in API. GET /"
FREE=/help
MIME_TYPE=application/json
PUBLIC_HOST=localhost
SITE_ADDRESS=:80
PUBLIC_URL=http://caddy
HTTP_PORT=$PORT
HTTPS_PORT=$((PORT + 363))
PAY_TO=$payee
PRICE="0.001 AETH"
BASE_USDC_PRICE=0.005
BASE_PAY_TO=0x000000000000000000000000000000000000dEaD
BASE_NETWORK=base-sepolia
ENV

say "up"
compose up -d --no-build
base="http://localhost:$PORT"
for _ in $(seq 1 30); do
  code=$(curl -s --noproxy '*' -o /dev/null -w '%{http_code}' "$base/.well-known/x402" || true)
  [ "$code" = 200 ] && break
  sleep 1
done
[ "$code" = 200 ] || die "the manifest never answered 200 (last: $code)"

say "an unpaid request"
headers=$(curl -s --noproxy '*' -D- -o /dev/null "$base/")
echo "$headers" | head -1
echo "$headers" | grep -q '^HTTP/1.1 402' || die "want 402"
required=$(echo "$headers" | tr -d '\r' | awk 'tolower($1) == "payment-required:" { print $2 }')
[ -n "$required" ] || die "no PAYMENT-REQUIRED header"
echo "$required" | base64 -d | python3 -c '
import json, sys
d = json.load(sys.stdin)
offers = sorted((a["scheme"], a["network"]) for a in d["accepts"])
print("PAYMENT-REQUIRED: x402Version", d["x402Version"], "resource", d["resource"]["url"], "offers", offers)
assert d["x402Version"] == 2
assert offers == [("exact", "cosmos:aether-1"), ("exact", "eip155:84532")], offers
'

say "the manifest"
curl -s --noproxy '*' "$base/.well-known/x402" | python3 -c '
import json, sys
m = json.load(sys.stdin)
print(m["name"], "|", m["payTo"], "|", m["price"], m["asset"], "|", [(o["network"], o["priceAmount"], o["symbol"]) for o in m["offers"]])
assert m["payTo"] == sys.argv[1] and m["price"] == "1000" and m["asset"] == "uaeth"
assert m["offers"][0]["network"] == "eip155:84532"
' "$payee"

say "a free path"
[ "$(curl -s --noproxy '*' -o /dev/null -w '%{http_code}' "$base/help")" = 200 ] || die "/help should be free"
echo "/help 200"

say "the claims volume across a restart and a recreate"
compose exec -T paywall sh -c 'test -d /data/claims/served && echo kept > /data/claims/served/smoke-marker'
compose restart paywall >/dev/null
[ "$(compose exec -T paywall cat /data/claims/served/smoke-marker)" = kept ] || die "marker lost on restart"
compose down >/dev/null 2>&1
compose up -d --no-build >/dev/null 2>&1
sleep 3
[ "$(compose exec -T paywall cat /data/claims/served/smoke-marker)" = kept ] || die "marker lost when the containers were recreated"
echo "kept"

say "paywall preflight, inside the container"
# The checks that read the chain (payee-account, payee-balance) need the
# public node; where this runs without it they fail, and that isn't the
# kit's fault. Everything else must not fail.
out=$(compose exec -T paywall paywall preflight --url http://caddy --allow-private || true)
echo "$out"
for check in unpaid-request manifest payee-address aeth-offer free-help; do
  echo "$out" | grep -q "^PASS  $check " || die "preflight: $check didn't pass"
done
echo "$out" | grep '^FAIL' | grep -v '^FAIL  payee-account ' && die "preflight failed a check other than payee-account"

say "mainnet without a key is refused"
if out=$(docker run --rm -e UPSTREAM=http://x -e PAY_TO="$payee" -e PRICE="0.001 AETH" -e NAME=x -e PUBLIC_URL=https://x.example \
    -e BASE_USDC_PRICE=0.005 -e BASE_PAY_TO=0x000000000000000000000000000000000000dEaD -e BASE_NETWORK=base "$IMAGE" 2>&1); then
  die "BASE_NETWORK=base started without a key"
fi
echo "$out"
echo "$out" | grep -q 'needs your Coinbase Developer Platform key' || die "unexpected refusal"

printf '\nPASS\n'
