package x402

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"cosmossdk.io/math"
)

// UptoAccount is one payer's upto session.
type UptoAccount struct {
	LastNonce uint64
	Spent     math.Int // accepted under the current cap, including settled
	Accrued   math.Int
	InFlight  math.Int
	Unpaid    math.Int
	MaxAmount math.Int
}

// Owed is what has been accepted and not yet collected.
func (a UptoAccount) Owed() math.Int {
	return a.Accrued.Add(a.InFlight).Add(a.Unpaid)
}

// UptoAccept is one voucher to record.
type UptoAccept struct {
	Account, RequestID, VoucherID string
	Nonce                         uint64
	Amount, MaxAmount             math.Int
	Deadline                      time.Time
}

// UptoCollection is one on-chain batch for a payer.
type UptoCollection struct {
	ID       string    `json:"id"`
	Account  string    `json:"account"`
	Amount   string    `json:"amount"`
	Status   string    `json:"status"`
	TxHash   string    `json:"txHash,omitempty"`
	TxBytes  []byte    `json:"txBytes,omitempty"`
	Sequence uint64    `json:"sequence,omitempty"`
	At       time.Time `json:"at"`
	Log      string    `json:"log,omitempty"`
}

const (
	uptoCollectReserved  = "reserved"
	uptoCollectPending   = "pending"
	uptoCollectConfirmed = "confirmed"
	uptoCollectFailed    = "failed"
)

// UptoStore is the durable voucher ledger. Each method is atomic.
type UptoStore interface {
	Account(account string) (UptoAccount, error)
	SeenRequest(account, requestID string) (bool, error)
	// Accept records a voucher. fresh is false on nonce regression,
	// replay, or cap overflow; reason is the refusal.
	Accept(a UptoAccept) (fresh bool, reason string, err error)
	Refund(account, requestID string, amount math.Int) error
	Collectable() ([]string, error)
	OpenCollection(account, id string, at time.Time) (UptoCollection, bool, error)
	SaveCollection(c UptoCollection) error
	CloseCollection(account string, collected bool) error
}

type uptoAccountRec struct {
	LastNonce uint64          `json:"lastNonce"`
	Spent     string          `json:"spent,omitempty"`
	Accrued   string          `json:"accrued,omitempty"`
	Unpaid    string          `json:"unpaid,omitempty"`
	MaxAmount string          `json:"maxAmount,omitempty"`
	Open      *UptoCollection `json:"open,omitempty"`
}

type uptoVoucherRec struct {
	Account   string    `json:"account"`
	RequestID string    `json:"requestId"`
	Amount    string    `json:"amount"`
	Nonce     uint64    `json:"nonce"`
	Refunded  bool      `json:"refunded,omitempty"`
	Deadline  time.Time `json:"deadline"`
}

type uptoState struct {
	Accounts    map[string]*uptoAccountRec `json:"accounts"`
	Requests    map[string]uptoVoucherRec  `json:"requests"` // account/requestID
	Vouchers    map[string]string          `json:"vouchers"` // voucherID -> account/requestID
	Collections map[string]UptoCollection  `json:"collections"`
}

// FileUptoStore is an UptoStore in one JSON file, rewritten atomically.
type FileUptoStore struct {
	mu    sync.Mutex
	path  string
	state uptoState
}

var _ UptoStore = (*FileUptoStore)(nil)

// OpenFileUptoStore opens (or creates) the ledger at path. Empty path
// keeps the ledger in memory.
func OpenFileUptoStore(path string) (*FileUptoStore, error) {
	s := &FileUptoStore{path: path, state: uptoState{
		Accounts: map[string]*uptoAccountRec{}, Requests: map[string]uptoVoucherRec{},
		Vouchers: map[string]string{}, Collections: map[string]UptoCollection{},
	}}
	if path == "" {
		return s, nil
	}
	bz, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(bz, &s.state); err != nil {
		return nil, fmt.Errorf("upto ledger %s is unreadable: %w", path, err)
	}
	if s.state.Accounts == nil {
		s.state.Accounts = map[string]*uptoAccountRec{}
	}
	if s.state.Requests == nil {
		s.state.Requests = map[string]uptoVoucherRec{}
	}
	if s.state.Vouchers == nil {
		s.state.Vouchers = map[string]string{}
	}
	if s.state.Collections == nil {
		s.state.Collections = map[string]UptoCollection{}
	}
	return s, nil
}

func parseAmt(s string) math.Int {
	if n, ok := math.NewIntFromString(s); ok {
		return n
	}
	return math.ZeroInt()
}

func amtStr(a math.Int) string {
	if a.IsNil() || a.IsZero() {
		return ""
	}
	return a.String()
}

func (s *FileUptoStore) rec(account string) *uptoAccountRec {
	r := s.state.Accounts[account]
	if r == nil {
		r = &uptoAccountRec{}
		s.state.Accounts[account] = r
	}
	return r
}

func (s *FileUptoStore) accountLocked(account string) UptoAccount {
	a := UptoAccount{Spent: math.ZeroInt(), Accrued: math.ZeroInt(), InFlight: math.ZeroInt(), Unpaid: math.ZeroInt(), MaxAmount: math.ZeroInt()}
	if r := s.state.Accounts[account]; r != nil {
		a.LastNonce = r.LastNonce
		a.Spent, a.Accrued, a.Unpaid, a.MaxAmount = parseAmt(r.Spent), parseAmt(r.Accrued), parseAmt(r.Unpaid), parseAmt(r.MaxAmount)
		if r.Open != nil {
			a.InFlight = parseAmt(r.Open.Amount)
		}
	}
	return a
}

func (s *FileUptoStore) Account(account string) (UptoAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accountLocked(account), nil
}

