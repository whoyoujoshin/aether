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
The whole set takes about five hours on 4 cores and stays under 3 GB of
disk.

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

