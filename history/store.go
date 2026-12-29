package history

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	_ "github.com/lib/pq" // the driver CometBFT's psql sink uses
)

// Store reads (and, for historyd's own tables, writes) the history database.
type Store struct {
	db      *sql.DB
	chainID string
	// Timeout bounds each search (Postgres statement_timeout).
	Timeout time.Duration
	// MaxPageBytes bounds the stored results one search may load (0: no
	// bound). A page past it is refused with ErrPageTooLarge once it holds
	// more than one row; a single row is always served.
	MaxPageBytes int64
}

// DefaultMaxPageBytes is MaxPageBytes unless set: several times a full page of
// ordinary transactions (a few kilobytes each), far under what megabyte
// transactions would add up to.
const DefaultMaxPageBytes = 8 << 20

// ErrPageTooLarge: the page's results are larger than MaxPageBytes. A smaller
// limit gets through.
var ErrPageTooLarge = errors.New("history: page too large")

// Open connects to the database named by a lib/pq connection string, e.g.
// "host=/var/run/postgresql dbname=aether_history user=aether sslmode=disable".
func Open(conn, chainID string) (*Store, error) {
	db, err := sql.Open("postgres", conn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(8)
	db.SetConnMaxIdleTime(5 * time.Minute)
	return &Store{db: db, chainID: chainID, Timeout: 5 * time.Second, MaxPageBytes: DefaultMaxPageBytes}, nil
}

// NewStore wraps an open database (tests).
func NewStore(db *sql.DB, chainID string) *Store {
	return &Store{db: db, chainID: chainID, Timeout: 5 * time.Second, MaxPageBytes: DefaultMaxPageBytes}
}

func (s *Store) Close() error { return s.db.Close() }

// Ping checks the connection.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Row is one stored transaction result.
type Row struct {
	Height int64
	Index  uint32
	Result []byte // protobuf abci.TxResult
}

// Search runs a plan, returning at most limit rows from offset and whether more
// follow.
func (s *Store) Search(ctx context.Context, p Plan, desc bool, limit, offset int) ([]Row, bool, error) {
	if p.Empty() {
		return nil, false, nil
	}
	q, args := sqlFor(p, s.chainID, desc, limit, offset)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback() //nolint:errcheck // read-only
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", s.Timeout.Milliseconds())); err != nil {
		return nil, false, err
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []Row
	var size int64
	for rows.Next() {
		var r Row
		var idx int64
		if err := rows.Scan(&r.Height, &idx, &r.Result); err != nil {
			return nil, false, err
		}
		r.Index = uint32(idx)
		// The extra row (limit+1) only says more follow; it isn't served.
		if len(out) < limit {
			size += int64(len(r.Result))
			if s.MaxPageBytes > 0 && size > s.MaxPageBytes && len(out) > 0 {
				return nil, false, ErrPageTooLarge
			}
		} else {
			r.Result = nil
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, nil
}

// BlockTimes returns the header times historyd has recorded for heights.
func (s *Store) BlockTimes(ctx context.Context, heights []int64) (map[int64]time.Time, error) {
	out := make(map[int64]time.Time, len(heights))
	if len(heights) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT height, time FROM history_blocks WHERE height = ANY($1)`, int64Array(heights))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h int64
		var t time.Time
		if err := rows.Scan(&h, &t); err != nil {
			return nil, err
		}
		out[h] = t.UTC()
	}
	return out, rows.Err()
}

// PutTxResult replaces a stored transaction's result bytes (the follower's
// repair of a transaction whose events the sink couldn't store as they are).
func (s *Store) PutTxResult(ctx context.Context, height int64, index uint32, result []byte) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tx_results SET tx_result = $4 WHERE index = $3
AND block_id = (SELECT rowid FROM blocks WHERE height = $2 AND chain_id = $1)`, s.chainID, height, int64(index), result)
	return err
}

// BlockInfo is a block's header time and transaction count, from the chain.
type BlockInfo struct {
	Height int64
	Time   time.Time
	NumTxs int
}

// PutBlocks records checked blocks.
func (s *Store) PutBlocks(ctx context.Context, bs []BlockInfo) error {
	if len(bs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // committed below
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO history_blocks (height, time, num_txs) VALUES ($1, $2, $3)
ON CONFLICT (height) DO UPDATE SET time = EXCLUDED.time, num_txs = EXCLUDED.num_txs`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, b := range bs {
		if _, err := stmt.ExecContext(ctx, b.Height, b.Time.UTC(), b.NumTxs); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CheckedThrough is the highest height historyd has checked (0 if none).
func (s *Store) CheckedThrough(ctx context.Context) (int64, error) {
	var h sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT max(height) FROM history_blocks`).Scan(&h)
	return h.Int64, err
}

// IndexedCounts reports, for heights lo..hi, which blocks the sink wrote and
// how many transactions it wrote for each.
func (s *Store) IndexedCounts(ctx context.Context, lo, hi int64) (map[int64]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT b.height, count(t.rowid) FROM blocks b LEFT JOIN tx_results t ON t.block_id = b.rowid
WHERE b.chain_id = $1 AND b.height BETWEEN $2 AND $3 GROUP BY b.height`, s.chainID, lo, hi)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var h int64
		var n int
		if err := rows.Scan(&h, &n); err != nil {
			return nil, err
		}
		out[h] = n
	}
	return out, rows.Err()
}

// AddGap records a height whose rows don't match the chain.
func (s *Store) AddGap(ctx context.Context, height int64, reason string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO history_gaps (height, found_at, reason) VALUES ($1, now(), $2)
ON CONFLICT (height) DO UPDATE SET reason = EXCLUDED.reason`, height, reason)
	return err
}

// ClearGap removes a repaired height.
func (s *Store) ClearGap(ctx context.Context, height int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM history_gaps WHERE height = $1`, height)
	return err
}

// Gaps lists recorded gaps, lowest first.
func (s *Store) Gaps(ctx context.Context, max int) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT height FROM history_gaps ORDER BY height LIMIT $1`, max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var h int64
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// GapCount is the number of recorded gaps.
func (s *Store) GapCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM history_gaps`).Scan(&n)
	return n, err
}

// Size is the database's size on disk in bytes.
func (s *Store) Size(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT pg_database_size(current_database())`).Scan(&n)
	return n, err
}

// int64Array formats heights as a Postgres array literal for = ANY($1).
type int64Array []int64

func (a int64Array) Value() (driver.Value, error) {
	b := []byte{'{'}
	for i, v := range a {
		if i > 0 {
			b = append(b, ',')
		}
		b = fmt.Appendf(b, "%d", v)
	}
	return string(append(b, '}')), nil
}
