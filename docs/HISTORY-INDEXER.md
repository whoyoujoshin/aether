# Transaction history indexer

Status: approved by Joshua 2026-12-21 (the server, about $48 a month). Merged as #383
(`2248031`): package `history`, `cmd/historyd`, and the `wallet` option
(`AETHER_HISTORY_GRPC`). Nothing deployed yet. Also decided by Joshua on 2026-12-21: once it
has proven itself, historyd answers the public's `GetTxsEvent` too, through Caddy on
`grpc.aethchain.org`, in place of the 403 (see "Public searches").

## Why

Three outages in five days came from one cause: CometBFT's built-in `kv` index loads every
matching transaction before it sorts and pages (`rpc/core/tx.go`, `state/txindex/kv`).

- 12-17: Tokyo main stalled under memory pressure and the chain split for 24 minutes.
- 12-19/20: Tokyo main took no connections for seven hours (the explorer held 2,952).
- 12-20 and 12-21: the public node reached its memory cap mid-search and froze.

Every find pays each active validator, so a validator, the merged-mining submitter or a busy
miner matches tens of thousands of transactions. `v1.0.28` bounds our own searches (newest
first, in height slabs: `wallet/recent_search.go`), and Caddy refuses `tx_search`,
`block_search` and `GetTxsEvent` from outside. That stops the outages, but it also means
nobody can read an address's whole history. And the job board, reputation and bond reads
still scan from genesis, which only the scan cache keeps cheap.

The fix is to answer history from a database built for it, on a machine that isn't on the
path between validators.

## What it is

```
 Tokyo main / sync4 (public peers)
          │ blocks (p2p, as any full node)
          ▼
 ┌──────────────────── indexer server (new) ────────────────────┐
 │ aetherd (full node, never a validator)                       │
 │   [tx_index] indexer = "psql"  ──►  PostgreSQL 16            │
 │                                         ▲                    │
 │ historyd (cmd/historyd) ── reads ───────┘                    │
 │   gRPC: cosmos.tx.v1beta1.Service/GetTxsEvent, GetTx          │
 └──────────────────────────┬───────────────────────────────────┘
                            │ private network only
                            ▼
  explorer, hosted MCP, paywalls, minerwatch, job board (on Tokyo)
```

### 1. The indexer node

An ordinary `aetherd` full node on its own server, with:

```toml
# config.toml
[tx_index]
indexer = "psql"
psql-conn = "host=/var/run/postgresql dbname=aether_history user=aether sslmode=disable"

[storage]
discard_abci_responses = false   # historyd repairs gaps from the stored block results
```

The Unix socket with peer authentication means there is no database password to keep. Its
peers are Tokyo main and sync4, never London. Its RPC and gRPC stay on localhost.

What CometBFT v0.38.27's Postgres sink does and doesn't do (read from
`state/indexer/sink/psql` and `state/txindex/indexer_service.go`):

- It writes four tables: `blocks`, `tx_results` (with the full `TxResult` protobuf),
  `events` and `attributes`, plus `tx.hash`, `tx.height` and `block.height` as events.
- It answers **no** searches: on that node `tx_search`, `block_search`, `tx` by hash and
  `GetTxsEvent` all return "not supported". That is why `historyd` exists.
- It stores only attributes marked for indexing. The SDK marks every attribute when
  app.toml's `index-events` is empty (the default), so the node's app.toml keeps it empty.
- **It loses a block silently if a write fails.** The indexer service logs "failed to
  index block txs" and carries on. `historyd` therefore checks every block (below).
- Each transaction is written in its own database transaction, and a row it already has is
  skipped (`ON CONFLICT DO NOTHING`), so writing a height again through the sink is safe.
- The stock schema has `UNIQUE (event_id, key)` on `attributes`. One event carrying the
  same key twice would make that transaction's write fail, and so be lost. Our schema
  (`historyd schema`, `history/schema.sql`) drops that constraint; a test indexes such an
  event.
