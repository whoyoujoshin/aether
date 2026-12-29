# payoutd: paying Aether miners from pool software

`payoutd` lets a mining pool pay `aether1…` addresses the way it pays its other merge-mined coins. It answers the part of Bitcoin Core's wallet JSON-RPC that a pool's payout loop calls (`sendmany`, `sendtoaddress`, `getbalance`, `gettransaction`, `validateaddress`), for one Aether account. Each `sendmany` becomes one Aether transaction (a `MsgMultiSend`), signed with that account's ML-DSA-44 key.

It is the pool's own hot wallet, run on the pool's own machine. Nobody else holds its key, and it pays nothing a pool didn't ask for, within the caps the operator sets. Aether has had no independent security audit, and neither has `payoutd`.

## Why it's needed

Aether accounts use post-quantum keys (ML-DSA-44), and their addresses are 32 bytes. Bitcoin-family wallet daemons can't sign for them. Cosmos tools that assume secp256k1 make 20-byte addresses, and the chain refuses payments to those. Without `payoutd`, a pool would have to script `aetherd` by hand to pay its miners.

## Setup

1. **Make the payout key.** It goes into an encrypted file keyring, opened from a passphrase file (0600, at least 8 characters) or systemd's credential `keyring`. Its words are never shown: back up the keyring directory together with the passphrase.

   ```sh
   AETHER_KEYRING_PASSPHRASE_FILE=/path/to/passphrase \
     payoutd init-key --keyring-dir /var/lib/aether-payout/keyring
   ```

2. **Fund it** by sending AETH to the address it printed. Keep about a day of payouts there, not the pool's whole balance.

3. **Write the RPC credentials:** one line `user:password`, a password of 16 or more characters, in a 0600 file.

4. **Run it:**

   ```sh
   payoutd --keyring-dir /var/lib/aether-payout/keyring \
     --ledger /var/lib/aether-payout/ledger.jsonl \
     --rpc-auth-file /etc/aether-payout/rpc-auth \
     --grpc localhost:9090 \
     --max-per-send "500 AETH" --max-per-day "5000 AETH"
   ```

   `--grpc` is the gRPC endpoint of a node you run. The RPC listens on `127.0.0.1:8337`. Another address needs `--allow-remote`, and then a private network or TLS in front, since Basic auth travels in the clear.

5. **Point the pool at it**, as it would point at a coin daemon: host `127.0.0.1`, port `8337`, and the user and password from step 3.

A systemd unit, with the passphrase sealed as a credential so it never sits on disk in the clear:

```ini
[Service]
User=aether-payout
LoadCredentialEncrypted=keyring:/etc/credstore.encrypted/aether-payout-keyring
ExecStart=/opt/aether/bin/payoutd --keyring-dir /var/lib/aether-payout/keyring \
  --ledger /var/lib/aether-payout/ledger.jsonl --rpc-auth-file /etc/aether-payout/rpc-auth \
  --grpc localhost:9090 --max-per-send "500 AETH" --max-per-day "5000 AETH"
Restart=on-failure
```

## The RPC

Requests are JSON-RPC 1.0 or 2.0 objects, or a batch of up to 50, with positional params, sent by HTTP POST with Basic auth. Amounts are AETH with at most 6 decimal places, as JSON numbers or strings. More decimal places are accepted only if they are zeros: an amount that isn't a whole number of uaeth is refused, never rounded. Answers carry exact amounts.

| Method | What it does |
|---|---|
| `sendmany "" {"aether1…": amount, …} ( minconf "comment" )` | Pays every recipient in one transaction and returns its txid. The comment becomes the transaction's public memo (200 bytes at most). |
| `sendtoaddress "aether1…" amount ( "comment" )` | The same, for one recipient. |
| `gettransaction "txid"` | `confirmations` (0 while it waits, -1 if it failed or can no longer land), `blockheight`, `amount` and `fee` (negative), and one `send` detail per recipient. `aether_status` is one of `sent`, `confirmed`, `failed`, `refused` or `expired`. |
| `getbalance` | The payout account's AETH. |
| `validateaddress "addr"` | `isvalid` is true only for a 32-byte `aether1…` address. For a 20-byte one, `error` says why. |
| `getblockcount`, `getblockchaininfo`, `getwalletinfo` | Chain height and the account's balance. |
| `getnewaddress` | The payout account's own address (to top it up). |

Errors use Bitcoin Core's codes: -5 invalid address, -3 bad amount, -6 insufficient funds, -8 bad parameter, -4 refused (a cap, or the node), -32601 unknown method. Not supported: `subtractfeefrom` (the payout account pays the fee) and named params. A request carrying a browser's `Origin` or `Sec-Fetch-Site` header is refused with 403: pool software sends neither, and a web page must never reach the wallet with credentials a browser has cached.

## What keeps it from paying twice

Bitcoin's `sendmany` has no idempotency key, so a pool that times out and retries could pay twice. `payoutd` prevents that in three ways:

- **Retries return the first txid.** A `sendmany` with the same recipients, amounts and comment as one made within `--dedupe-window` (30 minutes) gets the first one's txid back, and nothing is sent. A send that is still waiting for a block is never paid again, however long ago it was made: if the chain halts or slows, the retry keeps getting the first txid until that send is in a block or known dead.
- **Every send is on disk first.** It is written to `--ledger` and synced before it is broadcast, so a crash or restart can't forget a payment the node may already have taken. Keep the ledger file.
- **A send can't land late.** Each transaction carries a timeout height (`--timeout-blocks`, 100). After that height it can no longer land, so a send that was lost in transit is known dead, and only then does a retry pay again. "Known dead" means two blocks past the timeout height and still not found, since a node indexes a block's transactions just after committing it. The node behind `--grpc` must keep its transaction index on (`[tx_index] indexer = "kv"`, the default): with it off, a send that landed looks lost.

Sends go out one at a time, at consecutive sequences, so several payouts in quick succession don't refuse each other. A sequence mismatch is retried once.

## Caps

- `--max-per-send` and `--max-per-day` (per UTC day) are required. A send past either one is refused with -4 and nothing is paid.
- `--max-recipients` (200) and `--max-gas` (10,000,000) bound one transaction. Gas is measured by simulating each send. Measured on a devnet: 3 recipients used about 285,000 gas, and 50 new recipients about 1.4 million (a fee of 182 uaeth at the minimum price).

## Checked

- `go test ./cmd/payoutd` checks amounts, addresses, retries (including across a restart and after a lost broadcast), sequences, caps and the RPC.
- `scripts/rc/payoutd.sh` runs it against a one-validator devnet. A 3-miner `sendmany` landed as one `MsgMultiSend` with each miner paid exactly. The same `sendmany` returned the same txid before and after a restart, and nobody was paid twice. A 20-byte address, an over-cap send and a fraction of a uaeth were refused. 50 recipients went in one transaction.
