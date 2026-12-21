package onramp

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	StateQuoted          = "quoted"
	StatePaymentDetected = "payment_detected"
	StateOpeningAccount  = "opening_account"
	StateSendingAETH     = "sending_aeth"
	StateCompleted       = "completed"
	StateFailed          = "failed"
	StateRefundNeeded    = "refund_needed"
)

// Order is one funding attempt.
type Order struct {
	ID             string    `json:"id"`
	QuoteID        string    `json:"quote_id"`
	Address        string    `json:"address"`
	Label          string    `json:"label,omitempty"`
	Rail           string    `json:"rail"`
	State          string    `json:"state"`
	USDCents       int64     `json:"usd_cents"`
	USDCMicros     int64     `json:"usdc_micros"`
	PayUSDCMicros  int64     `json:"pay_usdc_micros"`
	AETHUaeth      int64     `json:"aeth_uaeth"`
	Price          string    `json:"price_usdc_per_aeth"`
	FeeBps         int       `json:"fee_bps"`
	PriceSource    string    `json:"price_source"`
	AccountExisted bool      `json:"account_existed"`
	OpenedAccount  bool      `json:"opened_account"`
	OpenTx         string    `json:"open_tx,omitempty"`
	AetherTx       string    `json:"aether_tx,omitempty"`
	BaseTx         string    `json:"base_tx,omitempty"`
	ProviderRef    string    `json:"provider_ref,omitempty"`
	FailReason     string    `json:"fail_reason,omitempty"`
	PayTo          string    `json:"pay_to,omitempty"`
	QuoteExpiresAt time.Time `json:"quote_expires_at"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// Store is the SQLite order book.
type Store struct {
	db *sql.DB
}

// OpenStore opens (or creates) the SQLite database at path.
func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS quotes (
  id TEXT PRIMARY KEY,
  address TEXT NOT NULL,
  label TEXT NOT NULL DEFAULT '',
  usd_cents INTEGER NOT NULL,
  usdc_micros INTEGER NOT NULL,
  pay_usdc_micros INTEGER NOT NULL,
  aeth_uaeth INTEGER NOT NULL,
  price TEXT NOT NULL,
  fee_bps INTEGER NOT NULL,
  fee_usd TEXT NOT NULL,
  price_source TEXT NOT NULL,
  account_exists INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS orders (
  id TEXT PRIMARY KEY,
  quote_id TEXT NOT NULL UNIQUE,
  address TEXT NOT NULL,
  label TEXT NOT NULL DEFAULT '',
  rail TEXT NOT NULL,
  state TEXT NOT NULL,
  usd_cents INTEGER NOT NULL,
  usdc_micros INTEGER NOT NULL,
  pay_usdc_micros INTEGER NOT NULL,
  aeth_uaeth INTEGER NOT NULL,
  price TEXT NOT NULL,
  fee_bps INTEGER NOT NULL,
  price_source TEXT NOT NULL,
  account_existed INTEGER NOT NULL,
  opened_account INTEGER NOT NULL DEFAULT 0,
  open_tx TEXT NOT NULL DEFAULT '',
  aether_tx TEXT NOT NULL DEFAULT '',
  base_tx TEXT NOT NULL DEFAULT '',
  provider_ref TEXT NOT NULL DEFAULT '',
  fail_reason TEXT NOT NULL DEFAULT '',
  pay_to TEXT NOT NULL DEFAULT '',
  quote_expires_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS orders_base_tx ON orders(base_tx) WHERE base_tx != '';
CREATE TABLE IF NOT EXISTS payments (
  tx_hash TEXT PRIMARY KEY,
  order_id TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS webhook_events (
  id TEXT PRIMARY KEY,
  created_at INTEGER NOT NULL
);
`)
	return err
}

