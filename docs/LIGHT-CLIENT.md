# The light client

A wallet, a browser extension or an agent normally believes whatever the RPC
node it talks to says: a balance, the key stored on an account, the newest
block. On `aether-1` that node is usually `rpc.aethchain.org`. The light
client in the TypeScript and Python clients (`aether-chain-client`) removes
that trust: starting from **one header you trust**, it checks everything else
a node says against the validators' signatures. The node becomes a source of
data to check, nothing more.

```ts
import { AetherClient, LightClient } from "aether-chain-client";

const light = await LightClient.create({
  rpc: "https://rpc.aethchain.org",
  trust: { height: 300000, hash: "9F1C…" },      // from a source you trust
});
const tip = await light.verifyHeader();           // the node's newest block, verified
const uaeth = await light.verifyBalance("aether1…");
const key = await light.verifyAccountKey("aether1…");

// Or let AetherClient read balances and account keys through it:
const client = new AetherClient({ rpc: "https://rpc.aethchain.org", lightClient: light });
await client.balance("aether1…");                 // proven, or it throws
```

```python
from aether_client import AetherClient, LightClient

light = LightClient(300000, "9F1C…", rpc="https://rpc.aethchain.org")
tip = light.verify_header()
uaeth = light.verify_balance("aether1…")
key = light.verify_account_key("aether1…")
client = AetherClient("https://rpc.aethchain.org", light_client=light)
```

| TypeScript | Python | |
| --- | --- | --- |
| `LightClient.create(opts)` | `LightClient(trust_height, trust_hash, …)` | Fetches the trusted block and checks it has that hash, is signed by its own validators and is inside the trusting period. |
| `verifyHeader(height?)` | `verify_header(height=None)` | Verifies the header at a height (the node's newest when omitted) and returns it. |
| `verifyBalance(address, denom?)` | `verify_balance` | The balance, in base units (`uaeth` by default), proven. |
| `verifyAccountKey(address)` | `verify_account_key` | The ML-DSA-44 key stored on the account, proven; nothing when the account is new or has never signed. |
| `verifyAccount(address)` | `verify_account` | Key, account number and sequence, proven. |
| `verifyRotation(address)` | `verify_rotation` | The account's rotation record (`docs/PQ-KEY-ROTATION.md`): nonces, recovery set, a key change waiting to apply. |
| `provenValue(store, key)` | `proven_value` | Any key of any module's store, proven, for state with no reader here. |
| `latestTrusted()` | `latest_trusted()` | The newest header verified so far. |

A refusal is a `LightClientError` with a stable `code` (`bad_signature`,
`insufficient_voting_power`, `trusted_hash_mismatch`, `trust_expired`,
`invalid_proof`, …). Nothing unverified is ever kept or returned.

With a light client set on `AetherClient`, `balance`, `accountPubKey` /
`account_pub_key`, `signsFor` / `signs_for` and `keyFor` / `key_for` return
only proven answers. Everything else on `AetherClient` (sending, history,
payments, the directory) still reads the node as before; see "What it doesn't
prove".

## What it checks

**Headers.** Aether's blocks are CometBFT v0.38 blocks. For each header the
client computes the header's hash and the validator set's hash itself, from
the fields, and checks that:

- the commit signs exactly that header, for this chain ID;
- the validators handed over are the ones the header names;
- validators holding **more than two thirds** of that set's voting power
  signed it. Only precommits *for the block* count. Aether's blocks often
  carry nil precommits (a validator that was a step behind): those are
  signed too, and never counted, exactly as CometBFT counts.

**Validator-set changes.** Voting power moves at epoch boundaries (every
1,440 blocks, `docs/SEAT-RULE.md`). The client follows changes the way
CometBFT's own light client does:

- the next block: its validators must be the ones the trusted header names
  as next;
- any later block: validators holding **more than a third** of the trusted
  set's power must have signed it. If too few did, the set changed too much
  to skip, and the client verifies a block in between first (bisection).

The seat rule moves at most 10% of the power per epoch, so on `aether-1` a
client usually crosses several epochs in one step. Headers below the trusted
one are checked by the hash each header keeps of the one before (at most
2,000 steps back).

**State.** A balance (`x/bank`), an account with its stored key (`x/auth`)
and a rotation record (`x/accountauth`) are read with `abci_query` and
`prove=true`, and the ICS-23 proof is checked in two steps: the key in the
module's IAVL tree, then that tree's root in the header's app hash. A proof
of absence shows the key holds nothing (a zero balance, an account that
doesn't exist). The header's app hash is the state after the block *before*
it, so what is proven is the state one block below the newest verified
header.

**The trusting period.** A header is trusted for a limited time after its
block time: 24 hours by default (`trustingPeriodSeconds` /
`trusting_period_seconds`). Within the chain's evidence window (48 hours on
`aether-1`) a validator that signs two blocks at one height is banned and
its bond escrow burned; after it, old keys cost nothing to misuse. Keep the
period under 48 hours. Once the newest trusted header is older than the
period the client refuses to go on (`trust_expired`): start again from a
newer trusted header.

## What it doesn't prove

- **It needs one honest starting point.** The trusted height and hash must
  come from somewhere you trust: your own node, a block explorer you trust,
  two or more independent sources that agree. A wrong starting hash makes
  everything after it wrong. The packages ship no built-in starting header.
- **Consensus keys are ed25519, not post-quantum.** Accounts sign with
  ML-DSA-44; validators sign blocks with ed25519. A light client proves what
  the validators signed, so it is exactly as strong as those signatures.
- **It trusts the validators, by voting power.** Validators holding more
  than two thirds of the power can sign any header, with any state in it,
  and every light client (this one, and the IBC clients on Osmosis and
  Injective) will accept it. When skipping, more than a third of the power
  of an earlier trusted set, signing a block the rest never saw, is enough
  to mislead it until someone submits the evidence; that is CometBFT's
  default trust level. A full node replays every transaction and would
  refuse invalid state; a light client can't.
- **Aether has no staking and no unbonding period.** What stands behind a
  signature is the validator's bond escrow (1,000 AETH floor, locked about
  three days) and the ban, for 48 hours. A validator willing to lose that
  can sign a second block.