- **Every signed transaction carries `tx.signature`, 3,228 characters for an ML-DSA-44
  signature.** A B-tree index entry can't exceed about 2.7 kB, so indexing whole values
  would make the sink's insert fail for almost every transaction (found by the devnet
  rehearsal: every find was lost, and repair failed the same way). The schema indexes the
  first 256 characters of each value, and searches compare that prefix, then the whole
  value. `history/parity_test.go` carries a signature-sized value.
- The sink is unbuffered: a slow database slows that node's block processing. That is fine
  on a node no validator depends on, and it is one reason this never runs on Tokyo or
  London.

### 2. PostgreSQL

PostgreSQL 16 (Ubuntu 24.04's own package), with `historyd schema`: the stock tables minus
that constraint, the indexes the stock schema lacks (it has none on values), a trigram
index for the two `CONTAINS` searches, and historyd's own two tables:

- `history_blocks (height, time, num_txs)`: every block historyd has checked, with its
  header time. The sink's `created_at` is when the row was written, not the block's time,
  and a backfill would stamp every old block with the same day.
- `history_gaps (height, found_at, reason)`: heights whose rows don't match the chain.

### 3. historyd

`cmd/historyd` (package `history`):

```
historyd schema                     # the schema, for psql
historyd serve   --chain-id aether-1 --grpc-listen <private IP>:9095
historyd check   --chain-id aether-1   # state as JSON; exit 1 if not serving
historyd reindex --chain-id aether-1 --from H [--to H]
historyd compare --history <private IP>:9095 --node localhost:9090 --query "...AND tx.height>=A AND tx.height<=B"
```

`compare` runs each query against historyd and a kv-indexed node, oldest first and newest
first, page by page, and checks every response is the same byte for byte. The node runs its
kv search, which loads every match, so `compare` refuses a query without a `tx.height`
range unless `--allow-unbounded` (devnets). Against Tokyo, use the public node (9190) and a
range of a few hundred blocks, never Tokyo main.

- **`GetTxsEvent`** parses the query with CometBFT's own parser and translates it to SQL.
  It serves what our services send: `=` on an attribute with a quoted value, `CONTAINS` on
  `escrow_created.terms` and `escrow_bond_taken.seller`, `tx.height` with `= < <= > >=`, and
  `tx.hash` with `=`. Anything else is refused `InvalidArgument`, never run as a slow query.
  So is a query over 8 kB, one with more than 8 attribute conditions (each is a join: 200
  of them kept PostgreSQL's planner busy for the whole 5 s on an almost empty database),
  and one holding a NUL byte or broken UTF-8.
- **Same answers as a kv node:** the same transactions in the same order (height, then
  index), and the same `TxResponse` (the stored result, the decoded tx, the block's header
  time). Like the kv index in v0.38, several attribute conditions must all hold within one
  event (`a.x='1' AND b.y='2'` matches nothing). `history/parity_test.go` indexes one chain
  into CometBFT's kv index and, through the real sink, into PostgreSQL 16, and compares
  every query both ways and page by page.
- **Paging:** at most 100 a page, as CometBFT's `tx_search`; at most 200,000 deep.
  `Total` is a lower bound (rows so far, plus one when more follow), because counting every
  match is what this exists to avoid. Our callers stop when a page is short or
  page × limit ≥ Total, which stays correct.
- **A page's size is bounded:** a search loads at most 8 MiB of stored results
  (`--max-page-bytes`); past that it answers `ResourceExhausted` and a smaller `limit` gets
  through (one transaction always does). Megabyte transactions cost little to put on the
  chain, and a full page of them would otherwise be built in memory for each search.
- **`GetTx`** by hash. When the same bytes are in more than one block (refused in one,
  accepted later), it answers with the one a kv node keeps: the accepted one.
- Each search runs read-only with `statement_timeout` 5 s; a timeout is `DeadlineExceeded`.
- **At most 12 searches at once** (`--max-searches`; the store keeps 16 database
  connections, the rest are the follower's). One more is refused `Unavailable` at once, never
  queued, so a burst from the public endpoint can't pile up. A malformed query is refused
  before it takes a slot. Our services fall back to their node's bounded search on
  `Unavailable`, as on any error. A slot is kept until the answer has been written to the
  caller, so slots also bound the answers held in memory for slow readers.
- **Public searches have their own listener and slots:** `--public-grpc-listen` with
  `--public-max-searches` (4). Whatever arrives from the public endpoint can fill only
  those; the services' 12 on `--grpc-listen` stay theirs.
- **Checks every block.** Every 5 s the follower reads the node's tip and, for each new
  height up to two behind it, compares the block's transaction count (from
  `blockchain_info`) with the rows the sink wrote, records the header time, and records a
  gap if they differ. It repairs gaps from the local node through the sink (block plus
  block results), then clears them.
- **Answers only from checked heights.** A search is cut off at the checked height (about
  two blocks and one cycle behind the tip). The sink writes each block on its own, so a
  block can be missing transactions while the next is whole; a caller that scans on from
  its newest result (wallet's scan cache) would never look at the missing ones again.
  `GetTx` is not cut off.
- **Events PostgreSQL can't store.** PostgreSQL refuses a NUL byte or broken UTF-8 in a
  text value, and the chain checks neither in the strings it puts in events (escrow terms
  and IBC transfer memos are checked for length only). The node's sink then loses that
  transaction and the rest of its block. The repair writes such events with those bytes
  replaced by U+FFFD in the searchable rows and puts the stored result back exactly as the
  chain has it, so the gap closes and the answer's bytes are the chain's. Without this, one
  such transaction (a 40 uaeth fee) kept historyd `Unavailable` until someone fixed the
  rows by hand.
- **Stops serving rather than serve a hole.** Searches answer `Unavailable` while there is
  any gap, the node is catching up, its newest block is over 2 minutes old, or the checked
  height is over 30 blocks behind. `/healthz` (JSON, 503 when not serving) reports tip,
  checked height, gaps and database size. Stop and resume notices go to Discord if
  `HISTORYD_DISCORD_WEBHOOK` is set.
- **No public port:** `--grpc-listen` refuses `0.0.0.0` and `::` unless
  `--allow-any-address`. The public reaches it only through Caddy on Tokyo.

It holds no key. `aetherd` doesn't import it.

### 4. The wallet side

With `AETHER_HISTORY_GRPC=<private IP>:9095` in a service's environment, `wallet.NewClient`
also connects to historyd and sends the wide searches there. The explorer, hosted MCP,
job board, `agentservices` (`/address` report), `paywall` and `minerwatch` all open
their chain client that way, so setting the variable is enough:

- an address's history (`GetTransactionHistory`), recent transactions, PoW submissions:
  one newest-first search instead of height slabs;
- payment, escrow-terms and bond-take scans that start more than 1,000 blocks back.

Any error from historyd (down, not serving, a refused form, a 10 s timeout) falls back to
the node's bounded search, logged at most once a minute, so the indexer going down costs
depth, not answers. Unset, nothing changes.

`wallet` is imported by `cmd/aetherd` and `relayer`, so this changes `aetherd`'s bytes (no
consensus change; nodes stay where they are), as in `v1.0.9`.

## What moves and what stays

Moves to historyd when the variable is set:

| Caller | Query |
|---|---|
| `GetTransactionHistory` (explorer address page, agentmcp, Aether Pay, `address` report) | `message.sender=`, `transfer.recipient=`, `pow_payout.recipient=` |
| `GetRecentTransactions` | every transaction, newest first |
| `PoWSubmissions` (minerwatch) | `tx.fee_payer=` |
| `EscrowsCreatedWithTerms` (job board, reputation, bonds), from > 1,000 back | `escrow_created.terms CONTAINS` |
| `BondTakes`, from > 1,000 back | `escrow_bond_taken.seller CONTAINS` |
| `GetIncomingPayments` (directory reputation, quest), from > 1,000 back | `transfer.recipient=` |

Stays on each service's own node (exact or recent, and needed when historyd is down):

- relayers and Helicase (`relayer/packet.go`, `wallet/ibcpacket.go`,
  `cmd/explorer/ibc_activity.go`): one packet by channel and sequence;
- find top-ups (one height), payment waits (recent heights), `GetTx` after a broadcast;
- the explorer's own RPC searches: recent actions (already height slabs) and the
  validator-key registrations (few matches).

Tokyo's nodes keep the `kv` index for these. A node runs one indexer, so the indexer node
can't serve them.

## Backfill from genesis

The indexer node syncs from block 1 (block sync, not state sync: state sync would skip the
history). It re-executes every block, so it also checks aether-1's app hash from genesis on
the current binary. Nobody has done that yet; on the testnet, block sync from genesis on a
later build failed at block 2.

Both sources keep every block (Gitty, 2026-12-21): Tokyo main and sync4 have
`min-retain-blocks = 0` and `pruning = "nothing"`.

The node starts from `mainnet/genesis.json` (sha256 `d61e9835…760c`) on `v1.0.28`. If block
sync stops with `wrong AppHash` at some height, that is a finding, not something to work
around: stop and report the height. Older blocks may need an older binary (the `v1.0.x`
that was live then); the node can be brought up to that height on it and then swapped, as
on the testnet.

historyd needn't run during the backfill. Started afterwards, it checks every height from
1 (about 400 heights a second) and repairs anything the sink missed.

Size: each node's `kv` index is about 700 MB (`tx_index.db`: 715 MB on Tokyo main, 698 MB
on sync4, 12-21; `blockstore.db` 636 MB). Postgres with events and attributes as rows is
likely 2–5× that, so expect 2–4 GB now, growing with use. A disk of 80 GB or more leaves
years of room.

## Privacy and limits

The database holds only public chain data: every answer is one a kv-indexed node would give
to anyone who asked it. So:

- historyd listens only on the private network. There is no SQL access from outside the
  server and no bulk export endpoint.
- Our services call it directly. The public reaches exactly one method, `GetTxsEvent`,
  through Caddy on `grpc.aethchain.org`, on historyd's public listener, with its limits (100
  a page, 200,000 deep, 5 s, 8 MiB a page, 4 at once). Nothing else of historyd is routed.
