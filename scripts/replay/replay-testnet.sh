#!/usr/bin/env bash
# The retired testnet's replay (docs/REVIEW.md): replay.sh for
# aether-testnet-1. Early testnet blocks need older builds; see replay.sh
# for the environment.
CHAIN_ID=aether-testnet-1 exec bash "$(dirname "$0")/replay.sh" "$@"
