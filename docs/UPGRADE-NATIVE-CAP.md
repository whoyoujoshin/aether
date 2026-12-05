# Upgrade: the native difficulty cap (aether-1)

aether-1's first consensus change after launch. From **H = 20,880**
(`NativeCapRaiseHeight`, `x/pow/native_cap.go`) the native track's
difficulty cap is `1<<62` instead of the stored `max_difficulty`
(100,000,000 at genesis).

## Why

Difficulty is the expected number of hashes per accepted find, and the
native track aims for one find a minute (`target_block_time` 60). A cap
of 100,000,000 holds that only up to about 1.67 MH/s of native hash.
Within a day of launch difficulty passed 40,000,000 (about 670 kH/s).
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

**Abort line: 20,280** (H − 600, about 50 minutes before H). A node not
swapped by then stays on the old binary, and the height moves later in
a new release; an old binary still agrees until difficulty passes
100,000,000 after H.

## After H

- Every node signed and followed 20,870–20,890 with matching app hashes.
- `q pow params` shows `max_difficulty` `4611686018427387904`.
- Once difficulty passes 100,000,000 (whenever native hash passes about
  1.67 MH/s): finds stay about a minute apart, and all nodes agree on
  that block.