- **Not the newest block.** A node can serve an older block as its newest
  and the client can't tell, because it doesn't see the network. Set
  `maxHeaderAgeSeconds` / `max_header_age_seconds` to refuse state from a
  header older than you accept. It is off by default, because the chain's
  blocks stop when its validators do.
- **Not that an answer is complete or present.** A node can refuse to
  answer. History, events, fees, the service directory and the job board's
  listings are not proven; single keys of the state are, and so is a
  transaction's inclusion and result, with the payments, notarizations,
  escrows, hires and bonds that follow from it
  ([VERIFIED-RECEIPTS.md](VERIFIED-RECEIPTS.md)).
- **Some zero balances can't be proven.** A proof of absence names the keys
  next to the missing one, and ICS-23 can't verify a neighbour whose value
  is empty. `x/bank` keeps such keys (its denom index) right after the
  balances, so a zero balance for an address that sorts after every balance
  in the store fails with `unprovable_absence`. The chain's own Go verifier
  refuses the same proof. The client says so rather than guessing zero.
- **Signature counting stops early.** As in CometBFT, once more than two
  thirds has been counted the remaining signatures aren't read, so an
  accepted header doesn't mean every signature in its commit is valid.
- **It follows CometBFT's reading of a commit, quirks included.** An entry
  it never reads may hold a signature of any length up to 3,309 bytes
  (CometBFT's limit is that of its largest key type), and a commit of two or
  more entries is judged in CometBFT's order: who signed and how much power
  they hold first, the signatures after. An absent entry must be empty.
- **It is stricter than the chain's Go verifier in three places**, each a
  refusal of something a node never serves: a proof must be the tree's step
  and then the app hash's, labelled so (Go also takes the labels the other
  way round when the proof's shape happens to fit); batch and compressed
  ICS-23 proofs, and a proof field given twice, are refused; and the
  validator set is taken in the order the node serves it, which must hash
  to what the header names (CometBFT's RPC client sorts it first).
- **Sending isn't covered.** `send` still takes the account's sequence and
  the fee from the node. A lying node can make a send fail; it can't move
  funds or change what you sign.

## How it is tested

Both clients run the same vectors, `clients/testdata/lightclient.json`,
written by Go (`clients/vectors/lightclient_vectors_test.go`), where every
expected answer is what the chain's own code gives: CometBFT's light
verifier and light client for headers, the SDK store's proof runtime for
proofs.

- **A synthetic chain:** 40 blocks signed with fixed keys, whose validator
  set changes five times, with a nil vote and an absent one, and forged
  blocks that must be refused: a changed signature, under two thirds of the
  power, nil votes passed off as commits, a changed app hash or time, a
  fork signed by validators nobody trusts, an expired trusted header.
- **A chain that starts with one validator:** 20 blocks, the first 8 signed
  by one validator alone (as `aether-1` at launch), then a second entering
  at 10% and gaining 10 points every four blocks. CometBFT checks a commit
  of one entry signature first, and a commit of two or more power first, so
  the same forgery can be refused for a different reason; the 25 cases here
  are the one-entry path's: the lone signature changed, a byte long or
  short, missing, given twice, a nil vote relabelled, another address, a
  fork by a lone stranger, and skipping into and out of the one-validator
  set.
- **A recorded devnet:** `scripts/rc/light-client.sh` runs three validators
  on an `aether-rc-light` chain with 20-block epochs; one of them enters
  the set and gains power epoch by epoch while the others fall. Its real
  headers, commits and validator sets across those boundaries are in the
  file, with real proofs for six accounts: balances present and absent,
  accounts with a key, without one and not existing, a module account, a
  rotation record with a key change pending, and the same proofs forged
  (another value, another account's proof, another store, another app hash, a changed step).

- **Forgeries written against the rules** (`lightclient_adversarial_test.go`),
  each judged by the Go code: absent entries that carry data, relabelled
  votes, a vote from outside the set, a validator listed twice, signatures
  of 63, 65 and 3,310 bytes, read and unread, the round and part-set a vote
  signs, the trusting period and clock drift to the nanosecond, a fork that
  bisection must stop at; a small IAVL tree built by hand, with absence
  proofs presented for other keys, neighbours removed or swapped, an inner
  node passed off as a leaf, node prefixes that break the tree's shape
  rules, steps relabelled, reordered, emptied or cut off.
- **221 ed25519 signatures** (`ed25519` in the file), valid or not as
  CometBFT's verifier says (ZIP-215): `s` at or past the group order, keys
  and `R` that aren't points or aren't canonical, all 196 pairs of
  small-order key and `R`, mixed-order keys.
- **A differential run**, not part of the ordinary suites:
  `lightclient_fuzz_test.go` makes thousands of random forgeries of blocks
  and proofs, writes down what CometBFT and the SDK store say of each, and
  both clients must say the same.

  ```bash
  export LIGHTCLIENT_FUZZ=/tmp/lcfuzz.json LIGHTCLIENT_FUZZ_N=5000 LIGHTCLIENT_FUZZ_SEED=7
  go test ./clients/vectors -run TestLightClientDifferential -count=1
  (cd clients/ts && npm test) && (cd clients/python && python3 -m pytest -q tests/test_light_client.py)
  ```

### The review (2026-12-25)

An independent pass over every check against CometBFT v0.38.27
(`light/verifier.go`, `types/validator_set.go`, `types/block.go`) and
ics23 v0.11.0 with the SDK store's proof runtime. Six seeds of 10,000
random forgeries each end with both clients agreeing with the Go code on
every one. What it found, each now a vector that failed before its fix:

| Found | Was | Now |
| --- | --- | --- |
| A proof step followed by a protobuf field that is cut off | accepted (the Go decoder refuses it) | refused; proofs are decoded strictly |
| An absent commit entry carrying an address, signature or time | accepted | `invalid_commit`, as CometBFT |
| A ten-byte number in an IAVL node's prefix that overflows 64 bits | accepted | refused, as Go's reader |
| An unread signature over 64 bytes; a vote with no signature | refused as `invalid_commit` / `malformed` | as CometBFT: fine up to 3,309 bytes unread, `invalid_commit` when missing |
| A block with too little trusted power and a broken signature | `bad_signature` (the client stops) | `insufficient_trust` (it looks in between), CometBFT's order |
| A commit entry with a cut address, trusted header expired | `malformed` | `trust_expired`: the period is judged first |
| A trusting period or clock drift given as a fraction of a second | rounded | exact |
| The vectors' forged proofs used a JSON field name the clients don't read | refused for the wrong reason | the generator writes what a node's RPC writes |

Only the first three accepted something the Go code refuses. None of them
let a forged balance or key through on its own: the cut-off field is
outside what is hashed, the overflowing number is hashed like any other
byte (only the tree-shape check missed it), and an absent entry is never
counted.

Not done: the check against `aether-1` itself. `rpc.aethchain.org` wasn't
reachable from where the review ran, so the live half rests on
`scripts/rc/light-client.sh` and the recorded devnet. The differential run
draws a one-validator set only as a fork off the larger chain; a chain
that is one validator from its first block is in the fixed vectors
(added 2026-12-26; both clients passed them unchanged).

```bash
go test ./clients/vectors                      # the vectors match the Go code
(cd clients/ts && npm test)
(cd clients/python && python3 -m pytest)
scripts/rc/light-client.sh                     # both clients against a live devnet
RECORD=yes scripts/rc/light-client.sh          # record the devnet half of the vectors again
go test ./clients/vectors -run TestLightClientVectors -update-vectors   # rewrite the rest, keeping the recording
```

The tests run offline. Nothing in `app/` or `x/` changed for this, and
`aetherd` doesn't import any of it.

## Code

| | TypeScript (`clients/ts/src`) | Python (`clients/python/aether_client`) |
| --- | --- | --- |
| Headers, commits, validator sets | `tendermint.ts` | `tendermint.py` |
| Store proofs (ICS-23) | `ics23.ts` | `ics23.py` |
| The client | `lightClient.ts` | `light_client.py` |
| ed25519 | `@noble/curves` (already in the package's tree) | `ed25519.py` (plain Python, verification only, no new dependency) |
