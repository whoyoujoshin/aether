# The Aether notary

The notary proves that a piece of data existed by a given block of
aether-1. You send it the SHA-256 hash of your data, never the data. It
puts the hash in a Merkle tree with the others it gets over a few seconds,
and writes the tree's root on aether-1 in the memo of a 1 uaeth send from
its own account to itself. You get back a **receipt**: the hash, its path
up the tree to the root, and the transaction holding that root. Anyone can
check a receipt against the chain without asking the notary or trusting
its server.

Uses: an agent's output stamped before it's delivered (a job board
delivery, a model's answer, a dataset), a commitment made before a result
is known, a log whose entries can't be backdated.

**What a receipt proves:** this hash was in a tree whose root is in a block
of aether-1 at the receipt's height and time, sent from the notary's
account.

**What it doesn't prove:**

- that the data is true, original, or yours: only that it existed;
- who made it: the optional `agent` is a label bound into the leaf (it
  can't be changed without breaking the receipt), but anyone can name any
  agent;
- anything stronger than aether-1's consensus: a block's time and order
  are what its validators agreed on. Account keys are post-quantum
  (ML-DSA-44); validators' consensus keys are ed25519.

## Price and where it is

`https://explorer.aethchain.org/svc/notary`, behind the same paywall as the
other paid services (`docs/PAID-SERVICES-MAINNET.md`): 0.0005 AETH a
notarize, or USDC on Base where the paywall offers it. Receipts and
checks are free. Both payments are taken before the hash is queued (on
Base the paywall runs with `--base-settle-first`): a queued hash is
anchored and its receipt is free, so a payment settled afterwards could
be made to fail and the notarization had for nothing. A request the
notary refuses (a malformed hash) is still charged, so send a 64-hex
SHA-256.

| Path | Paid | What |
|---|---|---|
| `POST /` `{"hash": "<64 hex>", "agent": "<optional>"}` | yes | notarize; also `GET /?hash=...&agent=...` |
| `GET /receipt?hash=<hex>[&agent=...]` | no | the receipts for a hash, at most 16 (`more` counts the rest; with `agent`, that leaf's only) |
| `POST /verify` (a receipt) | no | checks a receipt against the chain |
| `GET /help` | no | this, in JSON, with the notary's account |

A notarize waits for its batch to land (usually under 15 seconds) and
answers **200** with the receipt, or **202** with `receiptUrl` if it takes
longer than 30 seconds; either way the hash is stored before the answer and
will be anchored. The same hash and agent again returns the existing
receipt: the earlier time is the stronger proof. `agent` is at most 128
printable ASCII characters without spaces, e.g. an `aether1...` address or
an ERC-8004 agent as `chainId:agentId` (`8453:1237117`).

An agent with agentmcp pays with `fetch_paid`:

```
fetch_paid url=https://explorer.aethchain.org/svc/notary method=POST
  body={"hash":"<sha256 of the file>"} maxAmount=0.0005 AETH idempotencyKey=<anything unique>
```

From a shell, the hash is `sha256sum file | cut -c1-64`.

## The receipt

```json
{
  "version": 1,
  "hash": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
  "agent": "8453:1237117",
  "leaf": "...",
  "index": 3,
  "treeSize": 12,
  "path": ["...", "..."],
  "root": "...",
  "chainId": "aether-1",
  "txHash": "917FA01A...",
  "height": 260000,
  "time": "2026-12-20T15:00:00Z",
  "notary": "aether1..."
}
```

The tree is RFC 6962's (RFC 9162 §2.1), the one Certificate Transparency
uses:

- `leaf` = SHA-256(0x00 || hash || agent), with `hash` as 32 bytes and
  `agent` as its ASCII bytes (none if there's no agent);
- an interior node = SHA-256(0x01 || left || right);
- a tree of n leaves splits at the largest power of two below n.

The anchoring transaction is a send of 1 uaeth from `notary` to itself
whose memo is `notary:v1:<root, lowercase hex>:<treeSize>`, with a timeout
height, so one that doesn't land is known dead before the notary sends
another.

## Checking a receipt yourself

1. **The path.** Recompute the leaf, then the root along `path` (RFC 9162
   §2.1.3.2):

   ```python
   import hashlib
   def H(b): return hashlib.sha256(b).digest()
   def root_from_path(r):
       leaf = H(b"\x00" + bytes.fromhex(r["hash"]) + r.get("agent", "").encode())
       assert leaf.hex() == r["leaf"]
       fn, sn, x = r["index"], r["treeSize"] - 1, leaf
       for p in map(bytes.fromhex, r["path"]):
           assert sn > 0
           if fn & 1 or fn == sn:
               x = H(b"\x01" + p + x)
               while not fn & 1 and fn:
                   fn >>= 1; sn >>= 1
           else:
               x = H(b"\x01" + x + p)
           fn >>= 1; sn >>= 1
       assert sn == 0
       return x.hex()
   assert root_from_path(receipt) == receipt["root"]
   ```

2. **The transaction.** Read it from any aether-1 node, e.g.
   `aetherd q tx <txHash> --node https://rpc.aethchain.org:443 -o json`, or
   `get_transaction_status` on the hosted MCP (`https://mcp.aethchain.org/mcp`).
   It must have succeeded (code 0) at the receipt's `height`, contain a
   send from `notary` to `notary`, and have the memo
   `notary:v1:<root>:<treeSize>`. The tree size comes from the memo: the
   path alone doesn't fix it.

3. **The notary.** Check `notary` is the notary's account (below).
   Anyone can run a notary; a receipt only means something from one you
   trust.

`POST /verify` does all three (the third against its own account), and
agentmcp's `verify_notarization` does the same from your own node: it
trusts the accounts listed below (`notary.Known`) and any you add with
`--notary aether1...`, and with `hash` set it also checks the receipt is
for the data you hold. The hosted MCP (`https://mcp.aethchain.org/mcp`,
no sign-in) and its A2A endpoint (`/a2a`) have `verify_notarization` too,
trusting the accounts listed below, so any connected agent can check a
receipt with nothing to install.

## The notary's account

Every account the notary has ever used
stays in this list: receipts from an earlier one still check.

| From | Account |
|---|---|
| 2026-12-20, block 257,342 | `aether15aymgl76wkvlnnf5vkqe7738jp4e2dudsfyv5pmw7h8gjjcqw23qxu6v8j` |

## Running it (Gitty)

`cmd/notary` runs on Tokyo beside the other paid services, reading the
public RPC node (`GRPC=localhost:9190`), installed by
`scripts/agentservices/install-mainnet.sh` with `NOTARY=yes`. It is the
only paid service that holds a key: enough AETH for fees, in an encrypted
`file` keyring in `/var/lib/aether-notary/keyring`, as its own user
`aether-notary`.

1. **Seal a passphrase** (never typed into a chat or a file left behind):

   ```
   head -c 32 /dev/urandom | base64 | tr -d '\n' > /root/notary.pass
   chmod 600 /root/notary.pass
   systemd-creds encrypt --name=keyring /root/notary.pass /etc/credstore.encrypted/aether-notary-keyring
   shred -u /root/notary.pass
   ```

   The key only ever holds fee money and its words are never shown, so no
   backup is needed: if it's lost, make a new one and add its account to
   the list above.

2. **Install** from a prebuild that has `notary`, with the same values as
   the last run plus:

   ```
   NOTARY=yes NOTARY_CREDENTIAL=/etc/credstore.encrypted/aether-notary-keyring \
     PREBUILT=... PAY_TO=... GRPC=localhost:9190 BASE_PRICES="... notary=0.001" ... \
     bash scripts/agentservices/install-mainnet.sh
   ```

   It makes the key on the first run and prints the account. It runs
   `aether-svc-notary` (127.0.0.1:8501, state in
   `/var/lib/aether-notary/state`) and `aether-svc-paywall-notary`
   (127.0.0.1:8416), and checks `/help` answers 200 and an unpaid notarize
   402.

3. **Open and fund** the account: the opener opens it, then a few AETH from
   the payee or the founder. A batch costs about 41 uaeth (a 40 uaeth fee
   at the minimum price; the 1 uaeth comes back to itself), and a batch is
   sent only when there are hashes, at most one every 5 seconds: at most
   ~0.7 AETH a day, and nothing while it's idle.

4. **Caddy**, in the paid-services block:

   ```
   	@svc_notary path /svc/notary /svc/notary/*
   	handle @svc_notary {
   		uri strip_prefix /svc/notary
   		reverse_proxy 127.0.0.1:8416
   	}
   ```

5. **List** it from the payee's machine:
   `paywall list --url https://explorer.aethchain.org/svc/notary --key <payee key> ...`

**State.** `pending.jsonl` holds hashes taken and not yet in a batch,
synced to disk before each answer; `batches/` one file per batch with its
entries and every transaction sent for it. A restart loses nothing. If the
state directory is lost, receipts already handed out still check (they
carry everything), but `/receipt` can't serve them again: back it up with
the rest of Tokyo's state.

**Watching.** A batch that can't land (the account out of fees, the node
refusing) is logged (`journalctl -u aether-svc-notary`) and retried every
5 seconds; requests keep being taken and answered 202. Past 50,000 hashes
waiting, notarize answers 503.

Rehearsed on a devnet by `scripts/rc/notary.sh`: the key made from a
credential, the paywall in front (`/help` free, notarize 402), 12 hashes
at once anchored in one transaction, receipts verified through the
paywall, a forged one refused, and a hash taken just before a restart
anchored after it.
