# Extension: `spending-policy` on Aether

This is Aether's binding of the x402 v2 `spending-policy` extension
([Foundation draft, PR 4681](https://github.com/x402-foundation/x402/pull/4681)).
A paying account carries a policy: per-transaction cap, per-window cap,
payee allow and deny lists, and an expiry. On Aether those limits already
exist as:

- an owner-signed [mandate](../../MANDATES.md) (`maxPerPayment`, `maxTotal`,
  `payTo`, `expires`);
- an `x/accountauth` session key (`spendLimitUaeth`, `expiresAtUnix`);
- an `x/accountauth` guardian threshold (M of N), used as `escalation`;
- a [capped send grant](../../AGENT-SPEND-CAPS.md) (`per_payment_limit`,
  `daily_limit`, `allow_list`).

Network `cosmos:aether-1`, amounts in `uaeth`, addresses `aether1…`.
JSON Schema: [spending-policy.schema.json](spending-policy.schema.json).

A mandate is a statement a seller can check; the chain does not enforce
it. A session key and a capped grant are enforced on chain. This adapter
maps the shapes and evaluates a policy; it does not replace those checks.

## Wire

The extension key is `spending-policy`. Advertisement `info`:

| Field | Aether |
|---|---|
| `registry` | `cosmos:aether-1:accountauth` |
| `account` | the paying `aether1` address (advisory; resolve the payer from the payment) |
| `version` | `0.1` |
| `policy` | the draft 0.1 policy object |

Policy fields keep the Foundation names: `perTxMax`, `perWindowMax`,
`windowSecs`, `allowList` (`null` means any payee), `denyList`, `expiry`
(`null` means never; `0` is invalid), `escalation`, `asset`.

## Mapping

| Aether | Policy |
|---|---|
| mandate `maxPerPayment` | `perTxMax` |
| mandate `maxTotal` | `perWindowMax` (window 86400 s) |
| mandate `payTo` | `allowList` |
| mandate `expires` | `expiry` |
| session key `spendLimitUaeth` | `perTxMax` and `perWindowMax` |
| session key `expiresAtUnix` | `expiry` |
| grant `perPaymentLimit` | `perTxMax` |
| grant `dailyLimit` | `perWindowMax`, `windowSecs` 86400 |
| grant `allowList` | `allowList` |
| guardian M of N | `escalation` label `guardian:M-of-N` |

`CheckPolicy` applies the draft's order: expiry (inclusive), deny list,
allow list, per-tx, per-window. Reason codes are the draft's:
`policy_invalid`, `policy_expired`, `payee_denied`, `payee_not_allowed`,
`per_tx_exceeded`, `per_window_exceeded`.

The optional `aether` object on `info` carries the native mandate,
session key, guardian or grant so a mapper can round-trip without
guessing which control produced the policy.
