# Halt recovery: restarting a stopped chain without the offline validators

**Prepared, not used.** Built and rehearsed on 2026-12-12 during
aether-1's halt at 134,248, while waiting for vencibo's validator to come
back. Nothing here has been run on aether-1. Using it is Joshua's call,
and it needs every operator of the validators still online.

## When

CometBFT needs validators holding more than two-thirds of the voting
power to make a block. If validators holding over a third go offline the
chain stops, and nothing inside it can help: every rule (downtime
removal, the seat rule) runs in a block, and the validator set for the
next block was fixed before the halt. The chain waits until enough of
them come back.

This kit is for when they won't come back in time. On aether-1 the
deadline is Osmosis's client of Aether, `07-tendermint-3780`: it can be
refreshed only with new Aether blocks and expires at **2026-12-13
20:29:41 UTC (2:29:41 PM CST Sunday)**. After that only an Osmosis
governance proposal can revive it.

## Why not export and restart from a new genesis

That's the usual Cosmos way out, and it doesn't work here: `aetherd` has
no `export` (the app's exporter is nil), and `x/pow`'s `ExportGenesis`
writes only the block reward, the difficulty and the reward-schedule
start. Validator registrations, every miner's seat work, the escrows (the
1,000 AETH bonds) and the key ownership would all be lost.

## What the kit does instead

