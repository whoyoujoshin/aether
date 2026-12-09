# Upgrade: nil precommits count as signed (aether-1)

A consensus change after launch. From **H = 66,240**
(`NilSignedHeight`, `x/pow/nil_signed.go`; chosen 2026-12-08 at tip
50,818, Joshua: "any height that's soon and doable"; the start of epoch
46, about 8:05 PM CST on Tuesday 2026-12-08 at 4.92 s blocks) a nil
precommit in a block's LastCommit counts as the validator having signed
it, for the signing proof and the downtime check. An absent vote still
counts as missed. **Abort line: 65,640.**

## Why

aether-1's second validator (`32487CC2`, from the 44,639 selection) was
voting, but its precommits landed nil: 3,071 of 3,318 blocks (92.6%) nil,
234 commit, 13 absent (Gitty's tally from Tokyo, 2026-12-07). Its share
was held at every boundary by the signing proof (which counted only
commit votes) and the downtime check removed it four times.

The cause is CometBFT v0.38's ordering, not the operator's node:

1. The founder holds 90%, over two-thirds, so its own prevote is a polka
   and its own precommit a commit. It finishes each height in
   milliseconds and moves on, and so does every node that receives its
   precommit (Tokyo included).
2. To a peer one height behind, a node sends only the finished commit's
   precommits, never the prevotes (`consensus/reactor.go`, "Special
   catchup logic"; its vote loop wakes every 100 ms, far longer than the
   window).
3. A node that receives +2/3 precommits without having seen a polka
   calls `enterPrecommit` before `enterCommit` (`consensus/state.go`,
   `addVote`), and with no polka that signs a **nil** precommit.

So while one validator holds more than two-thirds, every other validator
votes nil, even on blocks it proposed. Under the old counting the seat
rule could never move power away from a validator above two-thirds.

## Why it's safe

- A nil precommit is a signed vote for that height: the node is online
  and voting. The signing proof exists to stop a validator that never
  signs (an offline node, pushed past a third by the downtime reserve,
  `TestSigningProof_WithoutItANonSignerHaltsTheChain`); an absent vote
  is still missed, so that protection stands.
- A nil vote in a committed block's LastCommit cost nothing: that commit
  already held more than two-thirds of commit votes without it.
- Once no single validator holds more than two-thirds, the founder needs
  the others' prevotes before it can precommit, the race above can't
  happen, and an honest validator votes commit.
- What it doesn't stop: a validator that votes nil on purpose and grows
  past a third could then halt the chain. So could one that signs
  properly until it crosses a third and then stops; the signing proof
  never protected against that deliberate case.

## What changes after H

- The newcomer is no longer removed for downtime, and its share rises at
  boundaries while its miner keeps the work: 10 points a boundary
  (about 2 h), so past a third about four boundaries after the first one
  under the rule (the end of epoch 46, block 67,679), past half about
  five, past two-thirds about seven. The 50% pool withdraw trigger
  ([OSMOSIS-MAINNET.md](OSMOSIS-MAINNET.md)) applies.
- `wallet.CommitSigners` (minerwatch's `signing_low`) counts nil as
  signed from H, as the chain does (`pow.NilCountsAsSignedAt`).
- Nothing is written to state that wasn't before; a binary without it
  agrees on every block until H and splits at the first nil precommit
  counted at or after H (the first block, in practice).

## Checked

- `x/pow/nil_signed_test.go`: from H on aether-1 a nil voter is credited
  every block and not removed for downtime or held; an absent voter is
  never credited; one block before H, nil is missed and held as before;
  the retired testnet and devnets treat nil as absent; rehearsal chains
  from block 1. It fails with the change removed.
- `x/pow` and `app` suites; `gates.AfterLaunchAt` against `AfterLaunch`.

## Steps

As for every aether-1 consensus change. Builds run on a workstation,
never on a node.

1. **Release.** Joshua tags the merge (`v1.0.6`).
2. **Build** the tag with `scripts/rc/build-aetherd.sh`, linux and
   windows; compare sha256 with the release's `aetherd`.
3. **Swap the non-validators first, one at a time:** Tokyo's RPC node,
   Tokyo's main node, sync4 (backups `.pre-nilsigned`), each followed by
   a check that it follows London's app hash.
4. **London last.** London holds over a third, so blocks pause while it
   restarts (seconds); `double_sign_check_height` stays 0. If the
   Osmosis channel is open by then and `[helicase]` isn't in yet, the
   same restart can add it.
5. **Check** each node's running binary by sha256 before the abort line.

**Every node needs `v1.0.6`, the newcomer's validator included.**
(Corrected 2026-12-08: this line first said the newcomer's node needed
nothing, which was wrong.) An older binary counts a nil vote as missed,
so it writes different signing-proof and liveness state from the first
block after H whose last commit carries a nil vote, and stops there
with an app-hash mismatch. To recover a node that stopped that way: on
the old binary, `aetherd rollback --home <home>` once, then start
`v1.0.6`. Its operator can keep any config settings: nothing in
config.toml changes the nil votes.

**Abort line: 65,640** (H − 600, about 7:15 PM CST on 12-08). If London
isn't swapped by then, move H later in a new release.

## Done so far

- **Release:** `v1.0.6`, tagged by Joshua at `49590ae`, published 13:49 UTC
  on 2026-12-08. `aetherd` linux
  `ddc30f96bb2c493a580ffbb474f738c1167d276b2d057a9bb67399f02e7f4a53`,
  windows `9776d99aa6ade9bad61cf791194b5700226de0fc3d592aa5b08ea862161b8cfe`:
  the release archives, Gitty's clean build and Claude's clean build
  match byte for byte.
- **Swapped (Gitty, 2026-12-08, CST):** Tokyo's RPC node 8:00:37 AM,
  Tokyo main 8:01:19, sync4 8:01:56, London 8:02:39; backups
  `.pre-nilsigned`. Each matched London's app hash after its swap, and
  all four agreed at 57,510. London's restart added about a second to
  one block; the founder signed every block around it.
  `double_sign_check_height` is still 0; the powminer was untouched.
  Every running binary is `ddc30f96…`, checked afterwards.
- **Scheduled checks (Gitty):** 66,230–66,250 and London's signatures at
  8:40 PM CST; the newcomer after the 67,679 boundary at 10:45 PM CST;
  the 50% pool trigger is in the 30-minute watch.

## After H

**Checked 2026-12-08, 8:40 PM CST (Gitty):** all four nodes had the same
block and app hashes at 66,230, 66,240 and 66,250 on `v1.0.6`; the
founder signed all 21 commits 66,230–66,250. The newcomer was out of the
set at 66,239–66,240 and back at 10,000,000 from 66,241 (its downtime
reserve). But from 66,241 to at least 66,739 (499 blocks) its slot in
every commit was **absent**, not nil, and its miner had no accepted find
in epoch 46: its node isn't voting at all, which the change can't help.
Absent still counts as missed, so it can't be proven at the 67,679
boundary, and about 720 absent blocks remove it for downtime again.

- Every node followed 66,230–66,250 with matching app hashes.
- At the first boundary under the rule (end of 67,679), the newcomer's
  signing for epoch 46 is near 100% (nil and commit), it isn't held, and
  its power rises by the rule's step.
