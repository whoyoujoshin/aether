/*
  Aether history database: CometBFT v0.38's PostgreSQL event-sink schema
  (state/indexer/sink/psql/schema.sql) with two changes, plus historyd's own
  tables. Install it once into an empty database:

    historyd schema | psql -d aether_history

  Changes from the stock schema:
  - attributes has no UNIQUE (event_id, key). The sink writes a block's
    transactions one database transaction each; an event carrying the same key
    twice would fail that transaction and the sink would skip the transaction
    silently. Without the constraint both attributes are kept, as the kv index
    keeps them.
  - The indexes searches need (the stock schema has none on values).
*/

-- ---- CometBFT event sink (written by aetherd with [tx_index] indexer = "psql") ----

CREATE TABLE blocks (
  rowid      BIGSERIAL PRIMARY KEY,
  height     BIGINT NOT NULL,
  chain_id   VARCHAR NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  UNIQUE (height, chain_id)
);
CREATE INDEX idx_blocks_height_chain ON blocks(height, chain_id);

CREATE TABLE tx_results (
  rowid      BIGSERIAL PRIMARY KEY,
  block_id   BIGINT NOT NULL REFERENCES blocks(rowid),
  index      INTEGER NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  tx_hash    VARCHAR NOT NULL,
  tx_result  BYTEA NOT NULL,
  UNIQUE (block_id, index)
);

CREATE TABLE events (
  rowid    BIGSERIAL PRIMARY KEY,
  block_id BIGINT NOT NULL REFERENCES blocks(rowid),
  tx_id    BIGINT NULL REFERENCES tx_results(rowid),
  type     VARCHAR NOT NULL
);

CREATE TABLE attributes (
   event_id      BIGINT NOT NULL REFERENCES events(rowid),
   key           VARCHAR NOT NULL,
   composite_key VARCHAR NOT NULL,
   value         VARCHAR NULL
);

CREATE VIEW event_attributes AS
  SELECT block_id, tx_id, type, key, composite_key, value
  FROM events LEFT JOIN attributes ON (events.rowid = attributes.event_id);

CREATE VIEW block_events AS
  SELECT blocks.rowid as block_id, height, chain_id, type, key, composite_key, value
  FROM blocks JOIN event_attributes ON (blocks.rowid = event_attributes.block_id)
  WHERE event_attributes.tx_id IS NULL;

CREATE VIEW tx_events AS
  SELECT height, index, chain_id, type, key, composite_key, value, tx_results.created_at
  FROM blocks JOIN tx_results ON (blocks.rowid = tx_results.block_id)
  JOIN event_attributes ON (tx_results.rowid = event_attributes.tx_id)
  WHERE event_attributes.tx_id IS NOT NULL;

-- ---- Indexes for historyd's searches ----

-- Only the first 256 characters of a value: a B-tree entry can't exceed about
-- 2.7 kB, and every signed transaction carries tx.signature, 3,228 characters
-- for an ML-DSA-44 signature. With the whole value indexed, the sink's insert
-- would fail and lose almost every transaction. Searches compare the prefix
-- through this index, then the whole value.
CREATE INDEX attr_key_value ON attributes (composite_key, left(value, 256));
CREATE INDEX attr_event     ON attributes (event_id);
CREATE INDEX events_tx      ON events (tx_id);
CREATE INDEX events_block   ON events (block_id);
CREATE INDEX txr_hash       ON tx_results (tx_hash);

-- CONTAINS searches, only on the keys historyd allows them for.
CREATE EXTENSION IF NOT EXISTS pg_trgm;
CREATE INDEX attr_contains_trgm ON attributes USING gin (value gin_trgm_ops)
  WHERE composite_key IN ('escrow_created.terms', 'escrow_bond_taken.seller');

-- ---- historyd's own tables ----

-- One row per block historyd has checked: its header time (the sink's
-- created_at is when the row was written, not the block's time) and the
-- number of transactions the block carries.
CREATE TABLE history_blocks (
  height  BIGINT PRIMARY KEY,
  time    TIMESTAMPTZ NOT NULL,
  num_txs INTEGER NOT NULL
);

-- Heights whose rows don't match the chain (a missing block row, or fewer
-- tx_results than the block's transactions). historyd answers Unavailable
-- while any row is here, and repairs them from the local node.
CREATE TABLE history_gaps (
  height   BIGINT PRIMARY KEY,
  found_at TIMESTAMPTZ NOT NULL,
  reason   VARCHAR NOT NULL
);
