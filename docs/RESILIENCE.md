# Resilience: aether-1's incidents, replayed

aether-1 has stalled or halted several times since launch, each time for a
different reason. This document replays each kind of incident on local
devnets with controllable faults, records what happened, and turns that
into settings and checks for aether-1's nodes, each with the measurement
behind it.

Everything here ran on one machine on `aether-rc-*` chains. No server and
no `aethchain.org` host was touched.

- [The harness](#the-harness)
- [What to change on aether-1](#what-to-change-on-aether-1), ranked
- Scenarios:
  [a sentry that stalls](#1-a-sentry-that-stalls),
  [finding a sentry again](#2-finding-a-sentry-again),
  [a validator over a third goes offline](#3-a-validator-goes-offline),
  [a bad link](#4-latency-loss-and-a-flaky-link),
  [whole-history searches](#5-whole-history-searches),
  [swaps and halt-height](#6-a-rolling-swap-double_sign_check_height-and-halt-height),
  [nil precommits](#7-nil-precommits-beside-a-validator-over-two-thirds),
  [clock skew](#8-clock-skew)
- [What the harness can't show](#what-the-harness-cant-show)

## What to change on aether-1

Ranked by how much each would have shortened or prevented what aether-1
actually went through. "Measured" is what the replay showed; the section
has the table.

| # | Change | Would have helped | Measured |
|---|---|---|---|
| 1 | **Two private peers for every private node, on different hosts** (London has had this since 12-17; the public RPC node, as far as the notes say, still has one) | 12-17: 24 min with no blocks. 12-19: seven hours of every public endpoint down | One sentry stalled for 90 s: 0 blocks. Two sentries, same stall: 56 blocks, none late, every signature in ([1](#1-a-sentry-that-stalls)) |
| 2 | **Make private links mutual**: each sentry lists the nodes behind it as `persistent_peers` (and `private_peer_ids`, `unconditional_peer_ids`) | 12-17 and 12-19: the public node didn't find Tokyo main again for 8 and 13+ minutes after it was back, and was restarted by hand | One-way: reconnected 709 s after the sentry returned. Mutual: 3 s. `persistent_peers_max_dial_period` did nothing ([2](#2-finding-a-sentry-again)) |
| 3 | **Whole-history searches never reach a node that matters**: no public route to `tx_search`, `block_search` or `GetTxsEvent`; the node behind the public endpoints is not a sentry; `MemoryMax` with `GOMEMLIMIT` well under it and `Restart=on-failure` so it dies and returns instead of stalling | 12-19 (likely), 12-20 and 12-21 stalls; the testnet seed's 10-19 and 10-22 halts | Eight whole-history searches at once on a node capped at 1.5 GB: stopped at the cap, it never came back; killed and restarted at the cap, it was at the tip 8 to 9 s after the flood. On a sentry: the validator behind it signed 3 of 38 blocks; with the sentry's index off, 44 of 44 ([5](#5-whole-history-searches)) |
| 4 | **`double_sign_check_height = 0` on any validator that can hold a third** (London) | Every London restart: 70 s to 1 min 50 s of exits; 12-06: did not start at all | Under a third: 3 exits, 34 s. Over a third: 12 exits in 90 s and never started ([6](#6-a-rolling-swap-double_sign_check_height-and-halt-height)) |
| 5 | **An offline validator stops its miner too** (operator guidance, and say it in the alert) | The slow-block periods after the downtime cap; peer-1's and vencibo's absences | 25% validator offline with its miner on: never removed, block time 0.62 → 1.71 s for as long as it lasted. Miner off: out of the set in three epochs, blocks normal ([3](#3-a-validator-goes-offline)) |
| 6 | **Alerts on the earliest signs**: `n_peers` below expected for 2 min; block age from two vantage points that share no path; missed signatures over 10% of 100 blocks; a node's clock offset over 5 s | Each December incident was noticed late (12-19: seven hours, by morning) | Every replayed stall showed first as a peer count or as two views of the tip disagreeing ([1](#1-a-sentry-that-stalls), [2](#2-finding-a-sentry-again)) |
| 7 | **Clocks checked on every node** (chrony, alert on offset) | Nothing yet. From v1.0.28 a node over 60 s slow stops, and a dominant validator with a fast clock stops everyone else | 70 s slow: signed nothing, `CONSENSUS FAILURE`. Over two thirds and 90 s fast: every other node stopped until restarted ([8](#8-clock-skew)) |
| 8 | **`timeout_commit = "5s"` on every validator**, and wired or 5 GHz links without a VPN for home operators | peer-1's saw-tooth (25 to 41% missed); vencibo's 1 s blocks | 1 s of delay: 0% missed at 5 s blocks, 100% at 1 s. A link silent 20 s a minute: 29% missed ([4](#4-latency-loss-and-a-flaky-link)) |
| 9 | **Nothing more for nil precommits**: the rule from 66,240 is the fix | vencibo's 92.6% nil | 98% nil beside a validator over two thirds, nobody removed ([7](#7-nil-precommits-beside-a-validator-over-two-thirds)) |

What no setting fixes: a validator holding over a third that goes
offline stops the chain until it returns (12-11, 5 h 18 min; 122.8 s
here for a 120 s stop). The remedies are the ones already in hand: more
validators so that nobody holds a third, each large operator under a
supervisor with an alert, and the halt-recovery kit as the last resort.

### Settings, by node

Measured here unless marked "not measured".

**A private validator (London).** `config.toml`: two `persistent_peers`
on different hosts, `pex = false`, `double_sign_check_height = 0`,
`timeout_commit = "5s"`, `[mempool] size = 20000` (not measured: the
default never filled here). Unit:
`Restart=on-failure`, `RestartSec=5`, `GOMEMLIMIT` about 75% of
`MemoryMax` (London's 5,000 MiB under 6,800 M; not measured, a devnet's
state is too small to load a validator's heap). Alerts on
London itself: `n_peers < 2`, own precommit absent, clock offset.

**A sentry (Tokyo main, sync4).** `persistent_peers` lists the private
nodes behind it as well as its public peers; their IDs in
`private_peer_ids` and `unconditional_peer_ids`. No service queries it:
the explorer, MCP, paywalls and job board read the public node (done
12-20). `[tx_index] indexer = "null"` if nothing needs its index (a
search against it then returns an error instead of loading history);
otherwise keep its RPC and gRPC on localhost. `GOMEMLIMIT` about 70% of
`MemoryMax`, `MemorySwapMax=0`, `TimeoutStopSec=30s`.

**The public RPC node.** A second peer (sync4) so that a Tokyo main
stall doesn't freeze it. Caddy refuses the search routes (in place since
12-21) until historyd serves them. `MemoryMax` with `GOMEMLIMIT` about
70% of it, `MemorySwapMax=0`, `Restart=on-failure`, `TimeoutStopSec=30s`
(in place since 12-20: measured here as the difference between a node
that stalls for good and one that is back in 8 to 9 s).

**Every operator's validator.** `timeout_commit = "5s"`, a time daemon,
`Restart=on-failure`, minerwatch's Discord alert, and "node down for
more than a few minutes: stop the miner too".

## The harness

```
scripts/rc/chaos/run.sh list
scripts/rc/chaos/run.sh <scenario>     # sentry-stall, reconnect, third-offline, netem,
                                       # txsearch-flood, swap-halt, nil-precommit, clock-skew
scripts/rc/chaos/run.sh all
scripts/rc/chaos/run.sh stop           # stop whatever a run left behind
```

`CHAOS_WORK` is the work directory (default `$TMPDIR/aether-chaos`). A
scenario removes its chain data when it ends and leaves `report.md`, the
node logs and `samples.csv` there; `CHAOS_SAVE=yes` copies the report to
`scripts/rc/chaos/results/`, where the reports behind this document are.
The whole set takes about five hours on 4 cores, one scenario at a time.
`txsearch-flood` needs about 7 GB of disk and 10 GB of free memory for
its uncapped rows; the others stay under 1 GB of each. Scenarios can run
side by side with separate `CHAOS_WORK` and `PORT_OFF` (a multiple of
1000), but not the ones that depend on power shares: miners starved of
CPU drift towards equal shares.

What a scenario is made of (`scripts/rc/chaos/lib.sh`):

- **The real `aetherd`**, built by `scripts/rc/build-aetherd.sh` from
  the checkout, on a chain made by `cmd/rcgenesis` as on genesis day. The
  chain ID starts `aether-rc-`, so every rule aether-1 has is on from
  block 1: the seat rule, the 1,440-block liveness window, the downtime
  cap, the signing proof, nil precommits counted as signed, CometBFT
  v0.38.27. The devnet's own changes are a short epoch (20 to 60 blocks,
  not 1,440), low mining difficulty and, in most scenarios, 1 s for
  `timeout_commit` instead of 5 s.
- **aether-1's topology.** `pex` is off and every node has exactly the
  links the scenario declares, so a validator can be private behind one
  sentry or two, with a public RPC node behind a sentry, as London, Tokyo
  main, sync4 and Tokyo's public node are.
- **Power the way aether-1 makes it.** A fresh chain sets every genesis
  validator to equal power at block 1 and power then follows seat work,
  so a validator "over a third" is made by its operator's `powminer`
  mining more (`--duty`) and registering its key. Powers therefore wander
  by a few points an epoch, as on aether-1; each table says what they
  were.
- **A fault proxy on every p2p link** (`tools/chaosproxy`). This machine
  has no `tc`/netem, so every link is a TCP connection through a
  userspace proxy that can delay it, add jitter, hold it (up, passing
  nothing), cut it, or emulate packet loss the way TCP shows loss to the
  application: the lost segment arrives one retransmission timeout late
  and everything behind it waits.
- **Process faults:** `SIGSTOP`/`SIGCONT` (a process that stops running
  but keeps its sockets: what a node deep in swap looks like from
  outside), kill and restart, and a supervisor that restarts a dead node
  after 5 s as `Restart=on-failure` does.
- **Memory caps:** a cgroup v1 memory limit per node (what systemd's
  `MemoryMax` sets) with `GOMEMLIMIT` in the node's environment. At the
  cap the kernel either kills the node (this machine has no swap) or,
  with the OOM killer off for that cgroup, stops it there until memory
  is freed, which is how a node behaves under `MemoryHigh` or with swap
  full: alive, sockets open, not running.
- **A wrong clock:** an `aetherd` built from the same source by a copy
  of the Go toolchain whose `time.Now()` adds `$CHAOS_CLOCK_SKEW` to the
  wall clock. The copy lives in the work directory.
- **Load** (`tools/chaosload`): a history of tens of thousands of
  ML-DSA-signed bank sends, and floods of `/tx_search` and `GetTxsEvent`
  against a node. It refuses any target that isn't a loopback address.
- **Measurement** (`measure.py`): per block, the round it was decided in
  and each validator's precommit as the next block's commit records it
  (commit, nil or absent); block intervals from header times; a sampler
  with every node's height, RPC answer time and resident memory each
  second.

None of it changes `aetherd`: the helpers live under `scripts/rc/chaos`
and `go list -deps ./cmd/aetherd` names none of them.

## 1. A sentry that stalls

**On aether-1.** 2026-12-17: Tokyo main, the only node London could reach,
stalled reclaiming memory (`GOMEMLIMIT` equal to its unit's limit, swap
full). Proposals crossed it 6 to 100 s late, London (44.5%) and the other
five (55.5%) each saw only their own side in time, and no block was made
for 24 min 20 s. Two days later Tokyo main stalled again for seven hours
and the chain kept going, because by then London also peered with sync4.

**Replayed** (`run.sh sentry-stall`): `lon` is private and holds over a
third; `v2`, `v3`, `v4` are the other validators; `s1` and `s2` are
sentries; `pub` is a public RPC node behind `s1`. `s1` is stalled for 90 s
three ways: the process frozen (`SIGSTOP`: alive, sockets open, not
running), 8 s of delay on each of its links, and its links cut. First
with `lon` on both sentries, then with `lon` on `s1` alone.
`timeout_commit` is 1 s.

| Sentries lon can reach | lon's share | Fault on s1 | Blocks made during the fault | Longest gap between blocks (s) | First block after the fault ended (s) | Blocks decided after round 0 | lon's precommits: commit / nil / absent | Public node behind s1: most blocks behind | chainwatch alerts (s after the fault began) |
|---|---|---|---|---|---|---|---|---|---|
| two (s1, s2) | 42.2% | process frozen | 56 | 1.8 | 1.0 | 0 | 69 / 0 / 0 | 56 | `node_behind` pub +18 |
| two (s1, s2) | 41.8% | 8 s delay on every link | 56 | 1.8 | 0.7 | 0 | 69 / 0 / 0 | 57 | `node_behind` pub +22 |
| two (s1, s2) | 44.1% | links cut | 56 | 1.9 | 0.6 | 0 | 69 / 0 / 0 | 57 | `node_behind` pub +21 |
| one (s1) | 41.1% | process frozen | 0 | 97.2 | 6.0 | 1 (round 1) | 13 / 0 / 0 | 1 | `tip_stalled` +31, `tip_resumed` +96 |
| one (s1) | 41.1% | 8 s delay on every link | 0 | 100.9 | 10.7 | 1 (round 3) | 13 / 0 / 0 | 1 | `tip_stalled` +29, `tip_resumed` +99 |
| one (s1) | 39.5% | links cut | 0 | 96.5 | 6.1 | 1 (round 1) | 13 / 0 / 0 | 1 | `tip_stalled` +33, `tip_resumed` +98 |

`cmd/chainwatch` watched `lon`, `v3` and `pub` (5 s polls, stall after
30 s, behind after 10 blocks; aether-1's runs at 30 s polls).

All seven nodes had the same app hash afterwards.

**What it shows.**

- With one sentry and the private validator over a third, any stall of
  the sentry stops the chain for as long as it lasts, whichever way it
  stalls. Nothing is removed and nothing is signed late: there are simply
  no blocks. This is 12-17.
- With two sentries the same three faults cost nothing: 56 blocks
  in 90 s, no block later than 1.9 s, every block decided in round 0, and
  `lon` signed every one. This is 12-19, and it is the whole fix.
- Recovery after a 90 s stall is quick (6 to 11 s) and needs no restart:
  the round number had only reached 1 to 3, because rounds don't climb
  while neither side holds two thirds. The 8 s delay was the slowest to
  recover, since the stale traffic queued behind the delay arrives first.
- A public node whose only peer is the stalled sentry stops with it and
  shows the old height while the chain moves on (56 to 57 blocks behind
  here; seven hours on 12-19). An alert that reads the chain through that
  node or that sentry can't see the difference between "the chain
  stopped" and "my view of it stopped".
- chainwatch told the two cases apart when it watched nodes on
  different paths: `node_behind` for the public node within 18 to 22 s
  while the chain went on, `tip_stalled` at its 30 s threshold when it
  really stopped. Watching only nodes behind the stalled sentry, both
  look the same.

**Recommendations.**

1. Keep two private peers on London, on different hosts and providers,
   and treat a London with one peer as an incident. Check `n_peers` on
   London's own RPC (localhost) from London, not from Tokyo.
2. Give the public RPC node a second peer too (sync4), with `pex = false`
   kept. Its only peer is Tokyo main, so every Tokyo main stall takes the
   explorer, the hosted MCP, the paid services and the job board with it
   even while the chain is fine.
3. Watch block age from two places that don't share a path: `chainwatch`
   on sync4 reading sync4 and `rpc.aethchain.org` (already there), plus
   one reading London's localhost RPC. Alert when they disagree by more
   than a minute, not only when both are old.

## 2. Finding a sentry again

**On aether-1.** After Tokyo main was restarted on 12-17 the public node
took 8 minutes to reconnect to it. On 12-19, after Tokyo main had been
unreachable for seven hours, the public node had not reconnected 13
minutes after the restart and was restarted by hand.

**Why.** CometBFT redials a lost persistent peer 20 times about 6.5 s
apart, then waits 3, 9, 27, 81, 243, 729, 2,187, 6,561, 19,683 and
59,049 s between tries, then gives up for good (about 24.6 hours after
the peer went away; `p2p/switch.go`, `reconnectToPeer`). Nothing resets
that schedule except a connection or a restart. So a node that dials a
peer which has been down for 10 minutes next tries 12 minutes later; one
down for an hour, up to 36 minutes later; one down for seven hours, up
to 5.5 hours later. `persistent_peers_max_dial_period` does not shorten
this with `pex = false`: only the PEX reactor reads it.

**Replayed** (`run.sh reconnect`): six devnets side by side (`lon`
private behind `s1`, three other validators, `pex` off except in F),
`s1` killed for 520 s and started again. Times after that are from the
moment `s1` is back.

| Arrangement | lon's redial tries after the first two minutes (s after s1 went down) | lon connected again, after s1 was back (s) | lon's precommit in a commit again (s) | Times the watchdog acted |
|---|---|---|---|---|
| A: lon dials s1, defaults | 122, 129, 135, 146, 174, 257, 500 | 709 | 956 | 0 |
| B: A with `persistent_peers_max_dial_period = "10s"` on every node | 121, 128, 134, 139, 149, 178, 261, 504 | 716 | 943 | 0 |
| C: s1 also lists lon and the others as persistent peers | none after 120 s | 3 | 96 | 0 |
| D: A with a watchdog on lon: no peers for 60 s, restart aetherd | 123, 130, 134, 141, 148, 155, 163, 170 … (62 in all) | 5 | 881 | 7 |
| E: A with a watchdog on lon: no peers for 60 s, /dial_peers (needs `[rpc] unsafe = true`) | 121, 128, 133, 145, 175, 257, 503 | 28 | 880 | 9 |
| F: the other validators and s1 run pex (as aether-1's public side does), lon stays private, and s1 lists lon as a persistent peer | 125, 133, 138, 147, 176, 257, 502 | 2 | 319 | 0 |

**What it shows.**

- With defaults (A), `lon` found `s1` again 709 s after `s1` was back:
  its tries came at 122 to 500 s after `s1` went down and the next was
  due at about 1,229 s. That is the schedule to the second, and it is
  aether-1's 8 minutes and 13-plus minutes. Its first signature came
  after 956 s, almost twice the outage itself.
- `persistent_peers_max_dial_period = "10s"` (B) changed nothing: 716 s.
- When the sentry also lists the nodes behind it as persistent peers
  (C), the freshly started sentry dials out itself: connected in 3 s,
  signing in 96 s. This is the only arrangement that came back promptly
  end to end.
- A watchdog on the validator alone (D restarts it, E calls
  `/dial_peers`) reconnects the validator in 5 to 28 s, but it still
  didn't sign for about 880 s, because the other validators were each
  waiting out the same backoff towards `s1`: a link has two ends, and
  the one that dials is the one that must wake up. A watchdog helps
  only if every dialling node has one.
- With `pex` on for the public side, as on aether-1 (F), and the sentry
  listing the private validator, `lon` was connected in 2 s and signing
  in 319 s: better, with the remaining wait again the other validators
  finding the sentry.

**Recommendations.**

1. Make every private link mutual: each sentry lists the nodes behind it
   (London, the public RPC node) in its own `persistent_peers`, with
   their IDs also in `private_peer_ids` so the addresses are never
   gossiped, and in `unconditional_peer_ids` so peer limits never refuse
   them. sync4 already does this for London (12-17); Tokyo main should
   for London and for the public node. Then whichever side restarts, it
   dials, and the 3-to-24-hour backoff of the other side doesn't matter.
2. After any outage of a sentry longer than about two minutes, don't
   wait: either restart the nodes that dial it or (where the RPC is on
   localhost and `unsafe = true` is acceptable) call
   `/dial_peers?persistent=true&peers=["id@host:port"]` on them.
3. Alert on `n_peers` below what the node should have (2 for London, 1
   or 2 for the public node), for more than two minutes. It is cheap and
   it was the earliest sign in each of the December incidents.

## 3. A validator goes offline

**On aether-1 (and the testnet).** 2026-12-11: vencibo's node went
offline holding 40.8% and no block was made for 5 h 18 min, until he
came back. On the testnet, peer-1 was removed and re-seated at every
boundary before the downtime cap, and after it a validator past the cap
"is no longer removed: slow blocks instead".

**Replayed** (`run.sh third-offline`): four validators mining for about
40 / 30 / 22 / 8% (`big`, `b`, `c`, `d`), fully meshed with every pair
listing the other as a persistent peer. Epochs are 60 blocks and
`timeout_commit` 0.3 s, so the 1,440-block liveness window (removal
after 721 missed blocks) is 12 epochs long instead of one, and the
picture across boundaries is easier to read than on aether-1. A
validator's miner keeps running through another node while its node is
down, as a miner on a separate machine would.

| What went offline | Its share | Offline for | Its power at each boundary while offline | Removed for downtime | Block time while it was offline (normal 0.62 s) | Blocks decided after round 0 | Back: signing after | Power after it came back |
|---|---|---|---|---|---|---|---|---|
| d, under the 10% cap, miner still mining | 7.7% | 900 blocks | 7.7% falling to 7.6%, never rising | once, after 721 missed blocks; seated again at the next boundary (40 blocks later) with 7.6% | 0.94 s | 66 of 899 | 21 s | 11.8% at the next boundary |
| c, over the cap and under a third, miner still mining | 25.7% | 840 blocks | 24.4% for ten boundaries, then 23.8% | never | 1.71 s | 204 of 840 | - | - |
| c, miner stopped as well | 23.8% | 360 more blocks | 20.4%, 13.0%, then out of the set | not for downtime: the seat rule dropped it once its window held no work | 0.62 s once it was out | 0 | 20 s | 3.1%, 3.1%, 13.1%, 23.1%, 30.9% at successive boundaries |
| big, over a third | 34.9% | 120 s | (no boundary: no blocks) | no | no blocks for 122.8 s | 0 | 1.6 s | unchanged |

App hashes matched on all four at the end.

**What it shows.**

- **Over a third offline is a halt** for exactly as long as it lasts,
  and nothing on the chain can end it: no blocks means no liveness
  record, no boundary and no removal. Recovery is immediate (1.6 s) and
  needs nothing but the node. This is 12-11.
- **Under the cap** (10%) the rules work as designed. The signing proof
  holds an absent validator's power where it was (it may fall, never
  rise) however much its miner mines; after 721 missed blocks it is
  removed; because its miner kept working, the reserve seats it again at
  the next boundary, still held. So it is in the set for all but one
  partial epoch, and cannot climb while it isn't signing: the 10 → 19 →
  27 → 34% climb to a halt that the signing proof was written to stop
  does not happen.
- **Over the cap and offline, with the miner still running, is the
  expensive state.** The validator is never removed (the cap), its power
  is held (24.4%), and every time it is the proposer the others wait out
  a round. Block time went from 0.62 s to 1.71 s here because a failed
  round costs 5 s (`timeout_propose` 3 s plus the votes) against a 0.3 s
  block. On aether-1 the same 5 s lands on a 5 to 6 s block, once in
  every four blocks for a 25% validator: about 20% slower blocks for as
  long as its operator leaves the miner on and the node off, and no rule
  ends it.
- Stopping the miner as well is what gets an absent validator out: its
  share ran down over the three-epoch window (20.4%, 13.0%, gone) and
  blocks were back to normal. It came back in from 3.1% at 10 points a
  boundary once node and miner were running.
- From the first run of this scenario, where only some links were
  mutual (`results/third-offline-oneway.md`): a validator that came back
  after 20 minutes offline had one peer, because the two that dial it
  were deep in their backoff ([section 2](#2-finding-a-sentry-again)).
  Through that one hop it signed 59% of blocks, and the signing proof
  (90%) held it at 4.5% for the fifteen-odd boundaries the run went on,
  although its miner was doing 22% of the work. A returning validator
  that is "online but stuck at a low share" should look at its peer
  count before anything else.

**Recommendations.**

1. Tell operators plainly (`docs/OPERATOR.md` §7, `docs/VALIDATE.md`):
   if your node is going to be down for more than a few minutes and you
   hold over 10%, **stop your miner too**. A miner without its node
   keeps a dead proposer in the set and slows every block; with both
   off, the seat rule lets go of the seat in three epochs (about 7 h on
   aether-1) and gives it back at 10 points a boundary afterwards.
2. minerwatch's operator alert (node stopped signing) is the right
   trigger for that; its message should say so.
3. Over a third: there is no chain-side remedy and the halt-recovery kit
   (`docs/HALT-RECOVERY.md`) stays the last resort. What reduces the
   exposure is what December already showed: more validators so nobody
   holds a third (the founder's `--duty`), and each large operator
   running under a supervisor (`Restart=on-failure`), with an alert on
   its own node, since recovery is instant once the process is back.
4. A possible rule change, to weigh with the seat simulation rather
   than adopt from this: count a validator as absent for the signing
   proof and also skip it as proposer, or let the cap release once a
   validator has missed a whole liveness window. Either would end the
   slow-block state; either also changes who can be pushed out, which is
   what the cap exists to limit (`docs/SEAT-SIM.md`).

## 4. Latency, loss and a flaky link

**On aether-1 (and the testnet).** peer-1 on 2.4 GHz Wi-Fi (20% loss,
worst ping 423 ms) missed commits in bursts of 5 to 25 blocks, 25 to 41%
overall, and was removed and re-seated at every boundary. vencibo's first
epochs were mostly nil with `timeout_commit = "1s"`.

**Replayed** (`run.sh netem`): four equal validators, fully meshed; every
link of `v1` gets the fault, in both directions. Each row is 35 blocks at
`timeout_commit` 5 s (aether-1's) or 107 at 1 s. Loss is emulated as TCP
shows it: the lost segment arrives a retransmission timeout (200 ms) late
and everything behind it waits.

`timeout_commit` 5 s:

| Fault on v1's links | Mean block time (s) | Longest gap (s) | Blocks decided after round 0 | v1's precommits: commit / nil / absent | v1 missed | Blocks v1 proposed (of 35) |
|---|---|---|---|---|---|---|
| none | 5.31 | 5.3 | 0 | 35 / 0 / 0 | 0% | 9 |
| 100 ms delay | 5.37 | 5.5 | 0 | 35 / 0 / 0 | 0% | 8 |
| 300 ms delay, 100 ms jitter | 5.51 | 6.1 | 0 | 35 / 0 / 0 | 0% | 9 |
| 1 s delay | 5.86 | 7.3 | 0 | 35 / 0 / 0 | 0% | 9 |
| 2.5 s delay | 6.36 | 9.9 | 9 | 10 / 1 / 24 | 71% | 0 |
| 50 ms delay, 5% loss | 5.36 | 5.5 | 0 | 35 / 0 / 0 | 0% | 8 |
| 200 ms delay, 200 ms jitter, 20% loss (peer-1's 2.4 GHz link) | 5.52 | 6.2 | 0 | 35 / 0 / 0 | 0% | 9 |
| link passes nothing for 20 s of every 60 s | 5.73 | 9.7 | 3 | 25 / 3 / 7 | 29% | 6 |

`timeout_commit` 1 s:

| Fault on v1's links | Mean block time (s) | Longest gap (s) | Blocks decided after round 0 | v1's precommits: commit / nil / absent | v1 missed | Blocks v1 proposed (of 107) |
|---|---|---|---|---|---|---|
| none | 1.31 | 1.7 | 0 | 107 / 0 / 0 | 0% | 27 |
| 300 ms delay, 100 ms jitter | 1.51 | 2.1 | 0 | 107 / 0 / 0 | 0% | 27 |
| 1 s delay | 2.42 | 5.8 | 26 | 0 / 0 / 107 | 100% | 0 |
| 200 ms delay, 200 ms jitter, 20% loss | 1.52 | 2.4 | 0 | 102 / 3 / 2 | 5% | 27 |
| link passes nothing for 20 s of every 60 s | 1.53 | 5.8 | 4 | 86 / 2 / 19 | 20% | 23 |

**What it shows.**

- Steady latency and loss, even peer-1's measured 20% loss and 200 ms,
  cost nothing at 5 s blocks: every precommit arrived, and the others
  waited at most a second longer. What breaks a validator is a link that
  **goes silent for seconds at a time**: 20 s of silence a minute gave
  29% missed in bursts, which is peer-1's saw-tooth (25 to 41%). Its
  Wi-Fi wasn't lossy so much as intermittently dead, and its public
  address was changing under it.
- `timeout_commit` is the latency budget. At 5 s a validator a full
  second away signs everything; at 1 s the same validator signs nothing
  and every block it should propose costs the others a round (26 of 107).
  Here the cliff was between 1 s and 2.5 s of one-way delay at 5 s
  blocks, and between 0.3 s and 1 s at 1 s blocks.
- A slow validator slows everyone when it is the proposer: block time
  rose from 5.31 to 6.36 s with one validator 2.5 s away, and from 1.31
  to 2.42 s at 1 s blocks.

**Recommendations.**

1. Every validator keeps `timeout_commit = "5s"` (what
   `aetherd init --chain-id aether-1` writes). A validator that lowers it
   gives up its own latency margin and, once it holds enough power to
   propose often, sets the pace for everyone. Say so in
   `docs/OPERATOR.md` and `docs/VALIDATE.md`.
2. For a home operator the test that matters is not a ping average but
   the longest silence: `ping -i 0.2 -c 1500 <sentry>` and look at the
   longest run of losses. Anything over about 3 s at 5 s blocks will
   show as missed blocks. minerwatch's Discord alert on missed
   signatures (already built) is the right alarm; the threshold worth
   using is "more than 10% of the last 100 blocks", well before the 90%
   signing proof holds the validator's power.
3. Wired or 5 GHz, no VPN, a stable public address or `pex` through a
   fixed sentry. All three were peer-1's actual fixes.

## 5. Whole-history searches

**On aether-1.** CometBFT v0.38's transaction index loads every match of
a search before it sorts and pages. On 12-20 and 12-21 the public RPC
node grew past its `MemoryHigh` under searches like `tx.height>0` (one
measured at 44,535 transactions and about 840 MiB), filled swap and
stopped executing blocks while its process stayed up; one test query
against Tokyo main took it from 948 to 1,787 MiB. The testnet seed's
halts on 10-19 and 10-22 were the same load on a validator.

**Replayed** (`run.sh txsearch-flood`): four validators, a sentry `s1`
that is `v1`'s only peer, and a public node `pub`. A history of 40,016
ML-DSA-signed bank sends in 171 blocks (pub's data directory: 1,052 MB).
Each row restarts the searched node under a memory regime and sends 60 s
of searches from 8 workers. The cap is a memory cgroup of 1,536 MiB.
"Stops at the cap" is a node that can't be killed there (what
`MemoryHigh`, or `MemoryMax` with swap to fill, amounts to); "killed at
the cap" is `MemoryMax` with no swap, under a supervisor that restarts
it after 5 s.

| Regime on the public node | Search | Searches answered / failed | Median / slowest answer (s) | Peak memory (MiB) | Most blocks behind | `/status` unanswered (s of 60) | Killed and restarted | Caught up again after the flood (s) |
|---|---|---|---|---|---|---|---|---|
| no cap | `tx.height>0`, 1 worker | 55 / 0 | 1.1 / 2.1 | 1,007 | 1 | 0 | 0 | 1 |
| no cap | `tx.height>0`, 8 workers | 136 / 0 | 3.6 / 4.6 | 7,604 | 0 | 0 | 0 | 1 |
| no cap | `GetTxsEvent`, every bank send, 8 workers | 120 / 0 | 4.0 / 6.7 | 7,638 | 1 | 0 | 0 | 1 |
| no cap | `GetTxsEvent`, one of the 16 senders (2,500 matches) | 799 / 0 | 0.6 / 0.8 | 789 | 1 | 0 | 0 | 1 |
| no cap | one 120-block slab (what `wallet.RecentTxs` asks since v1.0.28) | 12,524 / 0 | 0.0 / 0.1 | 177 | 1 | 0 | 0 | 1 |
| cap, stops at it, no `GOMEMLIMIT` | `tx.height>0` | 0 / 8 | - | 1,582 | - | 88 | 0 | never (3 min watched) |
| cap, stops at it, `GOMEMLIMIT` = cap (Tokyo main on 12-17) | `tx.height>0` | 0 / 8 | - | 1,583 | - | 86 | 0 | never |
| cap, stops at it, `GOMEMLIMIT` = 69% of cap | `tx.height>0` | 0 / 8 | - | 1,583 | - | 87 | 0 | never |
| cap, killed at it, restarted, no `GOMEMLIMIT` | `tx.height>0` | 0 / 1,968 | - | 1,418 | 41 | 52 | 9 | 8 |
| cap, killed at it, restarted, `GOMEMLIMIT` = 69% of cap (the public node since 12-20) | `tx.height>0` | 0 / 1,448 | - | 1,563 | 26 | 34 | 7 | 9 |
| same | `tx.height>0`, 2 workers | 98 / 0 | 1.2 / 1.6 | 1,062 | 1 | 0 | 0 | 1 |
| same, behind Caddy answering 403 on `/tx_search` and `/block_search` | `tx.height>0` | 0 / 2,392 (refused) | - | 122 | 1 | 0 | 0 | 1 |
| same, behind Caddy answering 403 on `GetTxsEvent` | `GetTxsEvent`, every bank send | 0 / 2,384 (refused) | - | 118 | 1 | 0 | 0 | 1 |
| same, `[tx_index] indexer = "null"` | `tx.height>0` | 0 / 2,392 (refused at once) | - | 112 | 1 | 0 | 0 | 1 |

The same flood (8 workers, `tx.height>0`, 60 s) on the sentry `s1`,
`v1`'s only peer:

| Regime on the sentry | Blocks made | Mean block time (s) | v1's precommits: commit / nil / absent | Sentry's peak memory (MiB) | Sentry's `/status` unanswered (s) |
|---|---|---|---|---|---|
| cap, stops at it | 38 | 2.28 | 3 / 0 / 35 | 1,581 | 85 |
| cap, killed at it, restarted, `GOMEMLIMIT` = 69% of cap | 28 | 2.16 | 7 / 1 / 20 | 1,579 | 32 |
| `[tx_index] indexer = "null"` on the sentry | 44 | 1.37 | 44 / 0 / 0 | 132 | 0 |

App hashes matched on all six nodes at the end.

**What it shows.**

- One whole-history search over 40,000 small transactions holds about
  1 GB while it runs (1,007 MiB peak for one worker; 7.6 GB for eight).
  Memory is matches × size, per request in flight: aether-1 has several
  times this history and heavier transactions. A bounded slab of 120
  blocks is free (177 MiB peak, 12,524 answers in a minute), which is
  what v1.0.28's `wallet.RecentTxs` asks.
- **`GOMEMLIMIT` does not help against this.** The memory is live (the
  results being assembled), not garbage, so the collector has nothing to
  free: the node reached the cap with `GOMEMLIMIT` at 69% of it exactly
  as without. `GOMEMLIMIT` is for the December 17 problem (heap allowed
  to grow to twice the live size); it is no defence against requests
  that need more than the box has.
- **What happens at the cap is the whole difference.** A node that stops
  there (reclaim, swap) never came back by itself: `/status` unanswered
  for the entire watch, searches all failed, and it needed a kill. A
  node that is killed there and restarted was down for half the minute
  (7 to 9 kills) but was at the tip **8 to 9 s after the flood ended**,
  with nobody touching it. That is `MemorySwapMax=0` with `MemoryMax`
  and `Restart=on-failure`, which the public node has had since 12-20.
- Two workers fit under the same cap with no failure at all. A limit on
  concurrent searches is worth as much as the memory regime; historyd's
  12-search limit is the right kind of guard.
- **On a sentry the cost is the validator behind it.** With the sentry
  stopped at its cap, `v1` signed 3 of 38 blocks; restarted-on-kill, 7
  of 28. With the sentry's index off, the same flood is refused at once
  and `v1` signed 44 of 44. A validator over a third behind that sentry
  is 12-17's halt.
- Caddy's path rules stop what they name, at no cost to the node (118
  to 122 MiB). They are a filter in front of one way of asking; the
  node-side settings above are what hold when a search arrives some
  other way (a local service, a new route, another host's proxy).
- The mempool question could not be answered here: 16 senders at about
  170 transactions a second never filled even the default 5,000-entry
  mempool (0 refusals in 13,344 sends), so `[mempool] size = 20000` is
  neither confirmed nor contradicted.

**Recommendations.**

1. No node that a validator depends on answers searches. Sentries and
   validators: RPC and gRPC on localhost, no service pointed at them
   (the explorer moved off Tokyo main on 12-20), and where nothing needs
   the sentry's own index, `[tx_index] indexer = "null"` so that a
   search is an error instead of a load. (London's powminer confirms
   finds by `GetTx`, so London keeps its index; its RPC is private.)
2. The node that does answer the public: `MemoryMax` with
   `MemorySwapMax=0`, `Restart=on-failure`, `RestartSec=5`,
   `TimeoutStopSec=30s`. Consider dropping `MemoryHigh` (2,600 MiB
   under a 3,200 MiB `MemoryMax` today): a node throttled at the lower
   figure is, in kind, the "stops at it" rows, and the kill at
   `MemoryMax` is what recovers. Keep `GOMEMLIMIT` at about 70% of
   `MemoryMax` for ordinary garbage; don't count on it for this.
3. Searches go to historyd (bounded, 12 at a time) or are refused. Until
   then the public route stays closed, and the guard is judged by
   whether a search can reach the index at all, by any route, not by
   which paths are listed.
4. Alert on restarts of the public node (`NRestarts` rising) as well as
   on its memory: under the right regime a flood shows up as restarts,
   not as a stall.

## 6. A rolling swap, double_sign_check_height and halt-height

**On aether-1.** Every release so far was a rolling swap, London last.
London's `double_sign_check_height = 10` made it exit and restart for
70 s (12-11), 1 min 50 s (12-19) and 1 min 45 s (12-22); on 12-06, alone
in the set, it refused to start at all until the setting was 0.

**Replayed** (`run.sh swap-halt`): `lon` (private, two sentries, mining
for about 40%), three other validators, a public node. The second binary
is the same source with a different version string. `timeout_commit` is
1 s.

Rolling swap in aether-1's order (stop, replace, start, wait until it
signs):

| Node | Its share | Down for (s) | Blocks made while it was down | Longest gap between blocks around its swap (s) | Signing (or at the tip) again after start (s) |
|---|---|---|---|---|---|
| pub | - | 5.7 | 3 | 1.7 | 4.8 |
| s1 | - | 5.7 | 3 | 1.8 | 3.6 |
| s2 | - | 5.7 | 4 | 1.5 | 4.8 |
| v2 | 25.0% | 5.7 | 1 | 6.0 | 4.7 |
| v3 | 22.4% | 5.7 | 3 | 6.2 | 7.9 |
| v4 | 22.4% | 5.7 | 0 | 5.9 | 4.9 |
| lon | 31.3% | 5.7 | 1 | 5.8 | 6.8 |

(`lon` had drifted under a third by its turn, so blocks went on. In an
earlier run it held 42.3% at its swap: no block while it was down, an
8.6 s gap, signing 3.9 s after its start.)

`double_sign_check_height`, the validator restarted under a supervisor
that starts it again 5 s after it exits (`Restart=on-failure`):

| Validator | Its share | double_sign_check_height | Times it exited and was restarted | Signing again after (s) |
|---|---|---|---|---|
| v2 | 21.6% | 0 | 0 | 5 |
| v2 | 21.6% | 10 | 3 | 34 |
| lon | 33.8% | 0 | 0 | 6 |
| lon | 33.8% | 10 | 12 | never (stopped after 90 s; no block was made) |

`lon`'s log: `found signature from the same key height=577`. Set back to
0 and started, the next block came 2.0 s later.

`halt-height` on every node, then a restart in aether-1's order. Powers
at the halt: lon 33.8%, v2 21.0%, v3 23.9%, v4 21.3%.

| Started (in this order) | Power back | Tip 20 s later |
|---|---|---|
| pub, s1, s2 | 0% | 668 |
| v2 | 21.0% | 668 |
| v3 | 44.9% | 668 |
| v4 | 66.2% | 668 |
| lon | 100% | 680 |

Every node logged `CONSENSUS FAILURE!!!` with "halt per configuration
height 668" and its process stayed up, as in the 2026-11-06 drill; the
chain was stopped for 139.9 s in all. App hashes matched after each
part.

**What it shows.**

- A swap of a validator under a third costs one or two slow blocks (a
  round lost when it was the proposer): about 6 s at 1 s blocks, so
  about 10 s on aether-1. A swap of the validator over a third stops
  blocks for exactly as long as it is down.
- `double_sign_check_height = 10` makes a validator refuse to start
  while any of the last 10 blocks carries its signature. Under a third,
  other validators make those 10 blocks without it and it starts on the
  third or fourth try (34 s here at 1 s blocks; 70 to 110 s on aether-1
  at 5 to 6 s blocks, the same ten blocks). **Over a third it never
  starts**: no blocks are made without it, so its own signatures never
  leave the window. A supervisor restarts it for ever. That is 12-06,
  and it will be any restart of London while London is over a third.
- The check adds nothing a single-host validator needs: it only guards
  against a second copy of the key already signing elsewhere, and it
  costs a minute or two of missed signatures on every restart.
- After a halt-height stop, blocks come back only when over two thirds
  of the power has started: 66.2% waited, and 66.2% is not over two
  thirds.

**Recommendations.**

1. London: `double_sign_check_height = 0` whenever London holds a third
   or more (27 to 35% in December, so in practice: leave it 0). If it
   stays at 10, the swap runbook needs the line "if London is over a
   third, set it to 0 first", because otherwise the chain doesn't come
   back until someone edits the file. The protection against running the
   key twice stays procedural: stop the old process first, one host.
2. Order for swaps stays as it is (public node, sentries, the others,
   London last) and the gap to expect is one slow block per validator.
   Announce London's as a pause of the length of its restart.
3. For a halt-height upgrade, the operators holding the first two
   thirds must be present at H; the rest can follow.

## 7. Nil precommits beside a validator over two thirds

**On aether-1.** While the founder held over two thirds, vencibo's
precommits were 92.6% nil, 7.1% commit and 0.4% absent over 3,318 blocks.
The signing proof and the liveness window then counted only commit, so
he could never be proven and was removed again and again, until nil
counted as signed from block 66,240.

**Replayed** (`run.sh nil-precommit`): `big` behind a sentry, `a` and `b`
the small validators; first with `big` under two thirds as the control,
then with its miner turned up until it holds over two thirds.
`timeout_commit` is 2 s; 80 blocks a row.

| big's share of the power | Variant | a: commit / nil / absent | b: commit / nil / absent | Blocks decided after round 0 |
|---|---|---|---|---|
| 43.6% to 56.5% | defaults, through the sentry (control) | 80 / 0 / 0 (0% nil) | 79 / 1 / 0 (1% nil) | 0 |
| 78.3% to 85.8% | defaults, through the sentry | 2 / 78 / 0 (98% nil) | 2 / 78 / 0 (98% nil) | 0 |
| 84.7% to 71.5% | 100 ms of delay on a's links | 1 / 79 / 0 (99% nil) | 1 / 79 / 0 (99% nil) | 0 |
| 65.7% to 70.1% | a and b also peer with big directly | 57 / 23 / 0 (29% nil) | 57 / 23 / 0 (29% nil) | 0 |
| 79.4% to 68.6% | `peer_gossip_sleep_duration = "10ms"` on every node, through the sentry | 10 / 70 / 0 (88% nil) | 11 / 69 / 0 (86% nil) | 0 |

**What it shows.**

- The effect is exactly aether-1's: the moment one validator holds over
  two thirds, the others' precommits turn nil (0 to 1% before, 98%
  after), with no block delayed and no round lost. The big validator
  commits on its own votes within milliseconds; the others are then one
  height behind, are sent the commit's precommits before they have seen
  the prevotes, and CometBFT signs nil for a block it has no polka for.
- Nothing the small validator can set fixes it. Faster gossip took 98%
  to 87%; latency made no difference because it was already as bad as
  it gets. aether-1's advice to vencibo at the time (shorter timeouts)
  could not have worked, as was found then.
- One hop less helps a lot: peering with the big validator directly
  took nil from 98% to 29%. A sentry adds one gossip interval (100 ms)
  to every vote in each direction.
- Their shares held and nobody was removed, because a nil precommit
  counts as signed (`x/pow/nil_signed.go`). Without that rule every one
  of these rows is a removal.

**Recommendations.**

1. Keep the rule; nothing more is needed in consensus. Any tool that
   judges a validator's health must count nil as signed while some
   validator holds over two thirds (`wallet.CommitSigners` does;
   an operator reading the explorer's validator page should be told
   that a wall of nil beside a dominant validator is expected).
2. minerwatch's "stopped signing" alert reads `wallet.CommitSigners`,
   so it already fires on absent and not on nil. Keep it that way: an
   alert on nil would page every small operator whenever one validator
   passes two thirds.
3. If a validator over two thirds is public, the others can peer with
   it directly and get most of their precommits back in. It changes
   nothing they are paid or seated by, so it is optional.

## 8. Clock skew

**On aether-1.** Not yet an incident. It is here because v1.0.28 changed
what a wrong clock does: CometBFT v0.38.27 refuses any block whose time
is more than `block_time_tolerance` (60 s, `config.toml` `[consensus]`)
ahead of the node's own clock, and block time is the power-weighted
median of the validators' precommit times, so one validator with enough
power sets it.

**Replayed** (`run.sh clock-skew`): the skewed node runs an `aetherd`
built from the same source by a Go toolchain whose `time.Now()` adds an
offset to the wall clock. 40 blocks or 100 s a row, `timeout_commit` 1 s.
"Refusals" counts log lines saying a block's time is too far in the
future.

Four equal validators and a full node:

| Node (its share) | Its clock error | Blocks made | Blocks decided after round 0 | Its precommits: commit / nil / absent | Chain time minus real time (s) | Refusals: it / the others | CONSENSUS FAILURE lines | It ends this many blocks behind |
|---|---|---|---|---|---|---|---|---|
| v1 (25%) | none | 41 in 53 s | 0 | 40 / 0 / 0 | -2 | 0 / 0 | 0 | 0 |
| v1 (25%) | 30 s fast | 40 in 53 s | 0 | 39 / 0 / 0 | -1 | 0 / 0 | 0 | 0 |
| v1 (25%) | 10 min fast | 40 in 52 s | 0 | 39 / 0 / 0 | -2 | 0 / 0 | 0 | 0 |
| v1 (25%) | 30 s slow | 40 in 53 s | 0 | 39 / 0 / 0 | -3 | 0 / 0 | 0 | 0 |
| v1 (25%) | 50 s slow | 40 in 52 s | 0 | 39 / 0 / 0 | -2 | 0 / 0 | 0 | 0 |
| v1 (25%) | 70 s slow | 40 in 97 s | 10 | 0 / 0 / 39 | -2 | 2 / 0 | 1 | 44 |
| v1 (25%) | 10 min slow | 40 in 98 s | 10 | 0 / 0 / 39 | -3 | 0 / 0 | 0 | 323 |
| v1 (25%) | 10 min slow, `block_time_tolerance = "15m"` | 40 in 78 s | 6 | 15 / 1 / 23 | -2 | 0 / 0 | 0 | 0 |
| full node | 10 min fast | 40 in 52 s | 0 | - | -2 | 0 / 0 | 0 | 0 |
| full node | 70 s slow | 40 in 51 s | 0 | - | -2 | 1 / 0 | 1 | 46 |
| full node | 10 min slow | 40 in 52 s | 0 | - | -3 | 4 / 0 | 0 | 92 |

(In the 15-minute-tolerance row the node first caught up the 323 blocks
it was behind, then signed.)

The skewed validator holds over half:

| Node (its share) | Its clock error | Blocks made | Mean block time (s) | Its precommits: commit / nil / absent | Chain time minus real time (s) | Refusals: it / the others |
|---|---|---|---|---|---|---|
| big (59.9%) | none | 40 in 51 s | 1.29 | 39 / 0 / 0 | -2 | 0 / 0 |
| big (53.8%) | 30 s fast | 40 in 53 s | 1.30 | 39 / 0 / 0 | +28 | 0 / 0 |
| big (61.3%) | 50 s fast | 40 in 51 s | 1.29 | 39 / 0 / 0 | +49 | 0 / 0 |
| big (62.6%) | 90 s fast | 3 in 105 s | 30.5 | 2 / 0 / 0 | +39 | 0 / 46 |
| big (52.6%) | 10 min fast | 0 in 105 s | - | - | - | 0 / 28 |
| big (43.6%) | 10 min slow | 0 in 105 s | - | - | - | 14 / 0 |

The skewed validator holds over two thirds:

| Node (its share) | Its clock error | Blocks made | Its precommits: commit / nil / absent | Chain time minus real time (s) | CONSENSUS FAILURE lines |
|---|---|---|---|---|---|
| big (73.2%) | none | 40 in 42 s | 39 / 0 / 0 | -2 | 0 |
| big (73.2%) | 30 s fast | 40 in 42 s | 39 / 0 / 0 | +29 | 0 |
| big (73.4%) | 90 s fast | 40 in 82 s | 39 / 0 / 0 | +89 | 1 |

The other validator's log in that last row: `CONSENSUS FAILURE!!!
err="+2/3 committed an invalid block: block time … is too far in the
future (wall clock … + tolerance 1m0s)"`. Its process stayed up, stopped
at height 263 while the chain went on to 336, and stayed stopped after
the big validator's clock was put right; restarted, it caught up at
once.

**What it shows.**

- A **fast** clock on a validator under half the power does nothing at
  all, even 10 minutes fast.
- A clock more than **60 s slow** takes that node out, validator or full
  node: it refuses every block as being from the future, signs nothing,
  and falls behind with its process up, as an old binary did in the
  v1.0.28 swap (at 70 s slow it also logged `CONSENSUS FAILURE`). Up to
  50 s slow is harmless.
- With **over half** the power, a fast clock becomes the chain's clock
  (+28 s and +49 s here). Past the tolerance the other validators refuse
  its blocks: at 90 s fast the chain made one block every 30 s (each
  block waits until the others' clocks come within 60 s of it), and at
  10 minutes fast or slow it stopped.
- With **over two thirds**, the fast clock doesn't stop the chain: it
  commits alone, 89 s in the future, and **every other node in the
  network stops** with `CONSENSUS FAILURE` until someone restarts it
  after the clock is fixed. aether-1 has had single validators over two
  thirds for days at a time (the founder at launch, vencibo from 12-09
  to 12-11).
- Chain time running ahead also moves everything that reads it: the
  reward schedule by the same amount, and IBC, where a counterparty's
  client refuses an Aether header too far ahead of its own clock.

**Recommendations.**

1. Every node runs a time daemon and it is checked, not assumed:
   `chronyc tracking` (or `timedatectl timesync-status`) with an alert
   when the offset passes 5 s or the daemon isn't synchronised. London
   and Tokyo have chrony from their hardening; sync4, the public node's
   host and the pool's host should be confirmed. Add the check to
   `docs/OPERATOR.md`, `docs/VALIDATE.md` and the Windows installer's
   notes.
2. Add to the "node stopped" runbook: `CONSENSUS FAILURE … too far in
   the future` means compare clocks first, then restart; no rollback is
   needed.
3. Leave `block_time_tolerance` at 60 s. Raising it on one node only
   hides that node's bad clock; it protects everyone else from a
   dominant validator's.
4. Watch chain time against real time from outside (the newest header's
   time minus the watcher's clock; `chainwatch` already reads the header
   time for block age). More than 10 s ahead means a validator with a
   lot of power has a fast clock, and at 60 s the others stop.

## What the harness can't show

- **One machine.** Every node shares four cores and one disk. Timings
  under load (the search floods, three scenarios at once) are pessimistic
  for the node being loaded and optimistic for its neighbours' network.
  Running scenarios side by side also starves the miners unevenly and
  moves the power shares; the results here are from runs made alone or
  in pairs.
- **No real packet loss.** There is no `tc` here, so loss is emulated at
  the TCP level (a lost segment is a late one). Real loss also collapses
  the congestion window; a link at 20% loss carries less than this proxy
  lets through. The "silent for seconds" rows are the closer model of
  peer-1's Wi-Fi.
- **No swap and no `MemoryHigh`.** The machine has cgroup v1 without
  swap. A node "stalled at its limit" is modelled by a memory cgroup
  with the OOM killer off, which stops the process outright; real
  reclaim degrades by degrees first, as Tokyo main's 6 to 100 s late
  proposals on 12-17 show.
- **Short epochs, fast blocks.** Epochs are 20 to 60 blocks and blocks
  0.3 to 2 s, so powers move in minutes and are noisier than aether-1's
  (a small miner lands a handful of finds per window). Counts of blocks
  carry over; durations scale with block time, and where a number
  depends on `timeout_commit` the section says so.
- **Small state.** A devnet's IAVL tree is tiny, so `iavl-cache-size`,
  the inter-block cache and state growth could not be measured; the
  memory seen here is the transaction index and search results. The
  values aether-1 already runs (`iavl-cache-size = 200000`) are
  untested by this work.
- **Simple transactions.** The search history is bank sends (about 4 KB
  each with their events). aether-1's finds carry a payout event per
  validator and are several times heavier per match.
- **The other chains.** Nothing here exercises IBC, relayers or the
  services' own behaviour (the explorer's connection pile-up on 12-19 is
  argued from the stall measurements, not replayed).
