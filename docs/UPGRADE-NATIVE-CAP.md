# Upgrade: the native difficulty cap (aether-1)

aether-1's first consensus change after launch. From **H = 9,000**
(`NativeCapRaiseHeight`, `x/pow/native_cap.go`) the native track's
difficulty cap is `1<<62` instead of the stored `max_difficulty`
(100,000,000 at genesis).

## Why

Difficulty is the expected number of hashes per accepted find, and the
native track aims for one find a minute (`target_block_time` 60). A cap
of 100,000,000 holds that only up to about 1.67 MH/s of native hash.
On launch day difficulty passed 52,700,000 by 9:15 AM CST, and native
hash ran about 1.7 to 2.1 MH/s soon after, almost all of it one outside
miner: the cap was about an hour away.
Past the cap, finds come faster than one a minute, up to one a block
(the chain accepts one native find per block), and each pays a full
reward: at 5-second blocks, issuance up to about twelve times the
schedule.

The cap can't be raised by governance now: the spread lock refuses every
param change until four validators are active and none holds over a
third. So it is a binary change, gated by height.

The AuxPoW track has always been capped at `1<<62`
(`AuxMaxDifficulty`); the native one now matches it.

## What changes

- From H on aether-1 the native retarget clamps to `1<<62`. Below H it
  clamps to the stored 100,000,000, as every node replaying the chain
  computed it.
- Nothing is written to state, and no store is added: no halt at H.
- `q pow params` reports the cap in force (`max_difficulty` reads
  `4611686018427387904` from H).
- Rehearsal chains (`aether-rc-*`) have the new cap from block 1. The
  retired testnet and other devnets never do (`gates.AfterLaunch`, the
  first gate for a change made after launch: on aether-1 it opens at its
  own height, not block 1).

## Mixed binaries

An old binary agrees on every block until the retarget, at or after H,
would take difficulty past 100,000,000: there the old binary clamps and
the new one doesn't, and they split. So every node swaps before H, and
before difficulty nears 100,000,000 after it. A node that never swaps
falls off at that block and recovers with the new binary (no rollback
needed if it stopped there).

## Steps

Builds run on a workstation, never on a node.

1. **Build** the release tag (it carries H) with `scripts/rc/build-aetherd.sh`,
   linux and windows; compare sha256 with the release's `aetherd`.
2. **Swap the non-validators first, one at a time:** Tokyo's RPC node,
   Tokyo's main node, sync4. Each: stop, replace the binary (keep a
   `.pre-nativecap` backup), start, check it follows the tip with the
   same app hash as London.
3. **Swap London last.** It holds all the power, so blocks pause while
   it restarts (seconds); stop it fully before starting the new binary,
   never both.
4. **Check** each node's running binary by sha256, before H.

**Abort line: 8,700** (H − 300, about 25 minutes before H). H is close
because every hour at the cap mints up to about 60 AETH a minute
instead of 5. If London isn't swapped by the abort line, H moves later
in a new release: H must still be ahead of the tip when London starts
the new binary, or blocks it already made with the old cap would be
judged by the new one. Every other node must also swap before H:
with hash over the cap, difficulty passes 100,000,000 within minutes of
H, and an old binary falls off there.

## After H

- Every node followed 8,990–9,010 with matching app hashes.
- `q pow params` shows `max_difficulty` `4611686018427387904`.
- Once difficulty passes 100,000,000 (whenever native hash passes about
  1.67 MH/s): finds stay about a minute apart, and all nodes agree on
  that block.
