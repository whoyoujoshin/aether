# Become a validator on aether-1

`aether-1` is Aether's mainnet, live since 2026-12-05. Nobody hands out
seats and nothing is staked. You run a **node**, which signs blocks, and a
**miner**, which proves work. A miner with at least 1% of eligible work
over the last three epochs gets a seat for the node it registered. Power
follows that share, and moves at most 10 points of the total each epoch.

The public testnet (`aether-testnet-1`) was retired on 2026-12-05. Do not
follow older copies of this page that still name that chain, its faucet,
or `*.157-245-252-221.sslip.io`.

**The current path is [OPERATOR.md, "Joining aether-1"](OPERATOR.md#joining-aether-1).**
That section is the whole walkthrough: release binary, genesis, seeds,
account opener, mining, registering the consensus key, and taking the
seat. On Linux, [`scripts/install-aether-node.sh`](../scripts/install-aether-node.sh)
does the first steps in one command.

The seat rule is in [SEAT-RULE.md](SEAT-RULE.md). For aether-1 in general,
see the [README](../README.md#aether-1-mainnet).
