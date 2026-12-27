package x402gateway

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store is the SQLite ledger: accounts, API keys, endpoints, calls,
// redeemed payments and signed-challenge nonces.
type Store struct {
	db  *sql.DB
	key []byte
}

func OpenStore(path string, secret []byte) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, key: secret}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Ping() error {
	return s.db.Ping()
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS accounts (
  id TEXT PRIMARY KEY,
  created_at INTEGER NOT NULL,
  pay_to_aeth TEXT NOT NULL DEFAULT '',
  pay_to_base TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS accounts_pay_to_aeth
  ON accounts(pay_to_aeth) WHERE pay_to_aeth != '';
CREATE TABLE IF NOT EXISTS api_keys (
  hash TEXT PRIMARY KEY,
  account_id TEXT NOT NULL,
  prefix TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  revoked_at INTEGER NOT NULL DEFAULT 0,
  FOREIGN KEY(account_id) REFERENCES accounts(id)
);
CREATE TABLE IF NOT EXISTS sessions (
  hash TEXT PRIMARY KEY,
  account_id TEXT NOT NULL,
  expires_at INTEGER NOT NULL,
  FOREIGN KEY(account_id) REFERENCES accounts(id)
);
CREATE TABLE IF NOT EXISTS challenges (
  nonce TEXT PRIMARY KEY,
  address TEXT NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS endpoints (
  id TEXT PRIMARY KEY,
  account_id TEXT NOT NULL,
  slug TEXT NOT NULL UNIQUE,
  title TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL,
  upstream_url TEXT NOT NULL,
  methods TEXT NOT NULL,
  pay_to_aeth TEXT NOT NULL DEFAULT '',
  pay_to_base TEXT NOT NULL DEFAULT '',
  price_uaeth INTEGER NOT NULL DEFAULT 0,
  price_usdc INTEGER NOT NULL DEFAULT 0,
  auth_header TEXT NOT NULL DEFAULT '',
  auth_value BLOB,
  timeout_ms INTEGER NOT NULL,
  rate_limit INTEGER NOT NULL,
  status TEXT NOT NULL,
  invoice_key BLOB NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  FOREIGN KEY(account_id) REFERENCES accounts(id)
);
CREATE TABLE IF NOT EXISTS calls (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  endpoint_id TEXT NOT NULL,
  slug TEXT NOT NULL,
  at INTEGER NOT NULL,
  method TEXT NOT NULL,
  path TEXT NOT NULL,
  status INTEGER NOT NULL,
  latency_ms INTEGER NOT NULL,
  paid INTEGER NOT NULL,
  rail TEXT NOT NULL DEFAULT '',
  payer TEXT NOT NULL DEFAULT '',
  tx_hash TEXT NOT NULL DEFAULT '',
  amount TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS calls_endpoint_at ON calls(endpoint_id, at);
CREATE TABLE IF NOT EXISTS redeemed (
  id TEXT PRIMARY KEY,
  until INTEGER NOT NULL
);
`)
	return err
}

func (s *Store) CreateAccount(payTo string) (Account, string, error) {
	id, err := randomToken(8)
	if err != nil {
		return Account{}, "", err
	}
	plain, prefix, hash, err := newAPIKey()
	if err != nil {
		return Account{}, "", err
	}
	now := time.Now().UTC()
	tx, err := s.db.Begin()
	if err != nil {
		return Account{}, "", err
	}
	defer func() { _ = tx.Rollback() }()
	if payTo == "" {
		return Account{}, "", fmt.Errorf("pay_to_aeth is required")
	}
	if _, err := tx.Exec(`INSERT INTO accounts(id, created_at, pay_to_aeth) VALUES(?,?,?)`, id, now.Unix(), payTo); err != nil {
		return Account{}, "", err
	}
	if _, err := tx.Exec(`INSERT INTO api_keys(hash, account_id, prefix, created_at) VALUES(?,?,?,?)`, hash, id, prefix, now.Unix()); err != nil {
		return Account{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return Account{}, "", err
	}
	return Account{ID: id, CreatedAt: now, PayToAETH: payTo}, plain, nil
}

func scanAccount(scanner interface{ Scan(dest ...any) error }) (Account, error) {
	var a Account
	var created int64
	if err := scanner.Scan(&a.ID, &created, &a.PayToAETH, &a.PayToBase); err != nil {
		return Account{}, err
	}
	a.CreatedAt = time.Unix(created, 0).UTC()
	return a, nil
}

func (s *Store) AccountByKeyHash(hash string) (Account, error) {
	return scanAccount(s.db.QueryRow(`
SELECT a.id, a.created_at, a.pay_to_aeth, a.pay_to_base
FROM api_keys k JOIN accounts a ON a.id = k.account_id
WHERE k.hash = ? AND k.revoked_at = 0`, hash))
}

func (s *Store) AccountBySessionHash(hash string, now time.Time) (Account, error) {
	return scanAccount(s.db.QueryRow(`
SELECT a.id, a.created_at, a.pay_to_aeth, a.pay_to_base
FROM sessions s JOIN accounts a ON a.id = s.account_id
WHERE s.hash = ? AND s.expires_at > ?`, hash, now.Unix()))
}

func (s *Store) AccountByID(id string) (Account, error) {
	return scanAccount(s.db.QueryRow(`SELECT id, created_at, pay_to_aeth, pay_to_base FROM accounts WHERE id = ?`, id))
}

func (s *Store) AccountByPayTo(addr string) (Account, error) {
	return scanAccount(s.db.QueryRow(`SELECT id, created_at, pay_to_aeth, pay_to_base FROM accounts WHERE pay_to_aeth = ?`, addr))
}

func (s *Store) SetPayToBase(accountID, payTo string) error {
	_, err := s.db.Exec(`UPDATE accounts SET pay_to_base = ? WHERE id = ?`, payTo, accountID)
	return err
}

func (s *Store) RotateKey(accountID string) (string, error) {
	plain, prefix, hash, err := newAPIKey()
	if err != nil {
		return "", err
	}
	now := time.Now().UTC().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE api_keys SET revoked_at = ? WHERE account_id = ? AND revoked_at = 0`, now, accountID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO api_keys(hash, account_id, prefix, created_at) VALUES(?,?,?,?)`, hash, accountID, prefix, now); err != nil {
		return "", err
	}
	return plain, tx.Commit()
}

func (s *Store) PutChallenge(nonce, address string, until time.Time) error {
	_, err := s.db.Exec(`INSERT INTO challenges(nonce, address, expires_at) VALUES(?,?,?)`, nonce, address, until.Unix())
	return err
}

func (s *Store) TakeChallenge(nonce, address string, now time.Time) (time.Time, error) {
	var exp int64
	err := s.db.QueryRow(`SELECT expires_at FROM challenges WHERE nonce = ? AND address = ? AND expires_at > ?`, nonce, address, now.Unix()).Scan(&exp)
	if err != nil {
		return time.Time{}, fmt.Errorf("challenge expired or unknown")
	}
	res, err := s.db.Exec(`DELETE FROM challenges WHERE nonce = ? AND address = ? AND expires_at > ?`, nonce, address, now.Unix())
	if err != nil {
		return time.Time{}, err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return time.Time{}, fmt.Errorf("challenge expired or unknown")
	}
	return time.Unix(exp, 0).UTC(), nil
}

func (s *Store) Prune(now time.Time, callRetention time.Duration) error {
	if _, err := s.db.Exec(`DELETE FROM challenges WHERE expires_at <= ?`, now.Unix()); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now.Unix()); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM redeemed WHERE until < ? AND id NOT LIKE 'exact:%' AND id NOT LIKE 'served-tx:%'`, now.Unix()); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM calls WHERE at < ?`, now.Add(-callRetention).Unix())
	return err
}

func (s *Store) PutSession(accountID, hash string, until time.Time) error {
	_, err := s.db.Exec(`INSERT INTO sessions(hash, account_id, expires_at) VALUES(?,?,?)`, hash, accountID, until.Unix())
	return err
}

func (s *Store) InsertEndpoint(ep Endpoint) error {
	methods, _ := json.Marshal(ep.Methods)
	enc, err := encrypt(s.key, []byte(ep.AuthValue))
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`
INSERT INTO endpoints(id, account_id, slug, title, description, kind, upstream_url, methods,
  pay_to_aeth, pay_to_base, price_uaeth, price_usdc, auth_header, auth_value, timeout_ms, rate_limit,
  status, invoice_key, created_at, updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		ep.ID, ep.AccountID, ep.Slug, ep.Title, ep.Description, ep.Kind, ep.UpstreamURL, string(methods),
		ep.PayToAETH, ep.PayToBase, ep.PriceUAETH, ep.PriceUSDC, ep.AuthHeader, enc, ep.TimeoutMS, ep.RateLimit,
		ep.Status, ep.InvoiceKey, ep.CreatedAt.Unix(), ep.UpdatedAt.Unix())
	return err
}

func (s *Store) UpdateEndpoint(ep Endpoint) error {
	methods, _ := json.Marshal(ep.Methods)
	enc, err := encrypt(s.key, []byte(ep.AuthValue))
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`
UPDATE endpoints SET title=?, description=?, kind=?, upstream_url=?, methods=?,
  pay_to_aeth=?, pay_to_base=?, price_uaeth=?, price_usdc=?, auth_header=?, auth_value=?,
  timeout_ms=?, rate_limit=?, status=?, updated_at=?
WHERE id=?`,
		ep.Title, ep.Description, ep.Kind, ep.UpstreamURL, string(methods),
		ep.PayToAETH, ep.PayToBase, ep.PriceUAETH, ep.PriceUSDC, ep.AuthHeader, enc,
		ep.TimeoutMS, ep.RateLimit, ep.Status, ep.UpdatedAt.Unix(), ep.ID)
	return err
}

func (s *Store) scanEndpoint(scanner interface{ Scan(dest ...any) error }) (Endpoint, error) {
	var ep Endpoint
	var methods string
	var authBlob []byte
	var created, updated int64
	err := scanner.Scan(&ep.ID, &ep.AccountID, &ep.Slug, &ep.Title, &ep.Description, &ep.Kind, &ep.UpstreamURL, &methods,
		&ep.PayToAETH, &ep.PayToBase, &ep.PriceUAETH, &ep.PriceUSDC, &ep.AuthHeader, &authBlob, &ep.TimeoutMS, &ep.RateLimit,
		&ep.Status, &ep.InvoiceKey, &created, &updated)
	if err != nil {
		return Endpoint{}, err
	}
	_ = json.Unmarshal([]byte(methods), &ep.Methods)
	plain, err := decrypt(s.key, authBlob)
	if err != nil {
		return Endpoint{}, err
	}
	ep.AuthValue = string(plain)
	ep.AuthSet = ep.AuthHeader != "" && ep.AuthValue != ""
	ep.CreatedAt = time.Unix(created, 0).UTC()
	ep.UpdatedAt = time.Unix(updated, 0).UTC()
	return ep, nil
}

const endpointCols = `id, account_id, slug, title, description, kind, upstream_url, methods,
  pay_to_aeth, pay_to_base, price_uaeth, price_usdc, auth_header, auth_value, timeout_ms, rate_limit,
  status, invoice_key, created_at, updated_at`

func (s *Store) EndpointBySlug(slug string) (Endpoint, error) {
	return s.scanEndpoint(s.db.QueryRow(`SELECT `+endpointCols+` FROM endpoints WHERE slug = ?`, slug))
}

func (s *Store) EndpointByID(id string) (Endpoint, error) {
	return s.scanEndpoint(s.db.QueryRow(`SELECT `+endpointCols+` FROM endpoints WHERE id = ?`, id))
}

func (s *Store) ListEndpoints(accountID string) ([]Endpoint, error) {
	q := `SELECT ` + endpointCols + ` FROM endpoints`
	args := []any{}
	if accountID != "" {
		q += ` WHERE account_id = ?`
		args = append(args, accountID)
	}
	q += ` ORDER BY created_at DESC`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Endpoint
	for rows.Next() {
		ep, err := s.scanEndpoint(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ep)
	}
	return out, rows.Err()
}

func (s *Store) ListActive() ([]Endpoint, error) {
	return s.listActive(true)
}

// ListActivePublic is the catalog listing: it does not decrypt upstream
// auth values, so a public catalog request never loads those secrets.
func (s *Store) ListActivePublic() ([]Endpoint, error) {
	return s.listActive(false)
}

func (s *Store) listActive(decryptAuth bool) ([]Endpoint, error) {
	rows, err := s.db.Query(`SELECT `+endpointCols+` FROM endpoints WHERE status = ? ORDER BY slug`, StatusActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Endpoint
	for rows.Next() {
		var ep Endpoint
		if decryptAuth {
			ep, err = s.scanEndpoint(rows)
		} else {
			ep, err = scanPublicEndpoint(rows)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, ep)
	}
	return out, rows.Err()
}

func scanPublicEndpoint(scanner interface{ Scan(dest ...any) error }) (Endpoint, error) {
	var ep Endpoint
	var methods string
	var authBlob []byte
	var created, updated int64
	err := scanner.Scan(&ep.ID, &ep.AccountID, &ep.Slug, &ep.Title, &ep.Description, &ep.Kind, &ep.UpstreamURL, &methods,
		&ep.PayToAETH, &ep.PayToBase, &ep.PriceUAETH, &ep.PriceUSDC, &ep.AuthHeader, &authBlob, &ep.TimeoutMS, &ep.RateLimit,
		&ep.Status, &ep.InvoiceKey, &created, &updated)
	if err != nil {
		return Endpoint{}, err
	}
	_ = json.Unmarshal([]byte(methods), &ep.Methods)
	ep.AuthSet = ep.AuthHeader != "" && len(authBlob) > 0
	ep.CreatedAt = time.Unix(created, 0).UTC()
	ep.UpdatedAt = time.Unix(updated, 0).UTC()
	return ep, nil
}

func (s *Store) CountEndpoints(accountID string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM endpoints WHERE account_id = ?`, accountID).Scan(&n)
	return n, err
}

func (s *Store) DeleteEndpoint(id string) error {
	_, err := s.db.Exec(`DELETE FROM endpoints WHERE id = ?`, id)
	return err
}

func (s *Store) RecordCall(c Call) error {
	paid := 0
	if c.Paid {
		paid = 1
	}
	_, err := s.db.Exec(`
INSERT INTO calls(endpoint_id, slug, at, method, path, status, latency_ms, paid, rail, payer, tx_hash, amount, error)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.EndpointID, c.Slug, c.At.Unix(), c.Method, c.Path, c.Status, c.LatencyMS, paid, c.Rail, c.Payer, c.TxHash, c.Amount, c.Error)
	return err
}

func windowStart(window string, now time.Time) time.Time {
	switch window {
	case Window7d:
		return now.Add(-7 * 24 * time.Hour)
	case Window30d:
		return now.Add(-30 * 24 * time.Hour)
	case WindowAll:
		// Stats replaces this with the endpoint's creation time, or
		// returns an empty series when the endpoint has no calls.
		return now
	default:
		return now.Add(-24 * time.Hour)
	}
}

func (s *Store) Stats(endpointID, window string, now time.Time) (Stats, error) {
	start := windowStart(window, now)
	st := Stats{Window: window, Revenue: map[string]int64{}, Series: []StatsBucket{}}
	if window == WindowAll {
		allStart, empty, err := s.allWindowStart(endpointID, now)
		if err != nil {
			return st, err
		}
		if empty {
			return st, nil
		}
		start = allStart
	}
	err := s.db.QueryRow(`
SELECT COUNT(*),
       COALESCE(SUM(CASE WHEN status = 402 THEN 1 ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN paid = 1 THEN 1 ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN status >= 500 THEN 1 ELSE 0 END), 0)
FROM calls WHERE endpoint_id = ? AND at >= ?`, endpointID, start.Unix()).
		Scan(&st.Calls, &st.Challenges, &st.Paid, &st.Failed)
	if err != nil {
		return st, err
	}
	rows, err := s.db.Query(`SELECT rail, amount FROM calls WHERE endpoint_id = ? AND at >= ? AND paid = 1`, endpointID, start.Unix())
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var rail, amount string
		if err := rows.Scan(&rail, &amount); err != nil {
			return st, err
		}
		var n int64
		fmt.Sscan(amount, &n)
		if rail == "" {
			rail = RailAETH
		}
		st.Revenue[rail] += n
	}
	if err := rows.Err(); err != nil {
		return st, err
	}
	st.Series, err = s.series(endpointID, window, start, now)
	if st.Series == nil {
		st.Series = []StatsBucket{}
	}
	return st, err
}

