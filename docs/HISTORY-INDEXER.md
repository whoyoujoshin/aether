# Transaction history indexer (design, not built)

Status: proposed 2026-12-21. Nothing is built or deployed. Needs Joshua's go-ahead on the
server (cost) and on privacy (below) before anyone builds anything.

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
[tx_index]
indexer = "psql"
psql-conn = "host=/var/run/postgresql dbname=aether_history user=aether sslmode=disable"
```

The Unix socket with peer authentication means there is no database password to keep. Its
peers are Tokyo main and sync4, never London. Its RPC and gRPC stay on localhost.

What CometBFT v0.38.27's Postgres sink does and doesn't do (read from
`state/indexer/sink/psql`):

- It writes four tables: `blocks`, `tx_results` (with the full `TxResult` protobuf),
  `events` and `attributes`. It also writes `tx.hash`, `tx.height` and `block.height` as
  events.
- It answers **no** searches: on that node `tx_search`, `block_search`, `tx` by hash and
  `GetTxsEvent` all return "not supported". That is why `historyd` exists.
- It stores only attributes marked for indexing. The SDK marks every attribute when
  app.toml's `index-events` is empty (the default), so the node's app.toml keeps it empty.
- **It loses a block silently if a write fails.** The indexer service logs "failed to
  index block txs" and carries on (`terminateOnError` is off). `historyd` therefore checks
  for gaps (below).
- The stock schema has `UNIQUE (event_id, key)` on `attributes`. One event carrying the
  same key twice would make that block's write fail, and so be lost. Our copy of the schema
  (`scripts/history/schema.sql`) drops that constraint, and the backfill counts attributes
  against the chain at sampled heights.
- The sink is unbuffered: a slow database slows that node's block processing. That is fine
  on a node no validator depends on, and it is one reason this can never run on Tokyo or
  London.

### 2. PostgreSQL

PostgreSQL 16 (Ubuntu 24.04's own package), the stock schema minus that constraint, plus
the indexes the stock schema lacks (it has none on values):

```sql
CREATE INDEX attr_key_value ON attributes (composite_key, value);
CREATE INDEX events_tx      ON events (tx_id);
CREATE INDEX events_block   ON events (block_id);
CREATE INDEX txr_block      ON tx_results (block_id);
CREATE INDEX txr_hash       ON tx_results (tx_hash);
-- CONTAINS searches on the two keys that use them (job terms, bond takes):
CREATE EXTENSION pg_trgm;
CREATE INDEX attr_terms_trgm ON attributes USING gin (value gin_trgm_ops)
  WHERE composite_key IN ('escrow_created.terms', 'escrow_bond_taken.seller');
