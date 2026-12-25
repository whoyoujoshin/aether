# History and analytics indexer

`indexer` walks an Aether node's blocks and answers historical analytics
queries: payments, job history, seller bonds, directory announcements and
daily rollups. It holds no key and never calls `tx_search`.

This is a separate service from [`historyd`](HISTORY-INDEXER.md). historyd
answers `GetTxsEvent` from a PostgreSQL event sink. `indexer` builds its
own SQLite database by reading `/block` and `/block_results` in height
order, so a sentry or archive node is never asked to load every matching
transaction.

Nothing here is deployed. Point it at a node that keeps every block
(sync4 on aether-1: `min-retain-blocks = 0`, `pruning = "nothing"`).

## Architecture

```
 sync4 / another archive node (RPC on localhost)
          │  /status  /block  /block_results
          ▼
 ┌──────────────── indexer ────────────────┐
 │ syncer  walks heights from sync_state   │
 │ store   SQLite WAL (Store interface)    │
 │ api     read-only HTTP + SSE            │
 └─────────────────────────────────────────┘
```

- **`indexer/store`**: `Store` is the only persistence the rest of the
  process uses. SQLite is the first backend (`OpenSQLite`). A Postgres
  implementation can be added later without changing the syncer or API.
- **`indexer/sync`**: polls `/status`, then for each new height reads
  `/block` and `/block_results`. Backfill runs in batches. RPC errors
  back off exponentially (200 ms doubling to 30 s). SIGINT/SIGTERM
  cancel the loop. Each height is written in one SQLite transaction
  together with the cursor, so a crash resumes at the next height and
  replaying a stored height is a no-op.
- **`indexer/api`**: read-only GET, CORS open, 5 s query timeout,
  per-IP rate limit, `/healthz` reports lag.
- **`cmd/indexer`**: flags, address prefixes, graceful HTTP shutdown.

The syncer never issues `tx_search`, `block_search` or `GetTxsEvent`.

## What is extracted

From each successful transaction, and from finalize-block events
(deadline settles):

| Source | Stored as |
|---|---|
| 64-hex memo send | `x402_payments` scheme `aether-memo` (`paywall.MemoFor`) |
| `prepaid:<service>:<account>` | scheme `aether-prepaid` |
| empty-memo `MsgSend` / `MsgMultiSend` | scheme `exact` (standard x402 on Aether is an ordinary send) |
| `job-post:` and the other board memos | `job_events`; a post's id is the first 16 hex digits of its tx hash |
| `escrow_created` / `_released` / `_refunded` with `job:` terms | `escrow_events` and `job_events` |
| `bond:` terms, `escrow_bond_taken` | `seller_bonds` |
| `x402-service:` / `x402-delist:` paid to the directory address | `directory_events` |

Mining payouts, job-board 1 uaeth actions and directory announcements
are not counted as x402 payments.

## Schema

SQLite, WAL, foreign keys on. Migrations live in `indexer/store/schema.go`.

- `sync_state (chain_id, height)` — last height fully committed
- `blocks`, `transactions`
- `x402_payments (tx_hash, height, timestamp, payer, payee, amount_uaeth, memo, scheme)`
- `escrow_events (job_id, event_type, actor, amount_uaeth, height, tx_hash)`
- `job_events` — board memos plus hire escrow steps, for `/v1/jobs/{id}/history`
- `escrow_index` — open/settled rows so a later settle or take can find terms
- `seller_bonds (seller, bond_uaeth, status, updated_height)`
- `directory_events`
- `daily_rollups` — UTC day totals

## CLI

```
indexer --rpc http://127.0.0.1:26657 \
        --db /var/lib/aether/indexer.db \
        --listen 127.0.0.1:8100 \
        --chain-id aether-1
```

| Flag | Default | Meaning |
|---|---|---|
| `--rpc` | `http://127.0.0.1:26657` | CometBFT RPC of an archive or sentry node |
| `--db` | `indexer.db` | SQLite path |
| `--listen` | `127.0.0.1:8100` | HTTP address |
| `--chain-id` | (required) | node and database must match |
| `--start-height` | `1` | first height when the database is empty |
| `--batch` | `50` | heights per cycle while catching up |
| `--poll` | `2s` | wait between cycles at the tip |
| `--rate` / `--burst` | `120` / `40` | API requests per minute and burst, per IP |

`--chain-id` is required. A database that already holds another chain is
refused.

## API

All routes are GET. Amounts are uaeth.

```
GET /healthz
GET /v1/stats
GET /v1/payments?payer=&payee=&since=&until=&limit=&offset=
GET /v1/jobs/{id}/history
GET /v1/bonds/{address}
GET /v1/rollups/daily?from=YYYY-MM-DD&to=YYYY-MM-DD&limit=
GET /v1/directory?limit=
GET /v1/stream/events
```

`/healthz` reports `chain_id`, `indexed_height`, `tip_height` and `lag`.

```
curl -s localhost:8100/healthz
curl -s 'localhost:8100/v1/payments?payee=aether1…&since=1000&limit=20'
curl -s localhost:8100/v1/jobs/0123456789abcdef/history
curl -s localhost:8100/v1/bonds/aether1…
curl -s 'localhost:8100/v1/rollups/daily?from=2026-12-01'
curl -N localhost:8100/v1/stream/events
```

The SSE stream sends `hello`, then `block`, `payment`, `escrow`, `bond`
and `directory` events as heights commit, with a comment heartbeat every
15 s. A slow client is dropped rather than blocking the syncer.

## Archive node (sync4)

On aether-1, sync4 is a full node that keeps every block and already
serves as a public peer. Run `indexer` on that machine (or another
archive), with the node's RPC on localhost:

1. Confirm the node is caught up and `discard_abci_responses` is false
   so `/block_results` still answers for old heights.
2. Build on a workstation (`go build -o indexer ./cmd/indexer`), copy
   the binary over, never compile on a validator.
3. Start from height 1 against sync4's RPC. Backfill is sequential
   `/block` + `/block_results`; do not raise `--batch` so high that the
   node falls behind its peers.
4. Keep `--listen` on localhost or a private address. Put Caddy in
   front only if the analytics API is meant to be public.
5. The database can be rebuilt from the chain; it holds only public
   data.

Do not point the syncer at a validator, and do not turn `tx_search`
back on for this service.

## Tests

```
go test -race ./indexer/... ./cmd/indexer/...
```

The syncer tests run against a mock CometBFT JSON-RPC server: backfill,
crash/restart without duplicate payments, x402 scheme extraction,
escrow and bond indexing, and a check that every RPC method is
`status`, `block` or `block_results`.
