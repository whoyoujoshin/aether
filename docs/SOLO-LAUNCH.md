# Solo launch: `aether-1` with one validator

**Decided 2026-12-03 (Joshua):** `aether-1` launches with one genesis
validator, Joshua's. Other validators join the way the seat rule already
lets them: by mining. This replaces the plan to wait for seven
independent operators before launch (`MAINNET.md` §3, §8), after
`aether-rc-1` drew no applications.

## What the chain already does

Nothing in the seat rule needs a minimum number of validators
(`docs/SEAT-RULE.md`):

- `cmd/rcgenesis` with one operator makes a genesis with one validator.
  CometBFT runs on one validator.
- Anyone who mines native work and registers a consensus key can earn a
  seat. A miner qualifies with 1% of the last three epochs' work, and the
  top 21 are seated. Power follows work.
- A newcomer gains at most 10 points of the total power an epoch, so
  passing a third takes about 4 epochs (~10 h) and two thirds about 7
  (~17 h). `minerwatch` alerts on `validator_new` and
  `power_concentrated`.
- Once 21 seats are taken, the top 21 by work hold them.
- A boundary where nobody qualifies keeps the current set.
- Merged (AuxPoW) work earns its share of the reward but seats nobody
  on `aether-1` (`FreshMergedSeatWorkHeight`). AuxPoW doesn't add
  consensus security: blocks are final when validators holding two
  thirds of the power sign them, and PoW decides who those validators
  are.

## The spread lock (built 2026-12-03)

While the set is the founder's, governance is the founder's: one
validator passes any proposal. So on a fresh chain (`aether-1`,
`aether-rc-*`) two kinds of proposal wait until the set is spread out
(`x/governance/spread_lock.go`):

- **Treasury spends**, of any denom. Fees and the treasury's share of
  rewards still collect; nothing leaves.
- **Every param-change proposal**, whatever it carries (2026-12-04). That
  covers the inflow caps (genesis lists none, so IBC inflow, USDC
  included, stays closed), IBC client recovery and params, sends and
  escrows from governance's own account (it holds other proposals'
  pending deposits), and pow params. The lock first held a list of
  message types; each review found one the list missed (an escrow paid
  from governance's account; a pow top-K that keeps the lock from
  lifting), so it now holds them all. The founder governs alone until
  the lock lifts, so nothing is lost: a change needed before then is a
  binary upgrade every node can see.

**Never, locked or not, may a proposal set pow's top-K below 4.** Fewer
seats than the lock needs would keep it from ever lifting, and with the
lock holding no proposal could raise it again.

**Spread** means at least `SpreadMinValidators` (4) active validators,
none holding more than a third of the voting power. The check runs when
the proposal is submitted (refused with governance code 13,
`ErrSpreadLocked`) and again when it passes, since the set can change
during the vote (the proposal lands `EXECUTION_FAILED`, deposits
refunded).