// allWindowStart is the first instant window=all covers: the endpoint's
// creation time, or the first recorded call if that is earlier. empty is
// true when the endpoint has no calls, so the series stays empty instead
// of filling daily buckets from the Unix epoch.
func (s *Store) allWindowStart(endpointID string, now time.Time) (start time.Time, empty bool, err error) {
	var first sql.NullInt64
	if err := s.db.QueryRow(`SELECT MIN(at) FROM calls WHERE endpoint_id = ?`, endpointID).Scan(&first); err != nil {
		return time.Time{}, false, err
	}
	if !first.Valid {
		return now, true, nil
	}
	start = time.Unix(first.Int64, 0).UTC()
	ep, err := s.EndpointByID(endpointID)
	if err != nil {
		return start, false, nil
	}
	if !ep.CreatedAt.IsZero() && ep.CreatedAt.Before(start) {
		start = ep.CreatedAt.UTC()
	}
	return start, false, nil
}

func (s *Store) series(endpointID, window string, start, now time.Time) ([]StatsBucket, error) {
	step := time.Hour
	switch window {
	case Window7d:
		step = 6 * time.Hour
	case Window30d, WindowAll:
		step = 24 * time.Hour
	}
	rows, err := s.db.Query(`SELECT at, paid FROM calls WHERE endpoint_id = ? AND at >= ? ORDER BY at`, endpointID, start.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	buckets := map[int64]*StatsBucket{}
	var order []int64
	for t := start.Truncate(step); !t.After(now); t = t.Add(step) {
		k := t.Unix()
		buckets[k] = &StatsBucket{At: t.UTC()}
		order = append(order, k)
	}
	for rows.Next() {
		var at int64
		var paid int
		if err := rows.Scan(&at, &paid); err != nil {
			return nil, err
		}
		k := time.Unix(at, 0).UTC().Truncate(step).Unix()
		b := buckets[k]
		if b == nil {
			b = &StatsBucket{At: time.Unix(k, 0).UTC()}
			buckets[k] = b
			order = append(order, k)
		}
		b.Calls++
		if paid == 1 {
			b.Paid++
		}
	}
	out := make([]StatsBucket, 0, len(order))
	seen := map[int64]bool{}
	for _, k := range order {
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, *buckets[k])
	}
	return out, rows.Err()
}

