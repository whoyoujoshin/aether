# Upgrade: signing proof for seat power (aether-1)

aether-1's second consensus change after launch. From **H = 12,240**
(`SigningProofHeight`, `x/pow/signing_proof.go`) a validator's share of
the power may rise at a boundary only if it signed at least 90% of the
epoch's blocks (`SigningProofBps`).

## Why

Without it, a miner with most of the native work can halt aether-1 for
good with one transaction, without running a node:

1. It registers a consensus key. At the next boundary it enters at the
   entry limit, about 10%.
2. It never signs, so within the epoch it is removed for downtime: at
   10% it is within the removal cap (10% of the power per epoch).
3. Its miner kept mining, so at the next boundary the downtime reserve
   gives its 10% back, and the 10% step adds more: about 19%. That's
   past the removal cap, so it can no longer be removed.
4. It grows 10 points a boundary (27%, then 34%). Past a third, the
   rest can't make blocks; with no blocks there is no liveness removal
   and no boundary, so the chain never recovers on its own.

On launch day one outside miner had 99.7% of the native work and the
founder's validator was the only one seated, so step 1 was one
transaction away. `x/pow/signing_proof_internal_test.go` replays this
(`TestSigningProof_WithoutItANonSignerHaltsTheChain`).

## The rule

- Each block, the chain counts the block and each signature on the last
  commit, by the signer's miner address, per epoch. It counts
  signatures, not misses: the liveness bitmap treats blocks it never saw
  as signed and is cleared on removal, so a validator that never signed
  would look clean there.
- At a boundary, every validator that held power (including one coming
  back through the downtime reserve) and signed under 90% of the epoch's
  counted blocks is **held**: its share may fall but not rise. What the
  rule would have moved to it stays with the others in proportion to
  their new power, so its share can't creep up as theirs fall.
- New validators still enter through the entry limit (about 10%), which
  can't halt anything, and a non-signer there is removable.
- A validator that runs a node and signs gains power by its work as
  before, 10 points of the total a boundary. Seats still follow work;
  they now also need a node that signs.

What it doesn't change: any validator over a third (the founder's
included) halts the chain by going offline. That is inherent to the
consensus.

## Mixed binaries

Unlike the cap change, this one writes state in every block from H (the
counts), so a binary without it computes a different app hash **at H**.
Every node must run the new binary before H; one that doesn't stops at
H and recovers by switching to the new binary (no rollback needed if it
stopped there).

The epoch containing H counts only its blocks from H on; the 90% is of
the blocks counted, so a validator that signs throughout is unaffected.

## Height

H must be before the earliest boundary at which a non-signer could pass
a third. With no registration yet, that's at least four boundaries after
one happens. 12,240 is mid-epoch (8 × 1,440 + 720), before the 12,959
boundary, the earliest such boundary if a key had been registered before
8,639.

## Steps

Builds run on a workstation, never on a node.

1. **Build** the release tag (it carries H) with
   `scripts/rc/build-aetherd.sh`, linux and windows; compare sha256 with
   the release's `aetherd`.
2. **Swap the non-validators first, one at a time:** Tokyo's RPC node,
   Tokyo's main node, sync4 (backups `.pre-signingproof`). Each follows
   the tip with London's app hash.
3. **Swap London last.** Blocks pause while it restarts. If its start
   needs `double_sign_check_height = 0` again (a lone validator sees its
   own recent signatures), restore 10 afterwards, as for 1.0.1.
4. **Check** each node's running binary by sha256, before H.

**Abort line: 11,940** (H − 300, about 25 minutes before H). If any node
isn't on the new binary by then, H moves later in a new release.

## After H

- Every node followed H−10 to H+10 with matching app hashes.
- At the first boundary after H (12,959): the founder's power is
  unchanged while it is the only validator; any validator that didn't
  sign 90% of 12,240–12,959 kept its share.
