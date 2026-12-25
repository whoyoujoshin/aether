# Extension: `escrowed-settlement` on Aether

This is Aether's binding of the x402 v2 `escrowed-settlement` extension
([Foundation draft, PR 4850](https://github.com/x402-foundation/x402/pull/4850)).
A 402 can offer payment locked in [`x/escrow`](../../ESCROW.md) instead of
an immediate `exact` send. The client funds a `MsgCreateEscrow`; the
server delivers once the escrow is open on the advertised terms. Release,
refund and a named arbiter follow the escrow, not the HTTP exchange.

Network `cosmos:aether-1`, asset `uaeth` (or an IBC denom), addresses
`aether1…`. The escrow module account is
`aether14pphss726thpwws3yc458hggufynm9x7hnt4kw`. JSON Schema:
[escrowed-settlement.schema.json](escrowed-settlement.schema.json).

Nothing here is a consensus change. The chain already has create, release
and refund.

## Wire

The extension key is `escrowed-settlement`. The value is `{info, schema}`
as in core v2. `info` uses the Foundation field names:

| Field | Aether |
|---|---|
| `provider` | `aether-escrow` |
| `agreementId` | the escrow id as a decimal string, once created; a quote id before that |
| `nonce` | per-offer token, 8–128 characters |
| `network` | `cosmos:aether-1` |
| `asset` | `uaeth` or an IBC denom |
| `amount` | base units, decimal string, no leading zeros |
| `payTo` | the escrow payee |
| `escrowContract` | the escrow module account |
| `expiresAt` | `MsgCreateEscrow.expires_at`, unix seconds |
| `payer` | appended on the echo: the account that locked the funds |
| `fundingTx` | appended on the echo: the create transaction hash |

`conditions` is the Aether summary of what `x/escrow` will enforce:

| `type` | Maps to |
|---|---|
| `arbiter` | `MsgCreateEscrow.arbiter` (neither payer nor payee) |
| `onExpiry` | `release` or `refund` (`ON_EXPIRY_RELEASE` / `ON_EXPIRY_REFUND`) |
| `job` | terms `job:<jobId>` (a job-board hire) |
| `milestone` | one escrow per milestone; amounts must sum to `amount`; terms `milestone:<index>[:job:<id>][:<terms>]` |
| `bond` | a seller bond: payer is the seller, payee is the job board, `onExpiry` refund, terms `bond:<seller>[:<arbiter>…]` |
| `optimistic` | advisory window of at least 60 seconds; the escrow deadline is still `expiresAt` |

`x/escrow` has no native milestone object. A milestone offer becomes
several independent escrows that share payer, payee, arbiter and deadline.

## Mapping

`OfferToEscrows` / `offerToEscrows` / `offer_to_escrows` turns a validated
offer into one or more create-escrow parameter objects (`payer`, `payee`,
`arbiter`, `amount`, `denom`, `expiresAt`, `onExpiry`, `terms`).
`EscrowToOffer` is the reverse for a single create. Settlement is
`release` (`MsgReleaseEscrow`) or `refund` (`MsgRefundEscrow`).

Validators fail closed: unknown fields, a provider other than
`aether-escrow`, a network outside `cosmos:`, a leading-zero amount, an
address that is not `aether1`, and an arbiter that is the payer or payee
are refused.

## Verification

The server reads the escrow from a node it trusts (`aetherd query escrow
show <id>`). It checks funded state, exact amount, denom, payee, arbiter,
`onExpiry`, terms and `expiresAt`. A pointer (`fundingTx`) is not proof.
One escrow pays for one delivery.