```

`historyd` also keeps one table of its own, `block_times (height, time)`. The sink's
`created_at` is when the row was written, not the block's time, and a backfill would stamp
every old block with the same day. `historyd` fills it from the local node's
`blockchain_info` (20 headers a call) and `TxResponse.Timestamp` comes from it.

### 3. historyd

`cmd/historyd` (package `history`). It serves the same gRPC calls our code already makes,
so callers change only which connection they search on:

- `GetTxsEvent`: parses the query with CometBFT's own parser (`libs/pubsub/query`, the
  same one the `kv` index uses) and translates it to SQL. It supports exactly the forms we
  use (listed under "What moves"): `=` on an attribute, `CONTAINS` on the two keys above,
  and `tx.height` `=`, `>=`, `<=` (by joining `blocks.height`). Any other form is refused
  `InvalidArgument` rather than run as a slow query. Order is newest or oldest first;
  `limit` is at most 100; paging is by `(height, index)` cursor. Each query has
  `statement_timeout = 5s`.
- `GetTx` by hash, through `txr_hash`.
- Each `TxResponse` is built from the stored `TxResult` (code, log, gas, events) plus the
  height, hash and block time, and the tx bytes are decoded with the app's codec. It must
  match what a `kv` node returns for the same transaction byte for byte; that is the main
  test.
- **Gap checker.** Every minute `historyd` compares the heights in `blocks` against the
  local node's tip, and each block's `tx_results` count against the block's `num_txs`.
  Until a gap is filled it answers `Unavailable`, and callers fall back (below). It
  doesn't serve a history with a hole in it. A gap is filled by re-indexing that height
  from the node's block store (`aetherd` keeps every block; the reindex is a `historyd`
  subcommand that reads the block and its results over local RPC).
- `/healthz` reports tip, lag, gaps and database size; minerwatch-style Discord alerts
  report lag over 30 blocks and any gap.

It holds no key and imports nothing `aetherd` imports from it, so `aetherd`'s bytes don't
change because of `historyd`.

### 4. The wallet side

`wallet.Client` gets an optional second connection for searches (`--history-grpc` on each
service, `AETHER_HISTORY_GRPC` in the environment). The search functions already go through
one interface (`txSearcher`). With the option set they use `historyd`, and without it
nothing changes. If `historyd` answers `Unavailable` or times out, the call falls back to
today's bounded search on the service's own node, so the indexer going down costs depth,
not availability.

`wallet` is imported by `cmd/aetherd` and `relayer`, so this changes `aetherd`'s bytes (no
consensus change; nodes stay where they are), as in `v1.0.9`.

## What moves and what stays

Moves to `historyd` (whole-history or address-wide searches):

| Caller | Query |
|---|---|
| `GetTransactionHistory` (explorer address page, agentmcp, Aether Pay, `address` report, London's powminer) | `message.sender=`, `transfer.recipient=`, `pow_payout.recipient=` |
| `GetRecentTransactions`, explorer recent actions | newest across the chain |
| `PoWSubmissions` (minerwatch) | `tx.fee_payer=` |
| `EscrowsCreatedWithTerms` (job board, reputation, bonds) | `escrow_created.terms CONTAINS` |
| `BondTakes` | `escrow_bond_taken.seller CONTAINS` |
| `GetIncomingPayments` from height 0 (directory reputation, quest) | `transfer.recipient=` |
| explorer `MsgRegisterValidatorPubkey` list | `message.action=` |

Stays on each service's own node (exact, already bounded, needed even when `historyd` is
down):

- relayers and Helicase (`relayer/packet.go`, `wallet/ibcpacket.go`,
  `cmd/explorer/ibc_activity.go`): one packet by channel and sequence;
- `find_topup` (one height), payment waits (`GetIncomingPayments` from a recent height),
  `GetTx` by hash right after a broadcast.

Tokyo's nodes keep the `kv` index for these. A node runs one indexer, so the indexer node
can't serve them.

## Backfill from genesis

The indexer node syncs from block 1 (block sync, not state sync: state sync would skip the
history). It re-executes every block, so it also checks aether-1's app hash from genesis on
the current binary. Nobody has done that yet; on the testnet, block sync from genesis on a
later build failed at block 2.

Before starting, check:

1. Tokyo main and sync4 still have every block from 1. In app.toml, `min-retain-blocks` must
   be 0; `pruning` affects only state, not blocks. If neither has them, stop: there is no
   source.
2. The node starts from `mainnet/genesis.json` (sha256 `d61e9835…760c`) with `v1.0.28`.

If block sync stops with `wrong AppHash` at some height, that is a finding, not something
to work around: stop and report the height. Older blocks may need an older binary (the
`v1.0.x` that was live then); the node can be brought up to that height on it and then
swapped, as on the testnet.

Size, to measure on the way: the chain is past 270,000 blocks. On 12-21, `tx.height>0`
loaded 44,535 transactions at about 840 MiB in the `kv` form. Postgres with events and
attributes as rows is likely 3–5× that, so expect 5–10 GB now, growing with use. A disk of
80 GB or more leaves years of room.

## Privacy and limits

The database holds only public chain data. Fast "everything this address ever did" lookups
are still more exposed than today's capped ones, so:

- `historyd` listens only on the private network. There is no public hostname, no SQL
  access from outside the server, and no bulk export endpoint.
- Only our services call it. What they show the public is what they show today (the
  explorer's address page, agentmcp's history), with paging.
- The database itself is not backed up off the server: it can be rebuilt from the chain.

## Cutover

One service at a time, each with the flag added to its unit and checked before the next.
To undo a step, remove the flag and restart that one service.

1. minerwatch (lowest stakes): its finds list matches the old one.
2. The explorer: the address page of a validator shows history past the slab limit, and
   `/api/recent-transactions` matches.
3. The hosted MCP: `get_job` records (bonds, bond takes, arbiter record) match.
4. Paywalls (`address` report), the job board, agentservices.
5. London's powminer, last, and only if Joshua wants it: London would then reach the
   indexer server, which means another firewall rule there. The bounded slab walk is
   already enough for it, so the default is to leave it.

The Caddy 403s stay throughout.

## Server

Akamai (Linode) Shared 8 GB in Tokyo 3, about $48 a month, Ubuntu 24.04, hardened like
Tokyo (SSH keys only, ufw, no-shell service users, journal capped). It is in the same data
center as Tokyo, so the two talk over private IPs; ufw on the indexer allows `historyd`'s
port only from Tokyo's private IP, and 26656 only to its two peers. A 4 GB server would hold
`aetherd` (about 1–2 GB) and Postgres, but the backfill and the GIN index need the headroom.

## Who does what

- Claude: `scripts/history/schema.sql`, `cmd/historyd` (query translation, `GetTx`, block
  times, gap checker, reindex, health), the `wallet` option and fallback, tests (including
  `historyd` against a `kv` node for the same transactions on a devnet), and the runbook.
  It is rehearsed on a devnet before anything touches aether-1 (`scripts/rc/history.sh`).
- Gitty: the server, Postgres, the indexer node and its backfill, `historyd` from a
  prebuild, the alert, then the cutover.
- Joshua: approves the server and the privacy rule above, and each cutover step.

Rough size: a week of code and devnet work, then the backfill (hours to a day, depending
on how fast block sync replays) and a week of cutover and watching.

## Decisions for Joshua

1. The server: about $48 a month, Tokyo 3, as above.
2. Privacy: private network only, no public endpoint, no export.
3. Whether London's powminer ever moves to it (default: no).
