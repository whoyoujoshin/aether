# Agent spend caps

A send grant lets an agent pay from its owner's account. Until now that
grant was a total, an expiry and an optional list of recipients: a leaked
agent key could spend the whole total in one payment. A **capped send
grant** adds two optional limits the chain enforces:

- **per payment**, the most one `MsgSend` may move;
- **per UTC day**, the most that may move between 00:00 and the next
  00:00 UTC, by the block time.

Both are optional. Leaving them empty writes the same
`SendAuthorization` as today, so existing grants and clients are
unchanged. Fees paid through a fee grant are not part of either cap.

On aether-1 it is allowed from block **331,200** (`CappedSendAuthzHeight`
in `app/agentauth.go`, about 1:20 PM CST on Fri 2026-12-25; the agent
rules release, docs/UPGRADE-AGENT-RULES.md). Before that a capped grant
is refused there. Rehearsal chains (`aether-rc-*`) allow it from block
1. The retired testnet and other devnets never do.

## What the chain stores

The grant is still an x/authz grant for `/cosmos.bank.v1beta1.MsgSend`,
the same key a plain send grant uses. One pair of accounts has one send
grant. Revoking by that message type, and expiry, work as they do now.

`CappedSendAuthorization` (`x/agentauth`) keeps:

| Field | Meaning |
|---|---|
| `spend_limit` | Total still allowed. Counts down. Empty means no total. At zero the grant is deleted. |
| `allow_list` | Recipients, if set. |
| `per_payment_limit` | Most one payment may be. Empty means no per-payment cap. |
| `daily_limit` | Most one UTC day may move. Empty means no daily cap. |
| `spent_today`, `day` | The counter. `day` is unix time divided by 86400. A different day counts as nothing spent. |

Caps are coins, so each denom is capped on its own (`uaeth`, or an IBC
denom). A denom missing from a non-empty limit is refused. Where a denom
appears in more than one limit, per-payment ≤ daily ≤ total.

A payment is checked in this order: allow-list, denom, per payment,
daily, total. The first failure is the whole answer, and nothing is
deducted. The counters are updated before the bank send runs; if the
send then fails (the owner lacks the funds), the transaction fails and
the counters are discarded with it.

Granting the same agent again replaces the grant. The new one starts
with nothing spent today. The chain does not copy the old counter: the
owner is the one setting the limits, and resetting the day is part of
replacing the grant.

An agent can spend a full daily cap just before midnight and another
just after. The per-payment cap and the total still apply, and
agentmcp's own rolling 24 hour cap still applies on top.

`MsgMultiSend` and an IBC transfer are different message types, so this
grant does not authorize them. That matches a plain send grant.

## Granting one

From the owner:

```bash
aetherd tx agentauth grant-capped aether1agent... \
  --total 5aeth --per-payment 0.5aeth --daily 2aeth \
  --allow-list aether1shop... \
  --expiration 1893456000 \
  --from owner
```

`--total`, `--per-payment` and `--daily` are coins (`5aeth` is
5,000,000 uaeth). At least one is required. Omit both new caps and the
grant is an ordinary send allowance.

Read it back with the existing query. The authorization's type URL is
`/aether.agentauth.v1.CappedSendAuthorization` when a cap is set, and
`/cosmos.bank.v1beta1.SendAuthorization` when it is not:

```bash
aetherd query authz grants aether1owner... aether1agent... /cosmos.bank.v1beta1.MsgSend
```

Remaining today is `daily_limit` minus `spent_today` when `day` is the
latest block's UTC day, and the full `daily_limit` otherwise. The wallet
and agentmcp do that from the node's latest block. `resetsAt` is the
next 00:00 UTC.

Aether Pay's Agents page shows **Per payment** and **Per day** only once
the chain reports `cappedGrants` (the height has passed). Until then the
form is the one it is today. The page shows "spent today" and the reset
time for a grant that has a daily cap. Amounts there are AETH; the chain
type itself accepts any denom.

agentmcp's `get_spending_status` adds `perPaymentLimit`, `dailyLimit`,
`spentToday`, `remainingToday` and `resetsAt` on the grant. Before a
payment in grant mode it checks those caps and returns
`GRANT_PER_PAYMENT_EXCEEDED`, `GRANT_DAILY_LIMIT_EXCEEDED` or
`GRANT_DENOM_NOT_ALLOWED`. Going over the total is still
`GRANT_LIMIT_EXCEEDED`.

## Before it can be turned on

An old node cannot unpack this authorization. From the first capped
grant at or after the height, that node would stop. So:

1. A release that carries this code, with the height still unset, changes nothing on aether-1. It is cut only when asked (`docs/RELEASING.md`).
2. Every validator, and the nodes that replay or serve queries, installs that binary. Check the running binary's sha256, not the app version (the app still reports `"0.1"`).
3. Only then is `CappedSendAuthzHeight` set, on an epoch boundary with a few days' margin and an abort line before it, and every node installs that too.
4. After the height, a capped grant behaves as the tests in `x/agentauth` and `app/capped_grant_e2e_test.go` describe.

A node that misses the upgrade agrees on every block before the height,
because the gate refuses the new grant. From the height it runs until
the first grant it cannot decode, then stops. Recover by installing the
new binary (and `aetherd rollback` once, if it needs it) and restarting.
If anyone is late, move the height back in a new release before it
passes, and tell operators the new height.

Wallets hide the new fields until the height has passed. The chain
refuses a capped grant before then anyway.