**Where to watch it.** The explorer's Validators page has a Spread lock
panel, from `/api/spread`: validators seated against the 4 needed, the
largest validator's share against a third, and each miner in the seat
window with whether it is seated, clears the 1% bar, or has no consensus
key registered (work that earns rewards but holds no seat). It applies
this rule to what the node reports (the count from x/pow's active set,
powers from CometBFT's validator set), so for a block or two after a
boundary its share can trail the keeper's; `cmd/explorer/spread_test.go`
holds it to governance's cases.

**Every route is checked (Gitty's review, 2026-12-03).** The first
version checked only the message a proposal carried, and Gitty found two
routes past it, both through a key holding governance's authority: an
authz grant from governance, and an authenticator on governance's own
account (then `MsgExecAuthenticated`). Now:

- x/inflowcap's own handler checks the lock (`WithSpreadLock`), so a
  list change is refused whatever route reaches it.
- On a fresh chain no proposal may hand governance's authority to anyone
  (governance code 14, `ErrDelegatesAuthority`), locked or not: an authz
  grant or fee allowance with governance as granter, or any
  x/accountauth message naming governance's account, at any depth of
  nesting. Without this a grant made while the founder governs alone
  would outlive the lock. Addresses are compared as decoded bytes, not
  strings: bech32 also accepts an all-upper-case address for the same
  account, which got past a string compare (Gitty's re-review).
- `MsgExecAuthenticated` has `GetMessages()`, so the nested checks see
  inside it.

What it does and doesn't do:

- **No proposal can lift it.** It is code, not a param. A founder who ran
  a build without it would compute a different state from every other
  node, and any full node would see the app hash split. That's why a
  second, independent full node matters from block 1 (Roles, below).
- **It counts seats, not people.** One person mining into four accounts
  would lift it. It is a public, checkable commitment, not a proof of
  independence.
- **The testnet is never locked**, so its history replays unchanged.

Checked by `x/governance/spread_lock_test.go`, the fresh-chain app
tests that pass proposals (`TestTreasuryCoinSpend_GovernancePaysUSDC`,
`TestInflowCap_ListedByGovernance`: refused with two validators, passed
with four; `TestInflowCap_SpreadLockSeesThroughMsgExec`: an inflow-cap
change wrapped in an authz `MsgExec` is refused too),
`app/spread_lock_routes_test.go` (the authz-grant and accountauth routes,
upper-case addresses, the handler's own check, every param change held
while locked including an escrow from governance, and top-K below 4
never; each fails with its fix removed), and on a
devnet.

**Rehearsal (2026-12-03, `scripts/rc/solo-launch.sh`, an
`aether-rc-solo` devnet, 20-block epochs):** the founder alone made
blocks from genesis, registered its key from its first reward (4.25
AETH), and its treasury spend was refused at block ~12 (code 13, "1
active validators, 4 needed"). Three miners were opened with 1 AETH
each, registered and mined; the founder's power went 100, 90, 80, 70,
60, 50, 40% (10 points an epoch) and held at about 40%, its share of the
work, so the lock stayed shut. With the founder's duty turned down it
fell to 33.4% (still locked) and then 29.6%, with the others at 26.6,
25.5 and 18.3%, and the same spend was accepted (code 0) at block ~410.

**Gitty's rerun (2026-12-03, at `a6801cb`, 8 cores, about 8 minutes):**
passed. The founder's spend was refused alone (code 13, "1 active
validators, 4 needed"); after the three miners joined its share fell 10
points an epoch from 100% to 41.2%, then to 31.2% with the others at
25.3, 24.3 and 19.1% at tip 165, and the same spend was accepted (code
0). All four `register` calls returned code 0, with no panics or
consensus failures; rehearsal genesis sha256 `638da5b0…6fd41e`. That
run predates #248.

**Gitty's rerun at `7e9c666` (2026-12-04, after #248 and #249, 8 cores,
6 min 32 s):** passed. The founder's spend was refused alone (code 13,
"1 active validators, 4 needed"). The fourth validator appeared at tip
83, and the lock still held until none was over a third. It lifted at
tip 163 with 31.0, 30.0, 21.5 and 17.5%, and the same spend was accepted
(code 0). All four `register` calls returned code 0, and the founder's
first reward was 4.25 AETH. Rehearsal genesis sha256
`f0487a61c34cb479d16567abe5d0ee047304a46509f69f6f98eac0e68a03ed48`.
The rehearsal submits only a treasury spend, so #248's refusal of every
param change while locked is checked by the app tests
(`app/spread_lock_routes_test.go`), not on the devnet. It is run once
more on the release build.

**Genesis carries no grants (built 2026-12-04, `cmd/rcgenesis`).**
Genesis never passes through governance's proposal checks, so
`rcgenesis` refuses a base with any authz grant or fee allowance, or a
non-empty x/accountauth section (whose genesis has no fields today): a
fresh chain starts with none, as it starts with no balances. A grant
from governance's own account in genesis would otherwise act for
governance without a vote. Anyone can rerun `rcgenesis` on a fresh
`aetherd init` base with the published `operators.json` and compare the
sha256. Gitty checked it at `7e9c666` (2026-12-04): a fresh
`aetherd init` base was accepted and wrote an `aether-1` genesis, and a
base with one authz grant, one fee allowance or a non-empty accountauth
section was refused, each with its own error.

## What a solo launch means

Say these plainly in the launch announcement:

1. **One machine is the chain.** When the founder's validator is down, no
   blocks are made, and nothing is lost: blocks resume when it is back.
   It runs on a server, never on DardenPC.
2. **Early on, a takeover is cheap.** The founder's seat is as strong as
   the founder's hash. Anyone with more native hash passes a third of
   the power in ~10 hours and two thirds in ~17. That is the rule working,
   and the alerts make it visible, but nothing stops it.
3. **The founder governs until the set is spread.** The lock keeps the
   treasury and IBC inflow shut until then. Other governance is the
   founder's.
4. **No legal review** (Joshua, 2026-12-05: launch without one;
   `MAINNET.md` §7). The fair launch carries the position: no sale, no
   premine, nothing promised. Say only what the chain does, never what
   AETH might be worth.

## Roles

- **Joshua:** the only genesis validator and its miner, from block 1
  (the miner registers the genesis key from its first reward, as in
  `docs/OPERATOR.md`). On a server with a sentry node in front.
- **Gitty:** a non-validating full node from block 1, at their own
  provider: the public seed and RPC, and the independent check that every
  block's app hash is the one the released binary computes. Gitty may
  mine into a seat later like anyone else.
- **Not two validators at genesis.** With two at equal power, blocks need
  both (two thirds of the power), so either one down stops the chain:
  worse than one.

## Before genesis

- [x] The validator server: `aether-1-validator`, a new DigitalOcean
      droplet (`s-4vcpu-8gb`, $48/month, Ubuntu 24.04) in London,
      created 2026-12-04. Its IP is kept out of this repo and every
      public place: Tokyo is its sentry and only peer (London runs
      `pex = false`, allows 26656 only from Tokyo; Tokyo lists it as a
      persistent, private and unconditional peer). London is apart from the
      testnet's seed (NYC), sync3 (SF), Sydney and the Tokyo full node.
      Hardened as Tokyo was; no Go, repo, key, binary or service yet. Its
      consensus key is made fresh there, only when Joshua says; no
      testnet key is reused. No testnet droplet is deleted for it yet:
      Gitty's check (2026-12-04, peer-1 out of the set) found sync4
      holding 28.0% of the testnet's power, so deleting it would leave
      72.0% online until liveness removals (at most 10% of the power an
      epoch) drain it, and then the seed (41.4%) and Sydney (36.6%) each
      over a third. It stays until the testnet is retired.
- [x] Gitty's full node server, another provider and region: Akamai
      Cloud (Linode) Shared 8 GB in Tokyo 3 (4 vCPU, 160 GB disk,
      $48/month), Ubuntu 24.04, `104.105.139.18`, up 2026-12-04.
      Prepared the same day (Gitty): chrony synchronized; SSH keys only
      (password login off, root by key only); ufw denies incoming except
      22 and 26656; a no-shell `aether` user with home `/var/lib/aether`;
      an empty `/opt/aether/bin`; the journal capped at 500 MB. No Go, no
      repo clone, no key, no aetherd yet. Rebooted for a libc6 update
      and renamed `aether-tokyo` the same day (back on SSH in about 90 s,
      ufw and the clock unchanged, kernel `6.8.0-149-generic`). Still to
      do: the binary, `aetherd init` and its config once the launch tag
      exists, and the genesis file on the day.
      The node runs as `aether` with `--home /var/lib/aether/.aether`,
      RPC and gRPC on localhost until Caddy fronts them on 443.
- [x] The release: **`v1.0.0`**, tagged 2026-12-05 by Joshua at
      `29a682329209692a1c1083ae0d0f98eb68d29f0d`. The release run built
      the four archives and published a full release with mainnet notes;
      the desktop installer, MCP bundle, MCP Registry and client
      packages were skipped, as designed. Its `aetherd` matches a clean
      `scripts/rc/build-aetherd.sh` build of the tag: linux/amd64
      `01065d7c1c334f6152e18988ec69a6f5073a103302d892c8307859fe776df51a`,
      windows/amd64
      `28e424e8468437456c34d9b3780bc27f7610f847500893463677e68d345ecf93`.
      Tag the commit by its hash (`git tag v1.0.0 <sha>`), never a
      branch name. A tag without `-testnet` publishes the binaries
      alone, as a full release with mainnet notes: no desktop installer
      (testnet wallets don't see it either way: their update channel is
      `testnet`), no MCP bundle or Registry entry, and no npm or PyPI
      clients: those ship with the `-testnet` tags and name both
      networks.
- [x] A rehearsal on an `aether-rc-solo` devnet from the release build
      (Gitty, 2026-12-05, `v1.0.0` binary): passed with the tag's script
      (lifted at tip 181, 27.6/27.0/25.7/19.6; spend code 0). A rerun
      with main's script held the lock (one miner at 34.4%) and then
      drained the founder, whose duty the script turns down to 0.05:
      rehearsal tuning, not a bug (seats follow work; the lock never
      protects a seat).
- [x] The genesis: [`mainnet/genesis.json`](../mainnet/genesis.json),
      sha256 `d61e98355f456efbf97b10c08915e09bcc51731237331e0df1dbd8907dda760c`,
      from [`mainnet/operators.json`](../mainnet/operators.json) (sha256
      `a17a3c76d7293abb6a0d601268dbe59b99a19cef74c6c4965cffdfd758df829d`):
      `aetherd init genesis-base --chain-id aether-1` on a fresh home,
      then `rcgenesis --base <home>/config/genesis.json --operators
      operators.json --chain-id aether-1 --genesis-time
      2026-12-05T06:00:00Z`, both from `v1.0.0`. Gitty built it twice
      and Claude twice on fresh bases, the same hash each time; Tokyo
      and London start from it. One validator (London, `9A78BD5E…`,
      power 1,000,000), one account (the founder's miner
      `aether1ksl6a2x…22kh`), no balances.

## Launch (2026-12-05)

- **Block 1** at 12:00:00 AM CST (06:00 UTC), proposed and signed by
  London alone. Tokyo's app hash matched London's at block 1 and 4,801.
  Neither `aetherd` restarted.
- **The founder's miner** first ran with `--fees 40uaeth`, which an
  empty account can't pay, so no proof landed. A lone native proof
  needs no fee (`app/mining_fee.go`), so it runs with `--fees 0uaeth`
  (`powminer`'s default; its help text no longer suggests otherwise).
  With no seat work, the boundary at block 1,439 left the set as it
  was.
- **First accepted proof** at height 4,753 (tx `3F029FD6…87B3`, code 0),
  reward 4.25 AETH.
- **London's key registered** to the founder's miner at height 4,790
  (tx `C8242698…CB81`, code 0). The miner was stopped for it (it signs
  from the same account, the sequence race of the rehearsal) and
  restarted at 6:42 AM CST. The seat then showed 285,960 work, eligible.

## Public endpoints (2026-12-05)

All on Tokyo, behind Caddy on 443; London has none and is reachable only
from Tokyo.

| What | Where |
|---|---|
| RPC | `https://rpc.aethchain.org` |
| gRPC | `grpc.aethchain.org:443` (TLS) |
| Account opener | `https://open.aethchain.org/request` |
| Explorer | `https://explorer.aethchain.org` (mainnet wording, PR #262; the old `:8081` is closed) |
| MCP (read-only) | `https://mcp.aethchain.org/mcp`, A2A at `/a2a` (`agentmcp --http` from `8e2acfb`, since 2026-12-06) |

The names are on `aethchain.org` (Cloudflare DNS only, no proxy; Let's
Encrypt certificates on Tokyo; Gitty, 2026-12-05, the opener's name at
about 7 PM CST). The launch-day names under `104-105-139-18.sslip.io`
serve the same and keep working: the launch post and the `v1.0.0` to
`v1.0.2` clients name them. A domain we hold can't be lost the way the
retired testnet's sslip.io names were, when their IP went back to the
provider.

`wallet.MainnetNetwork` and `clients/testdata/networks.json` name the
RPC, gRPC and opener, so `--network mainnet` (agentmcp, walletapi) and
`network: "mainnet"` (TypeScript, Python) need no endpoint given.

- **RPC comes from a second, non-validating `aetherd` on Tokyo**, not
  from Tokyo's main node. CometBFT answers `net_info` and
  `dump_consensus_state` by GET, by a JSON-RPC POST to `/` and over
  `/websocket`, so blocking paths in Caddy can't keep London's address
  out (clients need POST). The second node has its own home, RPC and gRPC
  on other localhost ports, P2P on localhost only, `pex = false`, and
  Tokyo's main node as its only peer, so it never learns London's
  address. Gitty checked `net_info` by GET, POST and websocket: only
  `127.0.0.1`. Caddy's path blocks stay as a backstop. Tokyo's main node
  and London were not restarted for any of it.
- **The opener** (`faucet --opener`, its own key in a file keyring on
  Tokyo) sends a new address 0.001 AETH once, only while the chain has no
  account for it. Address `aether1ey6gvlzhaw2qvfde2uhvk2ghwdajaaljuzp52g92rutgz3v8sftqqa9nwz`;
  5 AETH from the founder at block 5,224 (tx `4077CF25…`; the founder's
  miner paused for it). First opening at 5,235 (tx
  `2179E673463F3A6C766AEA46E2B357E23C3D0114C1C1A3A267D4FCE851F84C98`,
  code 0); the same address again was refused `account_exists`. While the
  spread lock holds, treasury spends are refused, so the founder tops it
  up; governance takes over once the set is spread. Its key has no
  written recovery words: it is a small hot wallet, kept small, and a new
  key replaces it if Tokyo is lost.

## Mining on aether-1

Anyone can mine; a miner's account needs only the opener's 0.001 AETH,
since a lone native proof pays no fee (`app/mining_fee.go`). In a browser,
the explorer's Mine page (`https://explorer.aethchain.org/mine`)
makes the key, opens the account and mines, with no node. From the
command line:

1. Download the `v1.0.0` archive for your platform and check it against
   the release's `SHA256SUMS`.
2. Make the miner's key in an encrypted keyring and write down its
   words:

   ```
   wallet create miner --keyring-backend file
   ```
3. Open its account (once; `account_exists` means it is open already):

   ```
   curl -s -X POST https://open.aethchain.org/request \
     -H 'Content-Type: application/json' -d '{"address":"aether1..."}'
   ```
4. Mine, with the keyring's passphrase in a file only you can read
   (`AETHER_KEYRING_PASSPHRASE_FILE`, docs/SERVICE-KEYS.md):

   ```
   powminer --miner aether1... --from miner --keyring-backend file --chain-id aether-1 \
     --rpc https://rpc.aethchain.org --grpc grpc.aethchain.org:443 \
     --auto-submit --loop
   ```

   `powminer` from `v1.0.0` reaches gRPC without TLS, so it can't use
   the public `:443` endpoint; `v1.0.1` and later can (or mine against a
   node of your own, `--rpc http://127.0.0.1:26657 --grpc localhost:9090`).
5. Rewards come with every accepted proof. A validator seat also needs a
   node of your own and its consensus key registered to the miner
   (`docs/OPERATOR.md` §6): seat work counts from then on.

## Still open after launch
- [x] Endpoints: in `wallet/network.go` and
      `clients/testdata/networks.json` (above).
- [x] The opener: live, funded and tested (above).
- [x] The explorer's Mine page opens accounts through the opener
      (`--faucet-api`, Gitty, 2026-12-05; only the explorer restarted).
      Checked over HTTPS: a bad address refused, an existing account
      `account_exists`. The `/faucet` page, hidden from the menu, says
      on mainnet that there is no faucet and points to Mine (#263; live
      on Tokyo from `8660b50`, Gitty, 2026-12-05 at about height 5,597:
      explorer binary `9c366523…dfd35`, web files `f6919547…c84e`; only
      the explorer restarted, the previous build kept for rollback).
- [x] `minerwatch` alerts (Gitty, 2026-12-05): instant, through a
      forwarder on Tokyo, with a check every 30 minutes as a backstop.
      A second instance alerts when the opener falls under 1 AETH (test
      alert 7:02 PM CST); the 30-minute watch checks it's running and
      watches the founder validator's signing and new registrations.
- [x] The announcement: an X thread (2026-12-05); its third post, on
      seats, went out after the signing proof was live.

## Changes after launch (2026-12-05)

Each is a consensus change gated by `gates.AfterLaunch` (on aether-1 at
their own height, on `aether-rc-*` from block 1, never on the retired
testnet or other devnets). Every node (London, Tokyo's main and RPC
nodes, sync4) swapped one at a time, London last.

| | Height | Release | Why | Live |
|---|---|---|---|---|
| Native difficulty cap `1<<62` (`x/pow/native_cap.go`, [runbook](UPGRADE-NATIVE-CAP.md)) | 9,000 | `v1.0.1` (`2d5d9fb`) | Native hash passed what the 100,000,000 cap holds at one find a minute; past it, finds come every block at a full reward each | 12:36 PM CST; app hashes matched 8,990–9,010; `max_difficulty` reads `4611686018427387904` |
| Signing proof (`x/pow/signing_proof.go`, [runbook](UPGRADE-SIGNING-PROOF.md)) | 12,240 | `v1.0.2` (`1c2f914`) | A miner with most of the work could register a key, never sign, and climb past a third through the downtime reserve: a permanent halt | 5:07:56 PM CST; app hashes matched 12,230–12,250 |
| ICA host off (`app/ica_host_gate.go`, [runbook](UPGRADE-ICA-HOST.md)) | 43,200 | `v1.0.4` (`2065df5`) | Genesis allows any message for interchain accounts other chains control; anyone can connect over IBC, and params can't change while the spread lock holds | all four nodes on it by 2026-12-06 ~1 PM CST; live at 43,200 (12:31:47 PM CST 12-07): all four agreed on 43,190–43,210, on `v1.0.5` by then |
| Recipient guard (`app/recipient_guard.go`, [runbook](UPGRADE-RECIPIENT-GUARD.md)) | 63,360 | `v1.0.5` | A wallet that makes secp256k1 keys shows 20-byte `aether1…` addresses no Aether key can sign for; anything sent there is stuck for good. Needed before the chain-registry listing | not yet |
| Nil precommits count as signed (`x/pow/nil_signed.go`, [runbook](UPGRADE-NIL-SIGNED.md)) | 66,240 | `v1.0.6` | While one validator holds over two-thirds, CometBFT makes every other validator's precommit nil; the signing proof and downtime check counted only commit votes, so no one could ever join that validator's set | all four nodes on `v1.0.6` 12-08 by 8:02 AM CST |

- `v1.0.1`: linux `aetherd` `6f9a5d88…cea7`, windows `d03f08c2…82c9`.
- `v1.0.2`: linux `aetherd`
  `84fdd50ac46d3e20ca7084aa06afb85baa29acfd3d76a36e24ecd1f22b94fd5a`,
  windows `32f405a855d58955a94a790d9c0aee3f05ddd8615bf2d90e9df27401ca504405`;
  the release, a clean `build-aetherd.sh` build and Gitty's build all
  match. All four nodes have run it since 12:01 PM CST. The clients
  `aether-chain-client` 1.0.2 are on npm and PyPI.
- On launch day an outside miner had almost all of the native work
  (difficulty passed 52,700,000 by 9:15 AM CST, about 2 MH/s) but
  registered no consensus key, so it earns rewards and holds no seat.
  Difficulty later fell back to about 8,500,000.
- GPU (Gitty's `gpubench`): an Intel UHD 730 does about 2.1 kH/s of
  native scrypt against 8.7 kH/s on the same machine's CPU.

### London's restarts and the double-sign check

CometBFT's `double_sign_check_height` (10 by default, in London's
`config.toml`) makes a validator refuse to start if its key signed any
of the last N blocks. A lone validator always has: it signed every
block, and no block is made while it's down. So every London restart
since launch (`v1.0.1`, `v1.0.2`, `v1.0.4`) needed it set to 0 for the
start and put back afterwards: a hand edit at the moment the chain is
stopped. The `v1.0.4` swap on 2026-12-06 also stopped the chain for
about 2 minutes (12:53:53 to 12:55:56 PM CST), when a swap script
stopped `aetherd` without starting it again.

While London is the only validator the check protects nothing: it can
never pass, and what it guards against (the same key signing in two
places) is prevented only by running one London process, stopping it
fully before starting it again. So it stays **0 on London while London
is alone** (Joshua, 2026-12-06; Gitty had London at 0), with no edit at
each restart. **Set it back to 10 once London holds under a third of
the power**, at its next planned restart: only then do blocks continue
while London is down, so the check can pass. A second validator alone
isn't enough: while London holds over 2/3 (or over 1/3), no block is
made while it's down, its own recent signatures are always there, and
with 10 it would refuse to start. (Corrected 2026-12-08; the earlier
wording said "once a second validator is active".)

### London's peers: Tokyo and sync4 (2026-12-17)

On 2026-12-17 blocks stopped for 24 minutes at 210,653. No node was down.
Tokyo's main node was the only path between London and the other
validators, and it slowed while reclaiming memory: its `GOMEMLIMIT` was set
equal to its service's memory limit, and the host's swap was full. Neither
side, London (44.5%) or the other five, saw the other's proposals in time,
so no round reached two thirds. Blocks resumed when Tokyo's main node
restarted with a lower cap.

**London now has two peers.** sync4 (seed2) lists London in
`persistent_peers`, `unconditional_peer_ids` and `private_peer_ids`, and
London's firewall rules (ufw and DigitalOcean's cloud firewall) allow
26656 from Tokyo and sync4 only. London wasn't restarted. `private_peer_ids`
keeps sync4 from passing London's address on, so the address is still
known only to Tokyo's main node and sync4. Gitty's health check expects
two peers on London and flags London's address if it ever shows up in
sync4's address book or on the public node.

**Memory caps:** keep each node's `GOMEMLIMIT` 300 to 600 MiB under its
unit's `MemoryHigh`. Go can then collect its garbage before systemd
squeezes the process.

### Tokyo down, chain up (2026-12-19/20)

From about 10:33 PM CST on 2026-12-19 to 5:35 AM CST on 2026-12-20,
Tokyo's main node had no peers and took no new connections. The chain
kept making blocks: London reached the other validators through sync4,
its second peer since 2026-12-17. Everything public that reads Tokyo
stopped at block 248,716 (10:33:49 PM CST) for about seven hours: `rpc.`,
`grpc.` and `rest.aethchain.org`, the hosted MCP, the paid services and
the job board. The explorer, which reads Tokyo's main node, served
`/openapi.json` without its paid routes after its 10:59 PM restart.
Nobody noticed until the morning.

**What Tokyo's main node looked like (Gitty, 5:16 AM CST):** `numPeers=0`
in every journal line, handshakes timing out (`secret conn failed`,
`Peer filter timed out`); RSS 3.4 GB against a `GOMEMLIMIT` of 2400 MiB;
the host's swap full (495 of 495 MB); 945 open files (limit 65,535); the
accept queues on RPC (26657) and gRPC (9090) full at 4,097 of 4,096. The
explorer held 2,952 of the connections to those ports; every other
service held one. pprof didn't answer, so there is no goroutine dump.
Most likely Tokyo's main node stalled on memory, as on 2026-12-17, and
the explorer, whose RPC calls had no timeout, piled up a connection per
page view while it did. That is not proven.

**Recovery (approved by Joshua):** Tokyo's main node was force-killed
(SIGKILL after `systemctl restart` hung for 60 s) at 5:18:06 AM CST and
caught up by 5:20 (252,853 at 5:20:36, level with London). The explorer
recovered without a restart. The public RPC node didn't reconnect on its
own (CometBFT waits longer between each retry to a lost peer); restarted
at 5:33:46 AM CST, it caught up by 5:35:05, and `rpc.`, `rest.` and the
hosted MCP matched London at 253,003. London and sync4 weren't touched.

**Fixes:**
- The explorer bounds its connections to its node: one shared RPC client
  with a 20 s timeout and 32 connections per host, a 20 s deadline on its
  gRPC calls, at most 64 API requests waiting on the node (the rest get
  503), time limits on the service directory's reads, and the directory
  read at start (`cmd/explorer/node.go`). Tests recreate the stall.
- Tokyo's main node: `iavl-cache-size = 200000`. It turned out to be set
  already, on 2026-12-16 (backup `app.toml.pre-memcap-20261216`), so the
  restart planned for it on 12-20 wasn't made.
- An alert when the public RPC's newest block is more than a few minutes
  old, so an outage like this is seen in minutes, not hours.
- After a long outage, check the public node's peers: it may need a
  restart to reconnect to Tokyo's main node.

**Explorer fix live (#367, `b6a131c`, Gitty, 2026-12-20, 8:44:22 AM
CST):** `/opt/aether/bin/aether-explorer-b6a131c` (`38faabfc…99df90`,
the same as Gitty's and Claude's builds), flags and frontend
(`explorer-web-7a91202`) unchanged; backups
`/root/aether-explorer.service.pre-b6a131c` and
`aether-explorer-530c408.pre-b6a131c`; nothing else restarted. The
journal logged `service directory: 5 listings read in 66ms`,
`/openapi.json` lists all five `/svc` routes, `/api/services` answers
200 in ~0.5 s, and AgentCash's discover finds the five paid routes with
no warnings. At 8:45 AM the explorer held 27 connections to Tokyo main
(25 RPC, 2 gRPC), under its cap of 32. Tokyo main's memory swings
between ~520 MB and ~1.86 GB (10-minute samples, 5:20 to 8:50 AM), with
`iavl-cache-size = 200000` already set and `inter-block-cache = true`:
load and garbage collection, not the cache filling. The explorer reads
Tokyo main (its default `localhost:9090` and `:26657`), while the
paywalls and the job board read the public node; pointing the explorer
at the public node too would leave Tokyo main, London's sentry, serving
only peers.

**Explorer on the public node (Gitty, 9:04:52 AM CST, approved by
Joshua):** `--grpc localhost:9190 --rpc http://localhost:26757`, binary
unchanged, unit backup `/root/aether-explorer.service.pre-publicnode`.
Afterwards it held no connections to Tokyo main, and its pages, the
OpenAPI document and the Mine page all answered. Tokyo main still read
2.3 GB at 9:05, so something besides the explorer loads it.

**Alerting:** the 6-hourly liveness check reads Tokyo main's local RPC,
so it can't see the public node fall behind. The fix is `chainwatch` on
sync4 (not Tokyo, which would go down with it), watching sync4's RPC and
`rpc.aethchain.org`: `node_behind` when the public node is 30 blocks
behind, `rpc_unreachable` after four failed polls, `tip_stalled` when
sync4 has no block for 3 minutes, to Discord.

## The first outside validator (2026-12-07)

An outside miner, `aether12kucq8…dsvsrn` (validator `32487CC2`),
registered a consensus key at 43,843 (tx `B1CBF4C7…C2193`, code 0). At
the 44,639 selection (epoch 30) it held 38.36% of the window's work
(13.44B) and qualified; the founder held 0.21% (74.8M) with no work that
epoch, under the 1% bar, which is measured on eligible work only (Gitty).
Under the rule it enters at 10% at 44,641 and gains up to 10 points a
boundary (about 2 h) while it keeps the work and signs at least 90% of
an epoch's blocks; the founder falls by the same. Past 1/3 (it can halt
blocks by going offline) four boundaries after entry, past 2/3 (it makes
blocks alone) seven after. The founder's 2.5 kH/s on London can't hold a
share against it.

**Decided 2026-12-08 (Joshua): the seat rule runs.** Seats go to whoever
mines, as launched; no rule change aimed at it. The answer is more
independent miners registering (which also lifts the spread lock) and
asking the operator to run the node properly.

**Its first epochs:** it signed few blocks. Over a single peer (Tokyo),
its node entered each height after London had already committed it,
because London (over 2/3) commits on its own vote at once: its
precommits arrived nil (`flag3`). Advice sent: `timeout_commit = "1s"`
and `timeout_propose = "5s"` under `[consensus]`, `flush_throttle_timeout
= "10ms"` under `[p2p]`, all local settings. Until it signs at least 90%
of an epoch, the signing proof holds its share where it is. London's
address stays private: Tokyo is the only public peer for everyone.

**Correction (2026-12-08):** those settings couldn't help, and didn't
(Gitty's tally: 92.6% nil over 3,318 blocks, also on blocks it proposed).
The cause is CometBFT's ordering while one validator holds over
two-thirds, and the fix is on the chain's side: from 66,240 a nil
precommit counts as signed ([UPGRADE-NIL-SIGNED.md](UPGRADE-NIL-SIGNED.md)).

## The testnet is retired (2026-12-05)

`aether-testnet-1` was halted at 1,069,889 and its servers destroyed
(Gitty). sync4 now runs an aether-1 full node and keeps the testnet's
data (9.2 GB), the only full copy of its history; the archive on
Gitty's computer is metadata only (1.6 MB). Its hosted services (the
public `/mcp`, the test wallet, the paywalls, the faucet, the quest)
went with it. The seed's IP, `157.245.252.221`, can be given to someone
else, so nothing should connect to `*.157-245-252-221.sslip.io` again:
remove any connector or listing that names it.

The code stays. aether-1 is the default in every tool and client
(`wallet.DefaultNetwork`); `--network testnet` and `aether-testnet-1`
are refused with a pointer to this date. Testnet height gates keep their
values, so a replay of the testnet's history still works.

## Claims about quantum resistance

Accurate wording: **account signatures are post-quantum** (ML-DSA-44),
and an account can rotate its key without changing its address.
Validators' consensus keys are ed25519, as in every CometBFT chain, and
IBC light clients verify the other chain's signatures. Don't say "the
chain is quantum-safe".
