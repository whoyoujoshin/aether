# Run an Aether validator

Aether (`aether-1`, live since 2026-12-05) has no stake and no sale.
Validator seats go to whoever mines: a miner that does at least 1% of the
chain's recent native work gets a seat for the node it registered, and
its voting power follows its share of the work. Nobody hands seats out,
and nobody can buy one.

The chain needs more independent operators. That is the whole pitch.

## Why it matters now

- **Two validators hold the chain.** On 2026-12-11 one outside operator
  held about 68% of the power and the founder's validator was falling
  under the 1% bar. While one node holds over a third, blocks stop
  whenever it does.
- **Governance opened with six.** Treasury spends and parameter changes
  are refused unless at least four validators are active and none holds
  over a third (the spread lock). That first held on 2026-12-13, with six
  validators and the largest at about 26%. Every validator votes, weighted
  by power and tenure, and no proposal reaches quorum without several of
  them: [GOVERNANCE.md](GOVERNANCE.md).
- **Power moves slowly and only with work.** A newcomer enters at up to
  10% and moves toward its share of the work by at most 10 points of the
  total each boundary (about 2 hours), and only while its node signs.
  Running a validator properly is what keeps the seat; no one can take
  it by any other means than out-mining you.

## What it takes

| | |
|---|---|
| A server | 4 vCPUs, 8 GB RAM, 80 GB disk, Ubuntu or Debian; about $48 a month at DigitalOcean or Akamai. A home PC works for mining, not for validating (one on home Wi-Fi halted the testnet). |
| Mining | Native scrypt on CPUs, about 3,200 hashes a second per thread. A seat needs 1% of the work of the last three epochs; that is a few kH/s today, but it tracks everyone else's hashing. The miner can run on other machines than the validator. |
| Time | An hour to set up, then the node's sync from block 1. |
| Money | None at the start: the account opener sends a new miner 0.001 AETH so its first find can land, and a find needs no fee. |

There are no GPUs or ASICs in this: native work is scrypt over a 128-byte
header, which Litecoin ASICs can't mine, and a GPU miner measured slower
than the same machine's CPU.

## How

On a fresh Linux server, as root:

```bash
curl -fsSLO https://raw.githubusercontent.com/whoyoujoshin/aether/main/scripts/install-aether-node.sh
less install-aether-node.sh                     # read it first
bash install-aether-node.sh --version <latest release> --name <your name> --threads 2
```

It checks the release against its published sha256s, sets up the node
and the miner as services, and opens the miner's account. Then, once the
miner has its first reward, register the node's consensus key to the
miner (the script prints the command). The full guide, including Windows
and mining on other machines, is [OPERATOR.md](OPERATOR.md), "Joining
aether-1". A remote signer keeps the consensus key off the node:
[REMOTE-SIGNER.md](REMOTE-SIGNER.md).

## What you get

Each accepted find pays 85% of a block reward to your miner. Validators
also share part of every block's treasury cut, held in escrow up to a
1,000 AETH bond and paid out above it. AETH has no promised value:
nothing is sold, nothing is promised, and nobody holds your keys.

## What you take on

- Keep the node up and on the current release: consensus upgrades come
  by height, with a runbook and a few days' notice (watch the
  repository's releases).
- The consensus key runs in exactly one place. Two copies signing is
  double-signing: the validator is banned and its escrow burned.
- If you hold over a third of the power, your node going down stops the
  chain until it's back. Run `minerwatch` with `--discord-webhook` and
  `--discord-mention` on another machine so you hear about it in a minute,
  not an hour ([OPERATOR.md](OPERATOR.md) section 7).

## Ask

Open an issue on [the repository](https://github.com/whoyoujoshin/aether/issues)
with questions; security problems go through private vulnerability
reporting ([SECURITY.md](../SECURITY.md)).
