#!/bin/bash
# desktop/main.js starts resources/<os>-<arch>/walletapi with a fixed
# command line (aether-1, the public Osmosis endpoints, no --lock-after).
# For the end-to-end run this script sits in that place: it starts the
# real walletapi ($E2E_WALLETAPI) on the same command line, less
# "--network mainnet", plus the devnet and the stand-in. Nothing else
# about the app changes.
args=(); skip=0
for a in "$@"; do
  if [ $skip = 1 ]; then skip=0; continue; fi
  if [ "$a" = --network ]; then skip=1; continue; fi
  args+=("$a")
done
exec "${E2E_WALLETAPI:?}" --grpc 127.0.0.1:37090 --rpc http://127.0.0.1:37657 "${args[@]}" \
  --chain-id aether-rc-pay --explorer "" --opener "" \
  --osmosis-channel channel-0 --osmosis-chain-id osmosis-standin-1 \
  --osmosis-rest "${E2E_OSMOSIS_REST:-http://127.0.0.1:37317}" \
  ${E2E_LOCK_AFTER:+--lock-after "$E2E_LOCK_AFTER"}