func reqKey(account, requestID string) string { return account + "/" + requestID }

func (s *FileUptoStore) SeenRequest(account, requestID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.state.Requests[reqKey(account, requestID)]
	return ok && !rec.Refunded, nil
}

func (s *FileUptoStore) Accept(a UptoAccept) (bool, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.accountLocked(a.Account)
	if a.Nonce <= acct.LastNonce {
		return false, ReasonUptoNonce, nil
	}
	key := reqKey(a.Account, a.RequestID)
	if rec, ok := s.state.Requests[key]; ok && !rec.Refunded {
		return false, ReasonUptoReplay, nil
	}
	if _, ok := s.state.Vouchers[a.VoucherID]; ok {
		return false, ReasonUptoReplay, nil
	}
	max := a.MaxAmount
	if acct.MaxAmount.IsPositive() && !acct.MaxAmount.Equal(max) {
		// A new cap starts a new session only after the previous one is
		// fully collected and spent is reset by the operator; refuse a
		// mismatched cap while anything is outstanding.
		if acct.Owed().IsPositive() || acct.Spent.IsPositive() {
			return false, ReasonUptoCap, nil
		}
	}
	if acct.Spent.Add(a.Amount).GT(max) {
		return false, ReasonUptoCap, nil
	}
	r := s.rec(a.Account)
	prevNonce, prevSpent, prevAccrued, prevMax := r.LastNonce, r.Spent, r.Accrued, r.MaxAmount
	r.LastNonce = a.Nonce
	r.Spent = amtStr(acct.Spent.Add(a.Amount))
	r.Accrued = amtStr(acct.Accrued.Add(a.Amount))
	r.MaxAmount = max.String()
	prevReq, hadReq := s.state.Requests[key]
	s.state.Requests[key] = uptoVoucherRec{Account: a.Account, RequestID: a.RequestID, Amount: a.Amount.String(), Nonce: a.Nonce, Deadline: a.Deadline}
	s.state.Vouchers[a.VoucherID] = key
	if err := s.saveLocked(); err != nil {
		r.LastNonce, r.Spent, r.Accrued, r.MaxAmount = prevNonce, prevSpent, prevAccrued, prevMax
		if hadReq {
			s.state.Requests[key] = prevReq
		} else {
			delete(s.state.Requests, key)
		}
		delete(s.state.Vouchers, a.VoucherID)
		return false, "", err
	}
	return true, "", nil
}

func (s *FileUptoStore) Refund(account, requestID string, amount math.Int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := reqKey(account, requestID)
	rec, ok := s.state.Requests[key]
	if !ok || rec.Refunded {
		return nil
	}
	acct := s.accountLocked(account)
	if acct.Accrued.LT(amount) {
		return fmt.Errorf("x402: cannot refund %s: accrued %s", amount, acct.Accrued)
	}
	r := s.rec(account)
	prevSpent, prevAccrued := r.Spent, r.Accrued
	r.Spent = amtStr(acct.Spent.Sub(amount))
	r.Accrued = amtStr(acct.Accrued.Sub(amount))
	rec.Refunded = true
	s.state.Requests[key] = rec
	if err := s.saveLocked(); err != nil {
		r.Spent, r.Accrued = prevSpent, prevAccrued
		rec.Refunded = false
		s.state.Requests[key] = rec
		return err
	}
	return nil
}

func (s *FileUptoStore) Collectable() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for acct, r := range s.state.Accounts {
		if parseAmt(r.Accrued).IsPositive() || r.Open != nil || parseAmt(r.Unpaid).IsPositive() {
			out = append(out, acct)
		}
	}
	return out, nil
}

func (s *FileUptoStore) OpenCollection(account, id string, at time.Time) (UptoCollection, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.state.Accounts[account]
	if r == nil {
		return UptoCollection{}, false, nil
	}
	if r.Open != nil {
		return *r.Open, true, nil
	}
	accrued := parseAmt(r.Accrued)
	if !accrued.IsPositive() {
		return UptoCollection{}, false, nil
	}
	c := UptoCollection{ID: id, Account: account, Amount: accrued.String(), Status: uptoCollectReserved, At: at.UTC()}
	r.Open = &c
	r.Accrued = ""
	s.state.Collections[id] = c
	if err := s.saveLocked(); err != nil {
		r.Open = nil
		r.Accrued = accrued.String()
		delete(s.state.Collections, id)
		return UptoCollection{}, false, err
	}
	return c, true, nil
}

func (s *FileUptoStore) SaveCollection(c UptoCollection) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.state.Accounts[c.Account]
	if r == nil || r.Open == nil || r.Open.ID != c.ID {
		return fmt.Errorf("x402: no open upto collection %s for %s", c.ID, c.Account)
	}
	prev := *r.Open
	cp := c
	r.Open = &cp
	s.state.Collections[c.ID] = c
	if err := s.saveLocked(); err != nil {
		r.Open = &prev
		s.state.Collections[c.ID] = prev
		return err
	}
	return nil
}

func (s *FileUptoStore) CloseCollection(account string, collected bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.state.Accounts[account]
	if r == nil || r.Open == nil {
		return nil
	}
	c := *r.Open
	prevUnpaid := r.Unpaid
	if collected {
		c.Status = uptoCollectConfirmed
	} else {
		c.Status = uptoCollectFailed
		r.Unpaid = amtStr(parseAmt(r.Unpaid).Add(parseAmt(c.Amount)))
	}
	r.Open = nil
	s.state.Collections[c.ID] = c
	if err := s.saveLocked(); err != nil {
		r.Open = &c
		r.Unpaid = prevUnpaid
		return err
	}
	return nil
}

func (s *FileUptoStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	bz, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil && filepath.Dir(s.path) != "." {
		return err
	}
	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(bz); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
