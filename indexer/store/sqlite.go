package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// SQLite is a WAL-mode SQLite Store.
type SQLite struct {
	db *sql.DB
}

// OpenSQLite opens path (created if missing), enables WAL, and migrates.
func OpenSQLite(path string) (*SQLite, error) {
	dsn := path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	s := &SQLite{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *SQLite) Close() error { return s.db.Close() }

func (s *SQLite) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func (s *SQLite) migrate() error {
	if _, err := s.db.Exec(schemaV1); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, SchemaVersion).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := s.db.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)`, SchemaVersion, time.Now().Unix()); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`INSERT OR IGNORE INTO sync_state(id, chain_id, height, updated_at) VALUES (1, '', 0, ?)`, time.Now().Unix())
	return err
}

func (s *SQLite) SyncState(ctx context.Context) (SyncState, error) {
	var st SyncState
	var updated int64
	err := s.db.QueryRowContext(ctx, `SELECT chain_id, height, updated_at FROM sync_state WHERE id = 1`).
		Scan(&st.ChainID, &st.Height, &updated)
	if err != nil {
		return SyncState{}, err
	}
	st.UpdatedAt = time.Unix(updated, 0).UTC()
	return st, nil
}

// ApplyBlock writes block and advances the cursor in one transaction.
func (s *SQLite) ApplyBlock(ctx context.Context, in IndexedBlock) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // commit path returns first

	var existing int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM blocks WHERE height = ?`, in.Block.Height).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		// Already indexed: still make sure the cursor is at least this height
		// so a crash between insert and cursor update cannot stall resume.
		if _, err := tx.ExecContext(ctx, `UPDATE sync_state SET chain_id = CASE WHEN chain_id = '' THEN ? ELSE chain_id END, height = MAX(height, ?), updated_at = ? WHERE id = 1`,
			in.ChainID, in.Block.Height, time.Now().Unix()); err != nil {
			return err
		}
		return tx.Commit()
	}

	var cursorChain string
	var cursorHeight int64
	if err := tx.QueryRowContext(ctx, `SELECT chain_id, height FROM sync_state WHERE id = 1`).Scan(&cursorChain, &cursorHeight); err != nil {
		return err
	}
	if cursorChain != "" && in.ChainID != "" && cursorChain != in.ChainID {
		return fmt.Errorf("database holds chain %q, block is from %q", cursorChain, in.ChainID)
	}
	if in.Block.Height != cursorHeight+1 && !(cursorHeight == 0 && in.Block.Height >= 1) {
		return fmt.Errorf("cannot apply height %d after cursor %d", in.Block.Height, cursorHeight)
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO blocks(height, hash, time, num_txs, proposer) VALUES (?, ?, ?, ?, ?)`,
		in.Block.Height, in.Block.Hash, in.Block.Time.UTC().Unix(), in.Block.NumTxs, in.Block.Proposer); err != nil {
		return err
	}
	for _, t := range in.Txs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO transactions(hash, height, idx, code, memo, msg_type, fee_payer) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			t.Hash, t.Height, t.Index, t.Code, t.Memo, t.MsgType, t.FeePayer); err != nil {
			return err
		}
	}
	for _, p := range in.Payments {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO x402_payments(tx_hash, height, timestamp, payer, payee, amount_uaeth, memo, scheme) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			p.TxHash, p.Height, p.Timestamp.UTC().Unix(), p.Payer, p.Payee, p.AmountUaeth, p.Memo, p.Scheme); err != nil {
			return err
		}
	}
	for _, e := range in.Escrows {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO escrow_events(job_id, escrow_id, event_type, actor, amount_uaeth, height, tx_hash, terms, timestamp) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			e.JobID, e.EscrowID, e.EventType, e.Actor, e.AmountUaeth, e.Height, e.TxHash, e.Terms, e.Timestamp.UTC().Unix()); err != nil {
			return err
		}
		if err := applyEscrowIndex(ctx, tx, e); err != nil {
			return err
		}
	}
	for _, b := range in.Bonds {
		if _, err := tx.ExecContext(ctx, `INSERT INTO seller_bonds(seller, escrow_id, bond_uaeth, status, updated_height) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(seller, escrow_id) DO UPDATE SET bond_uaeth = excluded.bond_uaeth, status = excluded.status, updated_height = excluded.updated_height`,
			b.Seller, b.EscrowID, b.BondUaeth, b.Status, b.UpdatedHeight); err != nil {
			return err
		}
	}
	for _, d := range in.Directory {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO directory_events(kind, announcer, url, height, tx_hash, timestamp) VALUES (?, ?, ?, ?, ?, ?)`,
			d.Kind, d.Announcer, d.URL, d.Height, d.TxHash, d.Timestamp.UTC().Unix()); err != nil {
			return err
		}
	}
	for _, j := range in.Jobs {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO job_events(job_id, event_type, actor, amount_uaeth, height, tx_hash, memo, timestamp) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			j.JobID, j.EventType, j.Actor, j.AmountUaeth, j.Height, j.TxHash, j.Memo, j.Timestamp.UTC().Unix()); err != nil {
			return err
		}
	}

	day := in.Block.Time.UTC().Format("2006-01-02")
	jobsPosted, jobsHired, bondsOpened, announces := 0, 0, 0, 0
	vol := int64(0)
	for _, j := range in.Jobs {
		if j.EventType == "job_post" {
			jobsPosted++
		}
		if j.EventType == "escrow_created" {
			jobsHired++
		}
	}
	for _, e := range in.Escrows {
		if e.EventType == "escrow_created" && strings.HasPrefix(e.Terms, "bond:") {
			bondsOpened++
		}
	}
	for _, d := range in.Directory {
		if d.Kind == "announce" {
			announces++
		}
	}
	for _, p := range in.Payments {
		vol += p.AmountUaeth
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO daily_rollups(day, blocks, transactions, payments, payment_volume_uaeth, jobs_posted, jobs_hired, bonds_opened, directory_announces)
		VALUES (?, 1, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(day) DO UPDATE SET
		  blocks = blocks + 1,
		  transactions = transactions + excluded.transactions,
		  payments = payments + excluded.payments,
		  payment_volume_uaeth = payment_volume_uaeth + excluded.payment_volume_uaeth,
		  jobs_posted = jobs_posted + excluded.jobs_posted,
		  jobs_hired = jobs_hired + excluded.jobs_hired,
		  bonds_opened = bonds_opened + excluded.bonds_opened,
		  directory_announces = directory_announces + excluded.directory_announces`,
		day, len(in.Txs), len(in.Payments), vol, jobsPosted, jobsHired, bondsOpened, announces); err != nil {
		return err
	}

	chainID := in.ChainID
	if chainID == "" {
		chainID = cursorChain
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sync_state SET chain_id = ?, height = ?, updated_at = ? WHERE id = 1`,
		chainID, in.Block.Height, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func applyEscrowIndex(ctx context.Context, tx *sql.Tx, e EscrowEvent) error {
	switch e.EventType {
	case "escrow_created":
		_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO escrow_index(escrow_id, payer, payee, terms, amount_uaeth, status, created_height) VALUES (?, ?, ?, ?, ?, 'open', ?)`,
			e.EscrowID, e.Actor, e.Payee, e.Terms, e.AmountUaeth, e.Height)
		return err
	case "escrow_released":
		_, err := tx.ExecContext(ctx, `UPDATE escrow_index SET status = 'released' WHERE escrow_id = ?`, e.EscrowID)
		return err
	case "escrow_refunded":
		_, err := tx.ExecContext(ctx, `UPDATE escrow_index SET status = 'refunded' WHERE escrow_id = ?`, e.EscrowID)
		return err
	}
	return nil
}

func (s *SQLite) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	if err := s.db.QueryRowContext(ctx, `SELECT chain_id, height FROM sync_state WHERE id = 1`).Scan(&st.ChainID, &st.IndexedHeight); err != nil {
		return Stats{}, err
	}
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM blocks`).Scan(&st.Blocks)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM transactions`).Scan(&st.Transactions)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(amount_uaeth), 0) FROM x402_payments`).Scan(&st.Payments, &st.PaymentVolumeUaeth)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM job_events WHERE event_type = 'job_post'`).Scan(&st.JobsPosted)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM job_events WHERE event_type = 'escrow_created'`).Scan(&st.JobsHired)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM seller_bonds WHERE status = 'open'`).Scan(&st.OpenBonds)
	_ = s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM (
		  SELECT announcer, url FROM directory_events d
		  WHERE kind = 'announce' AND NOT EXISTS (
		    SELECT 1 FROM directory_events x
		    WHERE x.kind = 'delist' AND x.announcer = d.announcer AND x.url = d.url AND x.height >= d.height
		  )
		  GROUP BY announcer, url
		)`).Scan(&st.DirectoryListed)
	return st, nil
}

