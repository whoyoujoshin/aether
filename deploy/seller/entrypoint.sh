#!/busybox/sh
# The seller image's entrypoint (deploy/seller/README.md).
#
#   serve [extra paywall flags]   run the paywall from the environment (default)
#   paywall|wallet|aetherd ...    run that program as given, e.g.
#                                 `paywall preflight --url ...`, `aetherd keys add ...`
#
# `serve` turns the settings in .env into paywall's flags. Anything after it
# is passed to paywall as well, so a flag this script has no variable for
# (see `paywall --help`) goes in compose.yaml's `command:`.
set -eu

case "${1:-serve}" in
  serve) [ $# -gt 0 ] && shift ;;
  -*) ;;
  *) exec "$@" ;;
esac

fail() { echo "seller-entrypoint: $*" >&2; exit 64; }
need() { eval "v=\${$1:-}"; [ -n "$v" ] || fail "$1 is not set: fill it in .env (see .env.example)"; }

need UPSTREAM
need PAY_TO
need PRICE
need NAME
need PUBLIC_URL

CLAIMS_DIR="${CLAIMS_DIR:-/data/claims}"
[ -w "$CLAIMS_DIR" ] || fail "$CLAIMS_DIR isn't writable by uid $(id -u): mount the claims volume there"

set -- \
  --listen "${LISTEN:-:8402}" \
  --upstream "$UPSTREAM" \
  --pay-to "$PAY_TO" \
  --price "$PRICE" \
  --name "$NAME" \
  --description "${DESCRIPTION:-}" \
  --public-url "$PUBLIC_URL" \
  --grpc "${GRPC:-grpc.aethchain.org:443}" \
  --chain-id "${CHAIN_ID:-aether-1}" \
  --settlement-claims "$CLAIMS_DIR" \
  "$@"
[ -z "${FREE:-}" ] || set -- --free "$FREE" "$@"
[ -z "${MIME_TYPE:-}" ] || set -- --mime-type "$MIME_TYPE" "$@"

# USDC on Base: off unless a price is given. Base Sepolia (test USDC,
# x402.org's free facilitator, no key) unless BASE_NETWORK=base.
if [ -n "${BASE_USDC_PRICE:-}" ]; then
  need BASE_PAY_TO
  network="${BASE_NETWORK:-base-sepolia}"
  set -- --base-usdc-price "$BASE_USDC_PRICE" --base-pay-to "$BASE_PAY_TO" --base-network "$network" "$@"
  case "$network" in
    base-sepolia)
      echo "seller-entrypoint: USDC offer is on Base Sepolia: test USDC, no real money. Set BASE_NETWORK=base for mainnet." >&2 ;;
    base)
      key="${CDP_KEY_FILE:-/secrets/cdp-key.json}"
      [ -f "$key" ] || fail "BASE_NETWORK=base needs your Coinbase Developer Platform key at $key: put the portal's JSON file at secrets/cdp-key.json"
      [ -r "$key" ] || fail "$key isn't readable by uid $(id -u): on the host run: sudo chown 65532:65532 secrets/cdp-key.json && sudo chmod 600 secrets/cdp-key.json"
      set -- --cdp-key-file "$key" "$@" ;;
    *) fail "BASE_NETWORK must be base-sepolia or base, not \"$network\"" ;;
  esac
  [ -z "${BASE_ERC8004_AGENT:-}" ] || set -- --base-erc8004-agent "$BASE_ERC8004_AGENT" "$@"
fi

exec paywall "$@"