func (s *Store) InsertQuote(q Quote) error {
	_, err := s.db.Exec(`INSERT INTO quotes (id,address,label,usd_cents,usdc_micros,pay_usdc_micros,aeth_uaeth,price,fee_bps,fee_usd,price_source,account_exists,expires_at,created_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		q.ID, q.Address, q.Label, q.USDCents, q.USDCMicros, q.PayUSDCMicros, q.AETHUaeth, q.Price, q.FeeBps, q.FeeUSD, q.PriceSource, boolInt(q.AccountExists), q.ExpiresAt.Unix(), time.Now().Unix())
	return err
}

func (s *Store) GetQuote(id string) (Quote, error) {
	var q Quote
	var exp, created int64
	var exists int
	err := s.db.QueryRow(`SELECT id,address,label,usd_cents,usdc_micros,pay_usdc_micros,aeth_uaeth,price,fee_bps,fee_usd,price_source,account_exists,expires_at,created_at FROM quotes WHERE id=?`, id).
		Scan(&q.ID, &q.Address, &q.Label, &q.USDCents, &q.USDCMicros, &q.PayUSDCMicros, &q.AETHUaeth, &q.Price, &q.FeeBps, &q.FeeUSD, &q.PriceSource, &exists, &exp, &created)
	if err == sql.ErrNoRows {
		return Quote{}, ErrQuoteUnknown
	}
	if err != nil {
		return Quote{}, err
	}
	q.USD = formatUSD(q.USDCents)
	q.USDC = formatUSDC(q.USDCMicros)
	q.AETH = formatAETH(q.AETHUaeth)
	q.AccountExists = exists == 1
	q.WillOpen = !q.AccountExists
	q.ExpiresAt = time.Unix(exp, 0).UTC()
	return q, nil
}

func (s *Store) InsertOrder(o Order) error {
	_, err := s.db.Exec(`INSERT INTO orders (id,quote_id,address,label,rail,state,usd_cents,usdc_micros,pay_usdc_micros,aeth_uaeth,price,fee_bps,price_source,account_existed,opened_account,open_tx,aether_tx,base_tx,provider_ref,fail_reason,pay_to,quote_expires_at,created_at,updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		o.ID, o.QuoteID, o.Address, o.Label, o.Rail, o.State, o.USDCents, o.USDCMicros, o.PayUSDCMicros, o.AETHUaeth, o.Price, o.FeeBps, o.PriceSource,
		boolInt(o.AccountExisted), boolInt(o.OpenedAccount), o.OpenTx, o.AetherTx, o.BaseTx, o.ProviderRef, o.FailReason, o.PayTo,
		o.QuoteExpiresAt.Unix(), o.CreatedAt.Unix(), o.UpdatedAt.Unix())
	return err
}

func (s *Store) GetOrder(id string) (Order, error) {
	return scanOrder(s.db.QueryRow(orderSelect+` WHERE id=?`, id))
}

func (s *Store) GetOrderByQuote(quoteID string) (Order, error) {
	return scanOrder(s.db.QueryRow(orderSelect+` WHERE quote_id=?`, quoteID))
}

func (s *Store) GetOrderByPayAmount(micros int64) (Order, error) {
	return scanOrder(s.db.QueryRow(orderSelect+` WHERE pay_usdc_micros=? AND state=? ORDER BY created_at DESC LIMIT 1`, micros, StateQuoted))
}

const orderSelect = `SELECT id,quote_id,address,label,rail,state,usd_cents,usdc_micros,pay_usdc_micros,aeth_uaeth,price,fee_bps,price_source,account_existed,opened_account,open_tx,aether_tx,base_tx,provider_ref,fail_reason,pay_to,quote_expires_at,created_at,updated_at FROM orders`

func scanOrder(row *sql.Row) (Order, error) {
	var o Order
	var existed, opened int
	var exp, created, updated int64
	err := row.Scan(&o.ID, &o.QuoteID, &o.Address, &o.Label, &o.Rail, &o.State, &o.USDCents, &o.USDCMicros, &o.PayUSDCMicros, &o.AETHUaeth, &o.Price, &o.FeeBps, &o.PriceSource, &existed, &opened, &o.OpenTx, &o.AetherTx, &o.BaseTx, &o.ProviderRef, &o.FailReason, &o.PayTo, &exp, &created, &updated)
	if err == sql.ErrNoRows {
		return Order{}, ErrOrderUnknown
	}
	if err != nil {
		return Order{}, err
	}
	o.AccountExisted = existed == 1
	o.OpenedAccount = opened == 1
	o.QuoteExpiresAt = time.Unix(exp, 0).UTC()
	o.CreatedAt = time.Unix(created, 0).UTC()
	o.UpdatedAt = time.Unix(updated, 0).UTC()
	return o, nil
}

// Transition moves an order if it is still in `from`. Idempotent when
// already in `to` or a later terminal/success state.
func (s *Store) Transition(id, from, to string, patch Order) (Order, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Order{}, err
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := scanOrder(tx.QueryRow(orderSelect+` WHERE id=?`, id))
	if err != nil {
		return Order{}, err
	}
	if cur.State == to || laterOrSame(cur.State, to) {
		return cur, tx.Commit()
	}
	if cur.State != from {
		return cur, fmt.Errorf("order %s is %s, not %s", id, cur.State, from)
	}
	if patch.OpenTx != "" {
		cur.OpenTx = patch.OpenTx
	}
	if patch.AetherTx != "" {
		cur.AetherTx = patch.AetherTx
	}
	if patch.BaseTx != "" {
		cur.BaseTx = patch.BaseTx
	}
	if patch.ProviderRef != "" {
		cur.ProviderRef = patch.ProviderRef
	}
	if patch.FailReason != "" {
		cur.FailReason = patch.FailReason
	}
	if patch.OpenedAccount {
		cur.OpenedAccount = true
	}
	now := time.Now().Unix()
	_, err = tx.Exec(`UPDATE orders SET state=?, opened_account=?, open_tx=?, aether_tx=?, base_tx=?, provider_ref=?, fail_reason=?, updated_at=? WHERE id=? AND state=?`,
		to, boolInt(cur.OpenedAccount), cur.OpenTx, cur.AetherTx, cur.BaseTx, cur.ProviderRef, cur.FailReason, now, id, from)
	if err != nil {
		return Order{}, err
	}
	if err := tx.Commit(); err != nil {
		return Order{}, err
	}
	cur.State = to
	cur.UpdatedAt = time.Unix(now, 0).UTC()
	return cur, nil
}

func laterOrSame(cur, want string) bool {
	rank := map[string]int{
		StateQuoted: 1, StatePaymentDetected: 2, StateOpeningAccount: 3, StateSendingAETH: 4, StateCompleted: 5,
		StateFailed: 6, StateRefundNeeded: 6,
	}
	return rank[cur] >= rank[want] && rank[want] > 0 && cur != StateFailed && cur != StateRefundNeeded
}

// ClaimPayment records a Base tx hash. A second claim of the same hash is ErrReplay.
func (s *Store) ClaimPayment(txHash, orderID string) error {
	txHash = strings.ToLower(strings.TrimSpace(txHash))
	_, err := s.db.Exec(`INSERT INTO payments (tx_hash, order_id, created_at) VALUES (?,?,?)`, txHash, orderID, time.Now().Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			var existing string
			_ = s.db.QueryRow(`SELECT order_id FROM payments WHERE tx_hash=?`, txHash).Scan(&existing)
			if existing == orderID {
				return nil
			}
			return ErrReplay
		}
		return err
	}
	return nil
}

