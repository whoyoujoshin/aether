package store

// SchemaVersion is the latest SQLite migration this package applies.
const SchemaVersion = 1

const schemaV1 = `
CREATE TABLE IF NOT EXISTS schema_migrations (
  version    INTEGER PRIMARY KEY,
  applied_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sync_state (
  id         INTEGER PRIMARY KEY CHECK (id = 1),
  chain_id   TEXT    NOT NULL,
  height     INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS blocks (
  height   INTEGER PRIMARY KEY,
  hash     TEXT    NOT NULL,
  time     INTEGER NOT NULL,
  num_txs  INTEGER NOT NULL,
  proposer TEXT    NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS transactions (
  hash      TEXT    PRIMARY KEY,
  height    INTEGER NOT NULL,
  idx       INTEGER NOT NULL,
  code      INTEGER NOT NULL,
  memo      TEXT    NOT NULL DEFAULT '',
  msg_type  TEXT    NOT NULL DEFAULT '',
  fee_payer TEXT    NOT NULL DEFAULT '',
  UNIQUE (height, idx)
);
CREATE INDEX IF NOT EXISTS transactions_height ON transactions(height);

CREATE TABLE IF NOT EXISTS x402_payments (
  id           INTEGER PRIMARY KEY,
  tx_hash      TEXT    NOT NULL,
  height       INTEGER NOT NULL,
  timestamp    INTEGER NOT NULL,
  payer        TEXT    NOT NULL,
  payee        TEXT    NOT NULL,
  amount_uaeth INTEGER NOT NULL,
  memo         TEXT    NOT NULL DEFAULT '',
  scheme       TEXT    NOT NULL,
  UNIQUE (tx_hash, payer, payee, amount_uaeth, memo)
);
CREATE INDEX IF NOT EXISTS x402_payments_payer  ON x402_payments(payer, height);
CREATE INDEX IF NOT EXISTS x402_payments_payee  ON x402_payments(payee, height);
CREATE INDEX IF NOT EXISTS x402_payments_height ON x402_payments(height);

CREATE TABLE IF NOT EXISTS escrow_index (
  escrow_id     INTEGER PRIMARY KEY,
  payer         TEXT    NOT NULL,
  payee         TEXT    NOT NULL,
  terms         TEXT    NOT NULL DEFAULT '',
  amount_uaeth  INTEGER NOT NULL,
  status        TEXT    NOT NULL,
  created_height INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS escrow_events (
  id           INTEGER PRIMARY KEY,
  job_id       TEXT    NOT NULL DEFAULT '',
  escrow_id    INTEGER NOT NULL DEFAULT 0,
  event_type   TEXT    NOT NULL,
  actor        TEXT    NOT NULL DEFAULT '',
  amount_uaeth INTEGER NOT NULL DEFAULT 0,
  height       INTEGER NOT NULL,
  tx_hash      TEXT    NOT NULL DEFAULT '',
  terms        TEXT    NOT NULL DEFAULT '',
  timestamp    INTEGER NOT NULL,
  UNIQUE (height, tx_hash, event_type, escrow_id, job_id, actor)
);
CREATE INDEX IF NOT EXISTS escrow_events_job    ON escrow_events(job_id, height);
CREATE INDEX IF NOT EXISTS escrow_events_height ON escrow_events(height);

CREATE TABLE IF NOT EXISTS job_events (
  id           INTEGER PRIMARY KEY,
  job_id       TEXT    NOT NULL,
  event_type   TEXT    NOT NULL,
  actor        TEXT    NOT NULL DEFAULT '',
  amount_uaeth INTEGER NOT NULL DEFAULT 0,
  height       INTEGER NOT NULL,
  tx_hash      TEXT    NOT NULL DEFAULT '',
  memo         TEXT    NOT NULL DEFAULT '',
  timestamp    INTEGER NOT NULL,
  UNIQUE (height, tx_hash, event_type, job_id, actor)
);
CREATE INDEX IF NOT EXISTS job_events_job ON job_events(job_id, height);

CREATE TABLE IF NOT EXISTS seller_bonds (
  seller         TEXT    NOT NULL,
  escrow_id      INTEGER NOT NULL,
  bond_uaeth     INTEGER NOT NULL,
  status         TEXT    NOT NULL,
  updated_height INTEGER NOT NULL,
  PRIMARY KEY (seller, escrow_id)
);
CREATE INDEX IF NOT EXISTS seller_bonds_seller ON seller_bonds(seller);

CREATE TABLE IF NOT EXISTS directory_events (
  id        INTEGER PRIMARY KEY,
  kind      TEXT    NOT NULL,
  announcer TEXT    NOT NULL,
  url       TEXT    NOT NULL,
  height    INTEGER NOT NULL,
  tx_hash   TEXT    NOT NULL,
  timestamp INTEGER NOT NULL,
  UNIQUE (tx_hash, kind, announcer, url)
);
CREATE INDEX IF NOT EXISTS directory_events_announcer ON directory_events(announcer, height);

CREATE TABLE IF NOT EXISTS daily_rollups (
  day                  TEXT    PRIMARY KEY,
  blocks               INTEGER NOT NULL DEFAULT 0,
  transactions         INTEGER NOT NULL DEFAULT 0,
  payments             INTEGER NOT NULL DEFAULT 0,
  payment_volume_uaeth INTEGER NOT NULL DEFAULT 0,
  jobs_posted          INTEGER NOT NULL DEFAULT 0,
  jobs_hired           INTEGER NOT NULL DEFAULT 0,
  bonds_opened         INTEGER NOT NULL DEFAULT 0,
  directory_announces  INTEGER NOT NULL DEFAULT 0
);
`