Two changes, made by **every** node (validators, Tokyo's nodes, sync4,
and the dropped validators' own nodes when they return), with the chain
staying the same chain: same chain ID, same history, heights continuing.

1. **`aetherd rescue-drop-validators`** (`cmd/aetherd/rescue.go`), with
   the node stopped, rewrites CometBFT's stored validator set for the
   next block and the one after without the offline validators, so the
   ones online hold all of it. It checks the node is at the halt height
   (`--expect-height`), refuses an address not in the set or a result
   with no validators, re-picks the proposer, validates the new set, moves
   the consensus WAL aside (its votes are by the old set) and, with
   `--reset-sign-state` on a validator, rewinds the validator's
   last-signed state to the halt height. Without `--yes` it only prints
   what it would do.
2. **A binary carrying the rescue** (`x/pow/rescue.go`, `rescueSpec`
   `"<chain-id>:<halt height + 1>:<consensus address>[,...]"`). At that one
   block it drops the same validators from `x/pow`'s active set before
   anything else in EndBlock (no validator update: CometBFT no longer has
   them), and it doesn't punish double-signing evidence from that height.
   Without the first, the next epoch boundary would seat the dropped
   validator again at its old power and the chain would stop again; with
   it, the dropped validator can come back only as a newcomer does, at up
   to 10% a boundary while its node signs.

Why the sign-state rewind and the forgiven evidence: before the halt the
online validators had already prevoted at the next height, for the old
proposer's block. After the restart the proposer is different, and each
validator's signer refuses to vote at the same height and round for a
different block ("conflicting data"). With nobody prevoting, CometBFT
never leaves round 0. Rewinding lets them vote; the old votes still exist
on other nodes, and a pair of them would be evidence of double-signing,
which `x/pow` punishes with a ban and the bond burned. The rescue binary
forgives evidence at exactly that height, and nowhere else.

## Rehearsed (2026-12-12)

`bash scripts/rc/halt-rescue.sh`: an `aether-rc-halt` devnet of three
validators at a third of the power each, plus a full node.

| step | result |
|---|---|
| validator 3 stops | the chain halts at 12 (two-thirds is not more than two-thirds) |
| dry run on node 1 | prints both sets (33.33% each → 50% each) and the validators hash change; writes nothing |
| `--expect-height 11` | refused: "this node's last block is 12" |
| nodes 1, 2 (with `--reset-sign-state`) and the full node, then the rescue binary | blocks resume within 14 s; CometBFT's set is the two validators left; x/pow's active set went from 3 to 2, without the dropped one (`halt_rescue_dropped`) |
| node 3 does the same and restarts | it catches up and follows |
| app hash at block 24 | the same on all four nodes |

Found on the way, both fixed in the tool: CometBFT's
`UpdateWithChangeSet` keeps a removed validator as the stored proposer
("proposer not in validator set" at the next start), and without the
sign-state rewind the restarted validators sat in round 0 forever.

Not rehearsed: a remote signer (tmkms keeps its own state file, which
the operator rewinds the same way), and an IBC client across the rescue.
Osmosis's client of Aether should accept a header after the rescue by
non-adjacent verification: the validators left hold 59.2% of the set it
trusts, over its 1/3 trust level. The relayer updates to the tip, never
to the height right after the trusted one.

## On aether-1, if it comes to it

The halt: last block **134,248**; the offline validator is vencibo's,
consensus address `32487CC2…4ACD02` (40.80%); online, 59.20%:
`5EE0AB22` 55.58%, `cryptogemfunds` `B20C2C36` 1.92%, `onenov` `2142358C`
0.88%, the founder `9A78BD5E` 0.82%.

1. **Agree.** Every operator of `5EE0AB22`, `cryptogemfunds`, `onenov`
   and the founder must take part: without all four, the rest still hold
   under two-thirds of the new set. `5EE0AB22` holds 55.58% and its
   operator is unknown; that is the hard part. Decide the time, and tell
   vencibo what is happening.
2. **Release.** A release from main with `rescueSpec` set in source to
   `"aether-1:134249:<vencibo's full consensus address>"`, built
   reproducibly (`scripts/rc/build-aetherd.sh`), sha256s published and
   checked by every operator.
3. **Every node,** one at a time or all at once (the chain is stopped
   anyway): stop `aetherd`; back up `data/` (at least `state.db`,
   `priv_validator_state.json`); then
   ```bash
   aetherd rescue-drop-validators <vencibo's consensus address> --expect-height 134248 --home <home>          # dry run: read it
   aetherd rescue-drop-validators <vencibo's consensus address> --expect-height 134248 --home <home> --yes \
     [--reset-sign-state]    # validators only; with tmkms, rewind its state file to height 134248 instead
   ```
   and start it on the rescue binary. Full nodes skip `--reset-sign-state`.
4. **Check:** blocks past 134,249; `aetherd q pow active-validators`
   without vencibo's miner; a `halt_rescue_dropped` event in block
   134,249's EndBlock; app hashes equal on Tokyo, sync4 and London.
   Then Gitty's relayers refresh `07-tendermint-3780` before its expiry.
5. **Vencibo, when back:** the same two steps on his node (dry run,
   `--yes` without `--reset-sign-state`, the rescue binary), and it
   follows. His miner earns its way back in at the next boundaries.

If vencibo returns first, none of this is needed.

## How the halt at 134,248 ended (2026-12-12)

Vencibo's validator came back and the chain resumed on its own after
5 h 18 min: block 134,249 at about 07:47 UTC (1:47 AM CST), block times
caught up with the clock by 134,264, and all five validators signed
134,262 and 134,263. The kit wasn't used.

After the next two boundaries:

| | after 135,359 | after 136,799 |
|---|---|---|
| 5EE0AB22 | 63.08% | 65.61% (work share 61.2%, so falling from here) |
| vencibo | 31.40% | |
| cryptogemfunds | 3.32% | |
| founder | 1.91% | |
| onenov | 0.29% | |

Vencibo is under a third, so his node alone can no longer stop the
chain; `5EE0AB22`, at 65.6%, can. Gitty restarted `aether-inbound-osmosis`
at 07:48:45 UTC (first cycle relayed at Osmosis 1-77,731,326, no 403);
`aether-outbound-osmosis` refreshed Osmosis's client of Aether
(`07-tendermint-3780`, now expiring 2026-12-14 04:45 UTC), so Sunday's
deadline passed without effect.