func (s *Store) ClaimWebhook(id string) error {
	_, err := s.db.Exec(`INSERT INTO webhook_events (id, created_at) VALUES (?,?)`, id, time.Now().Unix())
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return nil
	}
	return err
}

func (s *Store) OutflowSince(since time.Time, address string) (int64, error) {
	q := `SELECT COALESCE(SUM(aeth_uaeth),0) FROM orders WHERE state IN (?,?,?,?) AND created_at>=?`
	args := []any{StatePaymentDetected, StateOpeningAccount, StateSendingAETH, StateCompleted, since.Unix()}
	if address != "" {
		q += ` AND address=?`
		args = append(args, address)
	}
	var n int64
	err := s.db.QueryRow(q, args...).Scan(&n)
	return n, err
}

func (s *Store) ListOpenQuoted() ([]Order, error) {
	rows, err := s.db.Query(orderSelect+` WHERE state=?`, StateQuoted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Order
	for rows.Next() {
		var o Order
		var existed, opened int
		var exp, created, updated int64
		if err := rows.Scan(&o.ID, &o.QuoteID, &o.Address, &o.Label, &o.Rail, &o.State, &o.USDCents, &o.USDCMicros, &o.PayUSDCMicros, &o.AETHUaeth, &o.Price, &o.FeeBps, &o.PriceSource, &existed, &opened, &o.OpenTx, &o.AetherTx, &o.BaseTx, &o.ProviderRef, &o.FailReason, &o.PayTo, &exp, &created, &updated); err != nil {
			return nil, err
		}
		o.AccountExisted = existed == 1
		o.OpenedAccount = opened == 1
		o.QuoteExpiresAt = time.Unix(exp, 0).UTC()
		o.CreatedAt = time.Unix(created, 0).UTC()
		o.UpdatedAt = time.Unix(updated, 0).UTC()
		out = append(out, o)
	}
	return out, rows.Err()
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func formatUSD(cents int64) string {
	return fmt.Sprintf("%d.%02d", cents/100, cents%100)
}