func (s *Store) RecentCalls(endpointID string, limit int) ([]Call, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(`
SELECT id, endpoint_id, slug, at, method, path, status, latency_ms, paid, rail, payer, tx_hash, amount, error
FROM calls WHERE endpoint_id = ? ORDER BY id DESC LIMIT ?`, endpointID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Call
	for rows.Next() {
		var c Call
		var at int64
		var paid int
		if err := rows.Scan(&c.ID, &c.EndpointID, &c.Slug, &at, &c.Method, &c.Path, &c.Status, &c.LatencyMS, &paid, &c.Rail, &c.Payer, &c.TxHash, &c.Amount, &c.Error); err != nil {
			return nil, err
		}
		c.At = time.Unix(at, 0).UTC()
		c.Paid = paid == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) CountSince(endpointID string, since time.Time) (calls, paid int64, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(paid),0) FROM calls WHERE endpoint_id = ? AND at >= ?`,
		endpointID, since.Unix()).Scan(&calls, &paid)
	return
}

func (s *Store) LastCall(endpointID string) (Call, error) {
	return s.scanLastCall(`
SELECT id, endpoint_id, slug, at, method, path, status, latency_ms, paid, rail, payer, tx_hash, amount, error
FROM calls WHERE endpoint_id = ? ORDER BY id DESC LIMIT 1`, endpointID)
}

// LastUpstreamCall is the most recent call that reached payment or the
// upstream. Unpaid 402 challenges are ignored so a probe cannot hide a
// degraded upstream.
func (s *Store) LastUpstreamCall(endpointID string) (Call, error) {
	return s.scanLastCall(`
SELECT id, endpoint_id, slug, at, method, path, status, latency_ms, paid, rail, payer, tx_hash, amount, error
FROM calls WHERE endpoint_id = ? AND status != 402 ORDER BY id DESC LIMIT 1`, endpointID)
}

func (s *Store) scanLastCall(query, endpointID string) (Call, error) {
	var c Call
	var at int64
	var paid int
	err := s.db.QueryRow(query, endpointID).
		Scan(&c.ID, &c.EndpointID, &c.Slug, &at, &c.Method, &c.Path, &c.Status, &c.LatencyMS, &paid, &c.Rail, &c.Payer, &c.TxHash, &c.Amount, &c.Error)
	if err != nil {
		return Call{}, err
	}
	c.At = time.Unix(at, 0).UTC()
	c.Paid = paid == 1
	return c, nil
}

// Redeem implements paywall.RedeemedStore against SQLite so a replay
// after a restart is still refused.
func (s *Store) Redeem(id string, until time.Time) bool {
	now := time.Now().Unix()
	// exact: and served-tx: keys name an on-chain payment that stays valid
	// after the invoice TTL. Dropping them would let the same payment be
	// served again.
	_, _ = s.db.Exec(`DELETE FROM redeemed WHERE until < ? AND id NOT LIKE 'exact:%' AND id NOT LIKE 'served-tx:%'`, now)
	if strings.HasPrefix(id, "exact:") || strings.HasPrefix(id, "served-tx:") {
		until = time.Unix(1<<62, 0)
	}
	_, err := s.db.Exec(`INSERT INTO redeemed(id, until) VALUES(?,?)`, id, until.Unix())
	return err == nil
}

func (s *Store) Release(id string) {
	_, _ = s.db.Exec(`DELETE FROM redeemed WHERE id = ?`, id)
}

func (s *Store) GlobalCounts() (endpoints, calls, paid int64, err error) {
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM endpoints`).Scan(&endpoints); err != nil {
		return
	}
	err = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(paid),0) FROM calls`).Scan(&calls, &paid)
	return
}

func slugOK(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i, c := range s {
		ok := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-'
		if !ok {
			return false
		}
		if (i == 0 || i == len(s)-1) && c == '-' {
			return false
		}
	}
	return !strings.Contains(s, "--")
}