func (s *SQLite) Payments(ctx context.Context, q PaymentQuery) (PaymentPage, error) {
	if q.Limit <= 0 {
		q.Limit = 50
	}
	if q.Limit > 100 {
		q.Limit = 100
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	where := []string{"1=1"}
	args := []any{}
	if q.Payer != "" {
		where = append(where, "payer = ?")
		args = append(args, q.Payer)
	}
	if q.Payee != "" {
		where = append(where, "payee = ?")
		args = append(args, q.Payee)
	}
	if q.Since > 0 {
		where = append(where, "height >= ?")
		args = append(args, q.Since)
	}
	if q.Until > 0 {
		where = append(where, "height <= ?")
		args = append(args, q.Until)
	}
	args = append(args, q.Limit+1, q.Offset)
	rows, err := s.db.QueryContext(ctx, `SELECT tx_hash, height, timestamp, payer, payee, amount_uaeth, memo, scheme
		FROM x402_payments WHERE `+strings.Join(where, " AND ")+` ORDER BY height DESC, id DESC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return PaymentPage{}, err
	}
	defer rows.Close()
	page := PaymentPage{Limit: q.Limit, Offset: q.Offset, Payments: []Payment{}}
	for rows.Next() {
		var p Payment
		var ts int64
		if err := rows.Scan(&p.TxHash, &p.Height, &ts, &p.Payer, &p.Payee, &p.AmountUaeth, &p.Memo, &p.Scheme); err != nil {
			return PaymentPage{}, err
		}
		p.Timestamp = time.Unix(ts, 0).UTC()
		page.Payments = append(page.Payments, p)
	}
	if err := rows.Err(); err != nil {
		return PaymentPage{}, err
	}
	if len(page.Payments) > q.Limit {
		page.More = true
		page.Payments = page.Payments[:q.Limit]
	}
	return page, nil
}

func (s *SQLite) JobHistory(ctx context.Context, jobID string) ([]JobEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT job_id, event_type, actor, amount_uaeth, height, tx_hash, memo, timestamp
		FROM job_events WHERE job_id = ? ORDER BY height ASC, id ASC`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JobEvent{}
	for rows.Next() {
		var e JobEvent
		var ts int64
		if err := rows.Scan(&e.JobID, &e.EventType, &e.Actor, &e.AmountUaeth, &e.Height, &e.TxHash, &e.Memo, &ts); err != nil {
			return nil, err
		}
		e.Timestamp = time.Unix(ts, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *SQLite) Bonds(ctx context.Context, seller string) ([]Bond, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seller, escrow_id, bond_uaeth, status, updated_height FROM seller_bonds WHERE seller = ? ORDER BY escrow_id ASC`, seller)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Bond{}
	for rows.Next() {
		var b Bond
		if err := rows.Scan(&b.Seller, &b.EscrowID, &b.BondUaeth, &b.Status, &b.UpdatedHeight); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *SQLite) DailyRollups(ctx context.Context, fromDay, toDay string, limit int) ([]DailyRollup, error) {
	if limit <= 0 || limit > 366 {
		limit = 90
	}
	where := []string{"1=1"}
	args := []any{}
	if fromDay != "" {
		where = append(where, "day >= ?")
		args = append(args, fromDay)
	}
	if toDay != "" {
		where = append(where, "day <= ?")
		args = append(args, toDay)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, `SELECT day, blocks, transactions, payments, payment_volume_uaeth, jobs_posted, jobs_hired, bonds_opened, directory_announces
		FROM daily_rollups WHERE `+strings.Join(where, " AND ")+` ORDER BY day DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DailyRollup{}
	for rows.Next() {
		var r DailyRollup
		if err := rows.Scan(&r.Day, &r.Blocks, &r.Transactions, &r.Payments, &r.PaymentVolumeUaeth, &r.JobsPosted, &r.JobsHired, &r.BondsOpened, &r.DirectoryAnnounces); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLite) Directory(ctx context.Context, limit int) ([]DirectoryEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT kind, announcer, url, height, tx_hash, timestamp FROM directory_events ORDER BY height DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DirectoryEvent{}
	for rows.Next() {
		var d DirectoryEvent
		var ts int64
		if err := rows.Scan(&d.Kind, &d.Announcer, &d.URL, &d.Height, &d.TxHash, &ts); err != nil {
			return nil, err
		}
		d.Timestamp = time.Unix(ts, 0).UTC()
		out = append(out, d)
	}
	return out, rows.Err()
}

// LookupEscrow returns the stored escrow row, used by the extractor's
// follow-up bond accounting when a later event omits terms.
func (s *SQLite) LookupEscrow(ctx context.Context, id uint64) (payer, payee, terms, status string, amount int64, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT payer, payee, terms, status, amount_uaeth FROM escrow_index WHERE escrow_id = ?`, id).
		Scan(&payer, &payee, &terms, &status, &amount)
	if err == sql.ErrNoRows {
		return "", "", "", "", 0, false, nil
	}
	if err != nil {
		return "", "", "", "", 0, false, err
	}
	return payer, payee, terms, status, amount, true, nil
}

// LookupBond returns the current bond row for seller+escrow.
func (s *SQLite) LookupBond(ctx context.Context, seller string, escrowID uint64) (Bond, bool, error) {
	var b Bond
	err := s.db.QueryRowContext(ctx, `SELECT seller, escrow_id, bond_uaeth, status, updated_height FROM seller_bonds WHERE seller = ? AND escrow_id = ?`, seller, escrowID).
		Scan(&b.Seller, &b.EscrowID, &b.BondUaeth, &b.Status, &b.UpdatedHeight)
	if err == sql.ErrNoRows {
		return Bond{}, false, nil
	}
	if err != nil {
		return Bond{}, false, err
	}
	return b, true, nil
}
