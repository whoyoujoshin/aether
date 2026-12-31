# Governance on aether-1

aether-1's validators decide two kinds of things by vote:

- **Treasury spends:** paying an address from the treasury
  (`aether1vmafl8f3s6uuzwnxkqz0eza47v6ecn0tdhs46k`), in AETH or any other
  coin it holds. The treasury fills from a small cut of every mining reward
  and from every transaction fee.
- **Parameter changes:** any message that needs governance's authority, for
  example:
  - which tokens other chains may send onto Aether, and how much
    (x/inflowcap);
  - x/pow's mining parameters, such as merged mining's reward share;
  - x/consensus's block limits.

The governance module is Aether's own (`x/governance`), not the Cosmos SDK's
x/gov, and its rules differ from x/gov's in the ways below.

## The spread lock

On aether-1, both kinds are refused, at submission and again when the vote
passes, unless the validator set is spread out:

- at least **4 validators** are active;
- none holds **more than a third** of the voting power.

This is in the code (`x/governance/spread_lock.go`), not a parameter, so no
vote can change it. It counts seats, not people: one person mining into
several accounts could meet it. The explorer's Validators page shows
whether it holds, and so does `GET https://explorer.aethchain.org/api/spread`.

The lock lifted for the first time on 2026-12-13, with six validators active
and the largest at about 26%.

## Who votes, and how much a vote weighs

- **Who:** only active validators. A validator votes by signing with its
  miner account, the `aether1…` that registered its consensus key, which the
  explorer's Validators page lists. Anyone may propose or add to a deposit.
- **Weight:** voting power × tenure.
  - Tenure is how long the validator has been in the set this time, as a
    share of 30 days, capped at 1. A validator 15 days into its seat counts
    half its power; one that left the set and came back starts again from 0.
  - Weight is read when the vote closes, not when it was cast. A validator
    that has left the set by then counts for nothing.
- **Changing a vote:** vote again before the vote closes; the latest one
  counts.

## How a proposal passes

1. **Deposit:** at least 25 AETH (`min_deposit`, 25000000 uaeth). Below that
   the proposal waits up to 14 days for more deposits (anyone may add), then
   expires and the deposit is burned. At or above it, voting opens at once.
   From block 521,280 a proposal's first deposit must be at least a fifth
   of it (5 AETH).
2. **Voting:** 7 days.
3. **Quorum:** the validators who voted, abstains included, must hold at least
   60% of the active set's total weight. Below that the proposal fails and the
   deposit is burned.
4. **Veto:** if `no_with_veto` is a third or more of the yes, no and veto
   weight, it's rejected and the deposit is burned.
5. **Yes:** it passes if yes is at least two thirds of the yes, no and veto
   weight. Abstain counts toward quorum only. A tie, or anything under two
   thirds, is rejected and the deposit is burned.
6. **Execution:** a passed proposal runs at the end of that block.
   - The deposit comes back either way.
   - It lands as `EXECUTION_FAILED`, with nothing changed, if it can't run:
     the spread lock holds again, the treasury is short, or the message fails.
   - A treasury spend can only pay out what the treasury holds when the vote
     closes, so size it to that, not to today's balance.

## Commands

These use your node's `aetherd` and the miner key from
[OPERATOR.md](OPERATOR.md) (`--from miner --keyring-backend file`). Point
`--node` at your own node's RPC (`tcp://localhost:26657` by default), or the
public `https://rpc.aethchain.org:443`.

A transaction's fee at the minimum gas price is 40 uaeth for 400,000 gas. A
miner whose powminer signs from the same account can lose the race for the
next sequence number ("account sequence mismatch", code 32); just send it
again.

**See what's open:**

```bash
aetherd q governance proposals --node <rpc>
aetherd q governance proposal <id> --node <rpc>
aetherd q governance tally <id> --node <rpc>        # yes/no/abstain/veto weight, and quorum_threshold in voting power
aetherd q governance votes <id> --node <rpc>
```

**Vote** (`yes`, `no`, `abstain` or `no_with_veto`):

```bash
aetherd tx governance vote <id> yes --from miner --keyring-backend file \
  --chain-id aether-1 --node <rpc> --gas 400000 --fees 40uaeth -y
```

**Propose a treasury spend.** The amount and deposit are plain integers in
uaeth, not `1000000000uaeth`; `--denom` names another coin the treasury
holds:

```bash
aetherd tx governance submit-proposal <recipient aether1...> <amount in uaeth> 25000000 \
  --from miner --keyring-backend file --chain-id aether-1 --node <rpc> --gas 400000 --fees 40uaeth -y
```

The recipient must be an ML-DSA account: an `aether1…` of 65
characters, as Aether Pay, `agentmcp` and `wallet` make. aether-1 refuses
payments to a 20-byte address (the kind a Keplr-style secp256k1 wallet
makes), so a spend to one would fail at execution.

**Propose a parameter change.** Write the message as proto JSON with its
`@type`, its `authority` set to governance's module account,
`aether1h72z9g4qf2kjrq866zgn78xl32wn0q8aqqrce3`. Then:

```bash
aetherd tx governance submit-param-change-proposal <msg.json> 25000000 \
  --from miner --keyring-backend file --chain-id aether-1 --node <rpc> --gas 400000 --fees 40uaeth -y
```

For the inflow caps, `aetherd tx inflowcap draft-update-params` writes that
file and checks each channel ([IBC-INFLOW-CAP.md](IBC-INFLOW-CAP.md)).

**Add to a deposit** (while it's under 25 AETH):

```bash
aetherd tx governance deposit <id> <amount in uaeth> --from <key> --keyring-backend file \
  --chain-id aether-1 --node <rpc> --gas 400000 --fees 40uaeth -y
```

## What governance can't do on aether-1

- **Lift the spread lock:** it's code.
- **Hand its own authority to anyone:** a proposal that would give
  governance's account to a key (an authz grant, an authenticator) is
  refused (code 14).
- **Set x/pow's top-K below 4:** then the lock could never lift.

These hold whoever votes.

## Proposals so far

| # | What | Status |
|---|---|---|
| 1 | The testnet bug hunt's rewards, tranche 1: 1,000 of the 3,900 AETH owed to Aditaaji ([BUG-HUNT.md](BUG-HUNT.md), [REVIEW.md](REVIEW.md) §4), to `aether1ty4gwvylesw5ylp7vrkjf77lgrxmvut7vrl2uvczt9tp5uh6mclsvreqec`; submitted by the founder's miner with the 25 AETH deposit, tx `954FA20F…D0C871` at 246,884 (2026-12-19, 7:35:41 PM CST) | voting until Sat 2026-12-26, 7:35:41 PM CST |