- The database is not backed up off the server: it can be rebuilt from the chain.

## Setup (Gitty)

1. **Server:** Akamai (Linode) Shared 8 GB in Tokyo 3, Ubuntu 24.04, hardened like Tokyo
   (SSH keys only, ufw, chrony, journal capped at 500 MB), with a private IP in the same
   data center as Tokyo. ufw: 22; 26656 out to Tokyo main and sync4 only; historyd's port
   (9095) only from Tokyo's private IP. Nothing else open.
2. **Users:** a no-shell `aether` user (home `/var/lib/aether`), as on Tokyo.
3. **PostgreSQL 16:** `apt install postgresql postgresql-contrib`; then
   `sudo -u postgres createuser aether` and `sudo -u postgres createdb -O aether aether_history`.
   Install the schema as `aether`, the database's owner (`pg_trgm` is a trusted extension,
   so the owner may create it; checked on PostgreSQL 16), from a `historyd` built at the
   branch or the merge commit:
   `historyd schema | sudo -u aether psql -d aether_history -v ON_ERROR_STOP=1`.
   Peer authentication over the local socket (Ubuntu's default) lets the `aether` user in
   with no password.
4. **Indexer node:** `aetherd` `v1.0.28` (checked by sha256), `aetherd init` with
   `--chain-id aether-1` and `--home /var/lib/aether/.aether`, `mainnet/genesis.json`
   checked by sha256, `persistent_peers` Tokyo main and sync4, RPC and gRPC on localhost,
   `[tx_index]` and `[storage]` as above, app.toml `index-events = []`, state sync off.
   Start it under systemd (user `aether`) and let it block-sync from 1.
5. **historyd** (after the code merges, from a workstation prebuild): a systemd unit as
   user `aether`, `historyd serve --chain-id aether-1 --grpc-listen <private IP>:9095`,
   health on `127.0.0.1:8099`, `HISTORYD_DISCORD_WEBHOOK` from a root-only env file.
   `historyd check --chain-id aether-1` must print `"ok": true` with `"gaps": 0` before any
   cutover.
6. Add `/healthz` to the 30-minute watch.

## Cutover

One service at a time, each with `Environment=AETHER_HISTORY_GRPC=<private IP>:9095` added
to its unit (they need a build with the wallet change) and checked before the next. To undo
a step, remove the line and restart that one service.

1. minerwatch (lowest stakes): its finds list matches the old one.
2. The explorer: the address page of a validator shows history past the slab limit.
3. The hosted MCP: `get_job` records (bonds, bond takes, arbiter record) match.
4. Paywalls (`address` report), the job board, agentservices.

Before step 1, and after each step, `historyd compare` against the public node (9190) on a
few busy addresses over the last few hundred blocks must print `same` for every line.
5. London's powminer: nothing to move. Since #384 it confirms each find by its tx hash and
   searches no history.

The Caddy 403s stay until the next section.

## Public searches

Since 2026-12-21 Caddy answers 403 to `GetTxsEvent` on `grpc.aethchain.org` (the public
node's stalls). That also breaks everyone who searches over the public gRPC: Aether Pay's
Activity tab, and the job board, escrow reads and payment scans of every `agentmcp` that
uses the public endpoints. The TS and Python clients search over RPC and aren't affected.

Joshua's decision (2026-12-21): historyd answers those searches. Turn it on only when all of
these hold:

1. historyd has caught up, `historyd check` prints `"ok": true` and `"gaps": 0`, and it has
   run 24 hours with no stop notice.
2. `historyd compare` against the public node (9190) prints `same` for every line on at
   least five busy addresses and a few height ranges of a few hundred blocks.
3. The cutover's steps 1–4 are done and steady.

Then, in the `grpc.aethchain.org` site on Tokyo (back up the Caddyfile first), replace the
403 for that one path with a route to historyd over the private network:

```
@txsearch path /cosmos.tx.v1beta1.Service/GetTxsEvent
reverse_proxy @txsearch h2c://<private IP>:9096
```

9096 is historyd's public listener: add `--public-grpc-listen <private IP>:9096` to its
unit first (and allow 9096 from Tokyo's private IP at the firewall). Never route the public
to 9095: its 12 slots are the services', and anyone could keep them full, sending every
service back to its node's searches.

and reload Caddy (no restart). Check from outside: Aether Pay's Activity tab fills, and a
local `agentmcp` pointed at the public endpoints answers `find_jobs`. While historyd isn't
serving (gaps, lag, busy), callers get `Unavailable` instead of the 403. To undo, put the
403 back and reload.

`rpc.aethchain.org/tx_search` and `/block_search` keep their 403: they would reach the node,
not historyd.

## Server

Akamai (Linode) Shared 8 GB in Tokyo 3, about $48 a month (approved 2026-12-21). A 4 GB
server would hold `aetherd` (about 1–2 GB) and Postgres, but the backfill and the trigram
index need the headroom.

## Rehearsal

`scripts/rc/history.sh` (2026-12-21, PASS): a one-validator `aether-rc-history` chain whose
validator keeps the kv index, an indexer node beside it writing to a throwaway PostgreSQL
16 through the psql sink, and historyd in front of it.

1. The indexer node block-syncs and indexes; historyd checks every block and serves.
2. Native finds, bank sends and job escrows: `historyd compare` finds all 32 comparisons
   (eight queries, both orders, before and after step 3) the same as the validator's kv
   index.
3. The `attributes` table renamed for a few blocks while the chain runs: the sink loses
   those blocks, historyd stops serving (503, `Unavailable`) and posts a notice, repairs
   them from the node once the table is back, and serves again; the answers match again
   and the two nodes' app hashes agree.

## Who does what

- Claude: `history` and `cmd/historyd`, the `wallet` option and fallback, tests (parity
  with CometBFT's kv index on a real PostgreSQL 16, gap repair, the gRPC codec), the devnet
  rehearsal, and this runbook.
- Gitty: the server, Postgres, the indexer node and its backfill, historyd from a prebuild,
  the alert, then the cutover.
- Joshua: each cutover step.
