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
| Time | An hour to set up. Replaying from block 1 takes longer; state sync, below, caught a fresh node up in about a minute. |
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
and the miner as services, and opens the miner's account. The script
starts the node replaying from block 1. [Join fast (state sync)](#join-fast-state-sync)
is the fast path for an empty node you initialize yourself: finish it
before the first start, then register and mine. Once the miner has its
first reward, register the node's consensus key to the miner (the script
prints the command). The full guide, including Windows and mining on
other machines, is [OPERATOR.md](OPERATOR.md), "Joining aether-1". A
remote signer keeps the consensus key off the node:
[REMOTE-SIGNER.md](REMOTE-SIGNER.md).

## Join fast (state sync)

A new node normally replays every block from block 1. With state sync it
downloads a recent snapshot of the chain state from a peer, checks it
against trusted headers, and then replays only the blocks since that
snapshot. On 2026-12-15 a fresh v1.0.19 node on a workstation went from
start to caught up in about 50 seconds this way.

State sync only works on an empty node (no blocks yet), and only if a
peer serves snapshots. The node's block history starts at the snapshot
height plus one. Do this before registering and mining.

### 1. Install and initialize

Use the current release,
[v1.0.19](https://github.com/whoyoujoshin/aether/releases/tag/v1.0.19),
and check its sha256. The Linux `aetherd` is
`a726ee3c142e1b49e4a6ff4911a3da1286db5e5d7705f50b5c8709aac5c8596d`.
Any v1.0.6 or later also works: seed2's snapshots are all past height
66,240, the last consensus change.

```bash
aetherd init <your-name> --chain-id aether-1
sha256sum ~/.aether/config/genesis.json
# d61e98355f456efbf97b10c08915e09bcc51731237331e0df1dbd8907dda760c
```

`aetherd init --chain-id aether-1` already fills `seeds` with seed1 and
seed2 (`mainnet/mainnet.go`). Keep them. seed1 is Tokyo and seed2 is
sync4:

```
efdb976786d53f350f639e963faa9fc18d4086c8@seed1.aethchain.org:26656,5c9d635182242bee185bfb582892c29a68770d49@seed2.aethchain.org:26656
```

Snapshots come from seed2. Peer exchange may find other nodes; that is
harmless.

### 2. Pick a trust height and hash

Take the public tip and step back 2,000 blocks. A height between
snapshots is fine.

```bash
TIP=$(curl -s https://rpc.aethchain.org/status | python3 -c 'import json,sys; print(json.load(sys.stdin)["result"]["sync_info"]["latest_block_height"])')
TRUST_HEIGHT=$((TIP-2000))
TRUST_HASH=$(curl -s "https://rpc.aethchain.org/commit?height=$TRUST_HEIGHT" | python3 -c 'import json,sys; print(json.load(sys.stdin)["result"]["signed_header"]["commit"]["block_id"]["hash"])')
echo "$TRUST_HEIGHT $TRUST_HASH"
```

Check the hash against a second source you trust if you can (another
node's RPC, or the explorer).

### 3. Configure state sync

In `~/.aether/config/config.toml`:

```toml
[statesync]
enable = true
rpc_servers = "https://rpc.aethchain.org:443,https://rpc.aethchain.org:443"
trust_height = <TRUST_HEIGHT>
trust_hash = "<TRUST_HASH>"
trust_period = "24h0m0s"
```

`trust_period` has to be well under the window in which a misbehaving
validator can still be punished. In the aether-1 genesis
(`mainnet/genesis.json`) evidence expires after 28,800 blocks or 48 hours,
and the bond cooldown is 43,200 blocks: 60 hours at a 5-second block
([MAINNET.md](MAINNET.md)), 64 h 27 min at the block time measured when
the Osmosis path opened ([OSMOSIS-MAINNET.md](OSMOSIS-MAINNET.md)).
`24h0m0s` leaves margin under both and still covers the trust height
above, which is 2,000 blocks (a few hours) behind the tip. Don't point
`trust_height` further back than the trust period, and don't raise
`trust_period` to the common `168h0m0s`: on Aether that is longer than
the evidence window.

seed2 takes a new snapshot about every 2 hours (every 1,440 blocks) and
keeps the latest two.

### 4. Start and watch

```bash
aetherd start
curl -s localhost:26657/status | grep -E 'latest_block_height|catching_up'
```

The log shows `Discovered new snapshot`, then `Snapshot restored`, then
block sync to the tip. `catching_up` turns false at the tip. Then carry
on with registering and mining.

### Measured on 2026-12-15

Measured on a workstation with v1.0.19, with seed2 as the snapshot peer.

| Step | Time from start |
|---|---|
| Connected to peer | 0.4 s |
| Snapshots discovered (heights 188,640 and 187,200, format 3) | 1.9 s |
| Discovery window ends (default `discovery_time` of 15s), restore starts | 17.9 s |
| Snapshot restored and app hash verified (height 188,640, one 1.3 MB chunk) | 19.7 s |
| Caught up (`catching_up` false), about 1,150 blocks replayed | 50.7 to 51.7 s |

An earlier run caught up in about 40 s. App hashes at 188,700, 189,000
and the tip matched `rpc.aethchain.org`.

### Caveats

- About 15 of the ~50 seconds are the snapshot discovery window.
- `rpc_servers` lists `rpc.aethchain.org` twice because it is the only
  public RPC, so the light client checks against one source. The trust
  hash is what protects you. Verification with the same host twice
  worked without errors.
- Harmless log lines: `Failed to add block ... already committed block`
  during block sync, and `SendTimeout ... peer did not send us anything`
  after.
- A state-synced node has no history before the snapshot. For an
  archive or explorer node, sync from genesis.
- If no snapshot is found the node falls back to block sync from block
  1. Check that seed2 is reachable on port 26656.
- The node still replays up to about 1,440 blocks after restoring, or
  about 2,880 if it uses the older of the two snapshots.
- An empty node used to fail state sync on accountauth (F6 in
  [REVIEW.md](REVIEW.md)); that was fixed in v0.2.21-testnet, so old
  notes saying state sync is broken no longer apply.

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
