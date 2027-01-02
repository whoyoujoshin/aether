# Running an Aether validator

This guide takes an operator from nothing to a validator seat. `aether-1`
has been live since 2026-12-05, so **start with "Joining aether-1" just
below**: it is the whole path for a new operator today. Sections 1 to 7
are the reference it points into, written for `aether-1`.

## Joining aether-1

1. **Get the latest `aetherd`** (v1.0.33 or later: every node needs it
   before block 520,680), from the
   [latest release](https://github.com/whoyoujoshin/aether/releases/latest)
   or built with `scripts/rc/build-aetherd.sh` (section 1), and check its
   sha256 against the release. One binary replays the chain from block 1:
   every rule change since launch is gated by height inside it.
2. **Make the node and the miner key** (section 2), with
   `--chain-id aether-1`.
3. **Use the published genesis:** from the release after `v1.0.9`,
   `aetherd init <name> --chain-id aether-1` writes it for you (embedded
   in the binary, `mainnet/`), with the two public seeds, `timeout_commit = "5s"`
   and `minimum-gas-prices = "0.0001uaeth"`, and prints the genesis
   sha256. With an older `aetherd`, copy
   [`mainnet/genesis.json`](../mainnet/genesis.json) to
   `~/.aether/config/genesis.json` yourself. Either way, check
   `sha256sum` prints
   `d61e98355f456efbf97b10c08915e09bcc51731237331e0df1dbd8907dda760c`.
4. **Configure and sync** (section 4): with an older `aetherd`, set `seeds =
   "efdb976786d53f350f639e963faa9fc18d4086c8@seed1.aethchain.org:26656,5c9d635182242bee185bfb582892c29a68770d49@seed2.aethchain.org:26656"`,
   `minimum-gas-prices = "0.0001uaeth"` (older releases wrote
   `0.0001aeth`, a denom nobody pays in, so the node refused every fee) and
   `timeout_commit = "5s"`. Then `aetherd start` and wait until
   `curl -s localhost:26657/status | grep catching_up` shows
   `"catching_up": false`.

   **On Linux,** [`scripts/install-aether-node.sh`](../scripts/install-aether-node.sh)
   does steps 1 to 6 in one command, as root on a fresh server
   (`--version vX.Y.Z --name <name> [--threads N]`): it downloads and
   checks the release, makes an `aether` user, runs `aetherd init` and
   checks the genesis, makes the miner key in an encrypted keyring (its
   password sealed as a systemd credential so the miner starts at boot),
   opens the miner's account, and installs `aether-node` and
   `aether-miner` as systemd services. `--dry-run` shows everything it
   would write without touching the system.

   **On Windows,** run the node (and its miner) in the background, started
   at boot and restarted within a minute if it stops, with
   [`scripts/windows/install-aether-node.ps1`](../scripts/windows/install-aether-node.ps1)
   from PowerShell as Administrator (the comments at its top show the
   options). It registers two scheduled tasks, "Aether Node" and "Aether
   Miner", and never starts a second copy of either.
5. **Open the miner's account.** A new address has no account, and a
   proof can only land for an account that exists. The account opener
   sends 0.001 AETH, once, to an address the chain has never seen, after
   a small proof of work that `wallet` (in every release archive) solves:

   ```bash
   wallet open-account <your miner address>
   ```

   Without `wallet`, `curl -X POST https://open.aethchain.org/request -H
   'Content-Type: application/json' -d '{"address":"<your miner
   address>"}'` works too; `wallet open-account` also solves the
   opener's `/challenge` first, as Aether Pay's Mine tab and agentmcp's
   `open_account` do.

6. **Mine** with `powminer` against your own node (section 5, with
   `--chain-id aether-1`; a native proof needs no fee). Each accepted
   proof pays 85% of the block reward to the miner.
7. **Register your consensus key to your miner** (section 6, with
   `--chain-id aether-1`) once the miner holds its first reward: the
   200 uaeth fee comes from it. Stop the miner while you send the
   registration, since both sign from the same account, then restart it.
   The miner can run on another machine than the validator ("Mining on a
   different machine" in section 6).
8. **Take the seat.** At the next epoch boundary (every 1,440 blocks,
   about 2.3 hours) your miner is seated if its window work is at least 1%
   of all eligible work. It enters at up to 10% of the power and moves
   toward its share of the work by at most 10 points of the total each
   boundary, **only while the node signs**: a validator that signed under
   90% of an epoch's blocks can't gain share at that boundary
   (`docs/UPGRADE-SIGNING-PROOF.md`). Section 7 covers staying in.

Until four validators are active and none holds over a third, governance
can't spend the treasury or change parameters (the spread lock,
`docs/SOLO-LAUNCH.md`): each new operator brings that closer.

Seats on Aether aren't handed out. A validator holds voting power only
while the miner account bound to it proves work: power is in proportion
to the difficulty its accepted submissions met over the last three
epochs, and a miner needs at least 1% of that work to qualify
(`docs/SEAT-RULE.md`). So an operator runs two things that belong
together: a **node** that signs blocks, and a **miner** that keeps its seat.

## What an operator is

The launch needs at least seven operators before mainnet's phase 2, none
above a third of the power (`docs/MAINNET.md` §3). An operator:

- **Is independent.** No other operator controls, pays for or can reach
  its validator or miner: no shared people, keys, cloud account or home
  network.
- **Is spread out.** No two operators in one data center, and no more than
  a third of the power on one cloud provider.
- **Mines its own seat,** from its own hash or a pool it runs: at least 1%
  of the window's work. On `aether-1` only native work counts toward seats
  for now (merged mining earns rewards but no seat; `docs/SEAT-RULE.md`).
- **Runs it properly:** a server, not a home PC (peer-1 on a home
  connection was voted out twice and halted the chain once); a sentry node
  in front; the consensus key in one place only.
- **Is reachable:** a contact who can swap a binary before an upgrade
  height.

## What you need

- **A server for the validator**, with 4 vCPUs, 8 GB of RAM and 80 GB of
  disk. Give aetherd room (`GOMEMLIMIT` below the box's memory).
- **A second, smaller server for the sentry** (2 vCPUs, 4 GB), in another
  data center if you can.
- **CPU for mining.** Native mining is scrypt; the desktop miner does
  about 3,300 hashes a second per core. Run it on the validator box only
  if the box has cores to spare: a miner starving the node of CPU makes it
  miss blocks.
- **Go is not needed to run anything,** only to build. Build with the
  script below on any machine and copy the binary over.

## 1. Build `aetherd` and compare it with everyone else's

Every operator builds the same commit and gets the same file, byte for
byte, so the hashes prove everyone runs the same code:

```bash
git clone https://github.com/whoyoujoshin/aether && cd aether
git checkout <the tag the launch names>
bash scripts/rc/build-aetherd.sh          # Linux; GOOS=windows for Windows
```

It prints the binary's sha256. Post it where the operators coordinate and
compare: every hash for the same commit and platform must match. The
script fetches the Go version `go.mod` names, strips the build machine's
paths, and refuses a checkout with uncommitted changes. Checked
2026-11-01: two clones at different paths, with separate build caches,
gave identical binaries for Linux and for Windows.

To use the release's own binary instead, check it first. From a clone:

```bash
bash scripts/rc/check-release.sh <tag>
```

It downloads the release's `SHA256SUMS` and the Linux and Windows
archives, checks every file and every binary inside them against those
sums, then builds `aetherd` from the tag's commit (in a throwaway
worktree, with the script above) and compares the two byte for byte.
Every line should say PASS. `--no-build` skips the build and only checks
the sums.

## 2. Make the node and the miner key

On the validator server:

```bash
aetherd init <your-name> --chain-id aether-1
aetherd keys add miner --keyring-backend file      # the miner's ML-DSA-44 key
aetherd comet show-validator                       # the node's consensus public key
aetherd keys show miner -a --keyring-backend file  # the miner's address
```

- `config/priv_validator_key.json` is the **consensus key**: it signs
  blocks. Back it up encrypted and offline. It must only ever run in one
  place: two nodes signing with one key is double-signing, which bans the
  validator and burns its escrow. When you move a node, stop the old one
  before starting the new one. A consensus key stays with the first miner account
  that registered it: if you ever switch to a new miner account, make a
  new consensus key for it too.
- Write down the miner key's recovery phrase and keep it off the server.
  Services that sign unattended open a `file` keyring from a passphrase
  file (`docs/SERVICE-KEYS.md`).

**Send the coordinator three things, nothing else:** your name, the JSON
`aetherd comet show-validator` printed, and your miner's address. Never
send a private key or a recovery phrase.

## 3. The genesis file

On `aether-1` the genesis is already published. From the release after
`v1.0.9`, `aetherd init <name> --chain-id aether-1` writes it (embedded
in the binary). Otherwise copy [`mainnet/genesis.json`](../mainnet/genesis.json)
to `~/.aether/config/genesis.json`. Check:

```bash
sha256sum ~/.aether/config/genesis.json
# d61e98355f456efbf97b10c08915e09bcc51731237331e0df1dbd8907dda760c
```

A new miner's account is opened by the account opener (0.001 AETH, once)
before the first proof can land; see "Joining aether-1" above. A mining
submission needs no fee.

## 4. Configure the node

In `config/config.toml`:

- `timeout_commit = "5s"` on every validator. One node at 60 s once made
  every block wait for it.
- **Behind a sentry:** set `pex = false` and `persistent_peers =
  "<sentry-id>@<sentry-ip>:26656"`, and don't open the validator's P2P port
  to the world. On the sentry, set `pex = true`, list the validator in
  `persistent_peers` and in `private_peer_ids` (so the sentry never gossips
  its address), and add the other operators' sentries.

In `app.toml`, or with the flag:

- `minimum-gas-prices = "0.0001uaeth"` (decided 2026-11-03). Every
  validator asks the same price. A lone mining submission passes at any
  price.
- **Fees in USDC (once USDC is listed).** aether-1's USDC is Circle's USDC
  from Injective over `channel-1`; on Aether its denom is
  `ibc/ED4C195406CEFBAC6CF3AA64BBF84292910D27B51C78D81374101F9424BC1EC1`
  (docs/INJECTIVE-MAINNET.md). To take fees in it, add it to the same
  line at the decided `0.0005` per gas and restart the node at your next
  planned restart:

  ```toml
  minimum-gas-prices = "0.0001uaeth,0.0005ibc/ED4C195406CEFBAC6CF3AA64BBF84292910D27B51C78D81374101F9424BC1EC1"
  ```

  A fee passes if it covers either price, so AETH fees work exactly as
  before. Fees in any denom go to the treasury at the end of the block.
  This is node config, not a chain rule: nothing breaks while nodes
  differ. A node **without** the voucher in its line refuses a
  transaction whose fee is only in USDC (`insufficient fees`) and does
  nothing else differently: it still relays and validates blocks that
  carry USDC-fee transactions other nodes accepted, and USDC transfers,
  payments and escrows that pay their fee in AETH pass through it as
  usual. Wallets ask the node they use for its prices
  (`cosmos.base.node.v1beta1` Config) and pay in AETH where USDC isn't
  priced, so the only people affected are those holding USDC and no
  AETH, who need a node that lists it. Wallets also refuse a node's
  price above 0.001 per gas in any denom, so don't set the USDC price
  higher than that. Copy the denom exactly: a wrong hash prices a token
  that doesn't exist.
- **Mempool, for tipping.** aetherd ranks waiting transactions by how far
  their fee per gas is over your minimum price, and a mining find goes
  first (`app/tipping.go`), so a sender who tips gets into a busy block
  ahead of transactions paying only the minimum. That works only while
  CometBFT's own mempool has room: when it is full it refuses everything,
  tip or not. In `config.toml` give it several blocks' worth: `[mempool]
  size = 20000` (about 80 MB of transactions; the default is 5,000), and
  in `app.toml` `[mempool] max-txs = 20000` to match (left at -1, aetherd
  holds 5,000).
- `iavl-cache-size` can come down from 781,250 if memory is tight.

**A remote signer** (tmkms, or horcrux for a threshold key) keeps the
consensus key off the validator: CometBFT's `priv_validator_laddr` points
at it. Aether's consensus keys are ordinary ed25519: **tmkms 0.15 works**
(checked on a devnet 2026-12-12; setup and caveats in
[REMOTE-SIGNER.md](REMOTE-SIGNER.md)). horcrux is untried.

## 5. Start the miner

Once the node has caught up (`catching_up: false`), **start the miner**:

```bash
powminer --miner <your miner address> --from miner --keyring-backend file \
  --chain-id aether-1 --rpc http://127.0.0.1:26657 --grpc localhost:9090 \
  --auto-submit --loop --fees 0uaeth
```

A native submission needs no fee. `powminer` reads the keyring in
`~/.aether`; `--duty` below 1 makes it rest between rounds. It hashes on
one thread unless given `--threads N` (about 3,200 hashes a second per
thread). On the validator's own machine leave it cores to sign with (on
4 vCPUs, at most `--threads 2`) and run the miner at low priority
(`nice -n 19`, or `Nice=19` in its systemd unit). A find takes about as
many hashes as the difficulty, on average.

**Why at once:** the seat rule moves power toward the miners who do the
work, by up to 10 points of the total each epoch (1,440 blocks, about
2.4 hours). A seat whose miner does nothing loses its share to those who
mine.

## 6. Register your consensus key to your miner

Registering the consensus key to your miner account is what lets that
miner's work count for a seat. It costs one ordinary fee, which the
first reward pays:

```bash
validatorkeygen --miner <your miner address> --home ~/.aether \
  --chain-id aether-1 --fees 200uaeth --keyring-backend file
# then run the aetherd tx pow register-validator-pubkey command it prints,
# adding --gas 400000
```

Run it on the validator node: it reads the node's own
`priv_validator_key.json`, so the key registered is the one that signs.
Register a different key and your miner becomes a validator nothing signs
for. One consensus key, one miner account: never register the same key
under two.

### Mining on a different machine

The seat belongs to the miner account, not to a machine, so the miner can
run anywhere: a desktop with more cores than the validator has, or several
CPUs' worth of hashing that would otherwise starve the node. The validator
machine then holds only the consensus key (`config/priv_validator_key.json`)
and never needs the miner's key.

- **On the miner machine,** put the miner key in the keyring at
  `~/.aether` (`powminer` always reads that folder; it has no `--home`)
  and point `powminer` at your node, or at the public endpoints:

  ```bash
  powminer --miner <your miner address> --from miner --keyring-backend file \
    --chain-id aether-1 --rpc https://rpc.aethchain.org --grpc grpc.aethchain.org:443 \
    --auto-submit --loop --threads <N> --fees 0uaeth
  ```

  Aether Pay's Mine tab works too.
- **Register once, in two steps.** On the validator machine, run
  `validatorkeygen` as above: it reads the node's consensus key and prints
  the `aetherd tx pow register-validator-pubkey <pubkey> <signature> ...`
  command. Nothing in it is secret (a public key and a signature over your
  miner address). Run that command on the miner machine, which needs only
  the `aetherd` binary, with `--home` changed to the miner machine's
  keyring folder (`~/.aether`) and `--node https://rpc.aethchain.org:443
  --gas 400000` added. Stop the miner while you send it, since both sign
  from the same account.

Checked on a devnet (2026-12-11): a node whose home held no keyring, a
miner home that held only the keyring and ran no node, the registration
sent from the miner home (code 0) and its mining there; the node entered
the set at 10% at the next boundary.

Check where you stand at any time:

```bash
aetherd q pow seat-work <your miner address>   # window work, the 1% bar, whether you meet it
aetherd q pow active-validators
```

## 7. Staying in the set

**Get told the moment your node stops signing.** `minerwatch` (in every
release archive) watches your validator and posts to a Discord channel
when it misses commits, when the chain stops, when your node can't be
reached, and when your seat is at risk or lost, mentioning you so your
phone rings:

```bash
read -rs MINERWATCH_DISCORD_WEBHOOK && export MINERWATCH_DISCORD_WEBHOOK   # paste the channel's webhook URL
minerwatch --address <your miner address> --discord-mention <your Discord user ID> \
  --state ~/.minerwatch.json
```

Run it somewhere other than the validator, so it still speaks when the
validator's machine is down; it reads the public node by default
(`--grpc` for another). Your Discord user ID: Settings, Advanced,
Developer Mode, then right-click your name and Copy User ID.
`--discord-events` picks the events (`minerwatch -h` lists them).
`--job-poster <address>` adds alerts for work waiting on a job board
poster (docs/JOBS.md, "Get told when work comes in"). On
aether-1 the chain stopped for hours at 134,248 while one validator's
node was down and nobody reached its operator.

- **Keep mining.** Power follows the last three epochs' work.
- **Keep signing.** A validator missing most of the liveness window is
  removed until the next boundary. Removals between boundaries are capped
  at 10% of the power, so a big validator going offline slows blocks
  instead; but a validator above a third of the power stops the chain
  whenever it's offline. Watch your share.
- **Alerts:** `minerwatch` (your miner's work, selection, removal,
  concentration) and `chainwatch` (blocks stopping) post to a webhook.

## 8. Upgrades

A consensus change ships with an activation height. Before it:

1. Build the release commit with `scripts/rc/build-aetherd.sh` and compare
   hashes with the other operators, or run `scripts/rc/check-release.sh
   <tag>` to check the release's binary against that build.
2. Swap the binary one node at a time, only while the others are signing:
   stop the node, replace the binary, start it, and check it signs again
   before the next operator goes.
3. Each upgrade's runbook names an abort line: if not enough of the power
   has swapped by then, everyone goes back to the old binary and the
   height moves.

A change that adds a store halts every node at its height; each restarts
once on the new binary, and blocks resume when more than two thirds of the
power is back (`docs/UPGRADE-INFLOWCAP-FEES.md` is a worked example).

## For the coordinator

1. Collect each operator's name, `aetherd comet show-validator` JSON and
   miner address into `operators.json`:

   ```json
   [
     {"name": "alice", "consensus_pubkey": {"@type": "/cosmos.crypto.ed25519.PubKey", "key": "o/ZeCt..."}, "miner": "aether1..."},
     {"name": "bob",   "consensus_pubkey": "VhtqpK...", "miner": "aether1..."}
   ]
   ```

2. Build the genesis:

   ```bash
   aetherd init coordinator --chain-id aether-rc-dev --home /tmp/base
   go run ./cmd/rcgenesis --base /tmp/base/config/genesis.json \
     --operators operators.json --chain-id aether-rc-dev \
     --genesis-time 2026-12-01T16:00:00Z --out genesis.json
   ```

   It refuses a chain ID that isn't fresh (`aether-1` or `aether-rc-*`), a
   key or miner listed twice, and a base file that gives anyone a balance.
   It writes validators and accounts in a fixed order, so the same input
   gives the same file, and prints its sha256. It also locks escrow for
   43,200 blocks (3 days) and keeps evidence 48 hours, so a validator
   that double-signs can't take its escrow out before the evidence lands.
   Blocks are capped at 4 MB and 200,000,000 gas.

3. Share `genesis.json` and its hash; every operator checks it.

4. Fund the opener (`faucet --opener`) once the founders have mined, so
   newcomers can open accounts (`docs/MAINNET.md`).

## Rehearsed (2026-11-01)

Two operators on an `aether-rc-ops` devnet, each with its own node and
miner key, both nodes asking 0.0005uaeth, genesis from `rcgenesis` (pow
params patched afterwards to difficulty 20,000 and 20-block epochs, for
speed):

- Both nodes held the same genesis (one hash), and both genesis
  validators signed from block 3.
- Operator A's miner account started with nothing; its first fee-free
  find paid it 4.25 AETH.
- A registered its consensus key from that reward (200 uaeth fee, 163,632
  gas). At the next boundaries A's miner replaced its genesis placeholder
  in the active set, and power moved from 50/50 to 70/30, the seat rule's
  10 points an epoch, toward the operator who mined. Operator B, which
  didn't mine, was fading: the reason to start the miner at once.
