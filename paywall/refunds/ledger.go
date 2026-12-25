package refunds

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Record statuses.
const (
	StatusReserved  = "reserved"  // claimed, payout not finished
	StatusQueued    = "queued"    // waiting for the operator
	StatusSimulated = "simulated" // dry-run: recorded, nothing sent
	StatusPaid      = "paid"
	StatusFailed    = "failed" // payout can never land; still blocks a second refund
)

// Record is one refund claim. ReceiptID and PaymentKey are both unique:
// the same receipt, or another receipt for the same payment, cannot
// start a second payout.
type Record struct {
	ReceiptID  string `json:"receiptId"`
	PaymentKey string `json:"paymentKey"`
	Payment    string `json:"payment"`
	Scheme     string `json:"scheme"`
	Payer      string `json:"payer"`
	PayTo      string `json:"payTo"`
	Amount     string `json:"amount"`
	Denom      string `json:"denom"`
	Memo       string `json:"memo"`
	Status     string `json:"status"`
	Mode       string `json:"mode"`
	TxHash     string `json:"txHash,omitempty"`
	TxBytes    []byte `json:"txBytes,omitempty"`
	Sequence   uint64 `json:"sequence,omitempty"`
	At         int64  `json:"at"`
	Updated    int64  `json:"updated"`
}

type payoutEvent struct {
	Amount string `json:"amount"`
	Denom  string `json:"denom"`
	At     int64  `json:"at"`
}

type rateEvent struct {
	Payer string `json:"payer"`
	At    int64  `json:"at"`
}

type ledgerState struct {
	ByReceipt map[string]Record `json:"byReceipt"`
	ByPayment map[string]string `json:"byPayment"` // paymentKey -> receiptId
	Payouts   []payoutEvent     `json:"payouts"`
	Rates     []rateEvent       `json:"rates"`
}

// Ledger is a restart-safe refund record. One process holds a mutex;
// every write takes an exclusive flock so two processes sharing the
// file cannot both reserve the same receipt or payment.
type Ledger struct {
	mu   sync.Mutex
	path string // empty: memory only (tests)
	lock *os.File
	mem  *ledgerState
}

// OpenLedger opens (or creates) the ledger at path. An empty path keeps
// the ledger in memory.
func OpenLedger(path string) (*Ledger, error) {
	l := &Ledger{path: path}
	if path == "" {
		return l, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	l.lock = f
	if _, err := l.loadLocked(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return l, nil
}

// Close releases the lock file.
func (l *Ledger) Close() error {
	if l.lock == nil {
		return nil
	}
	err := l.lock.Close()
	l.lock = nil
	return err
}

func (l *Ledger) withLock(fn func(*ledgerState) error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lock != nil {
		if err := unix.Flock(int(l.lock.Fd()), unix.LOCK_EX); err != nil {
			return err
		}
		defer unix.Flock(int(l.lock.Fd()), unix.LOCK_UN) //nolint:errcheck
	}
	st, err := l.loadLocked()
	if err != nil {
		return err
	}
	if err := fn(st); err != nil {
		return err
	}
	return l.saveLocked(st)
}

func (l *Ledger) loadLocked() (*ledgerState, error) {
	st := &ledgerState{
		ByReceipt: map[string]Record{},
		ByPayment: map[string]string{},
	}
	if l.path == "" {
		if l.mem != nil {
			return l.mem, nil
		}
		l.mem = st
		return st, nil
	}
	bz, err := os.ReadFile(l.path)
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(bz, st); err != nil {
		return nil, fmt.Errorf("refund ledger %s is unreadable: %w", l.path, err)
	}
	if st.ByReceipt == nil {
		st.ByReceipt = map[string]Record{}
	}
	if st.ByPayment == nil {
		st.ByPayment = map[string]string{}
	}
	return st, nil
}

// mem holds an in-memory ledger's state across calls.
func (l *Ledger) saveLocked(st *ledgerState) error {
	if l.path == "" {
		l.mem = st
		return nil
	}
	bz, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := l.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(bz, '\n')); err != nil {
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
	if err := os.Rename(tmp, l.path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(l.path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Get returns the record for a receipt, if any.
func (l *Ledger) Get(receiptID string) (Record, bool, error) {
	var rec Record
	var ok bool
	err := l.withLock(func(st *ledgerState) error {
		rec, ok = st.ByReceipt[receiptID]
		return errNoSave
	})
	if err == errNoSave {
		err = nil
	}
	return rec, ok, err
}

// PaymentRefunded reports whether this payment key already has a claim
// that blocks serving or refunding it again.
func (l *Ledger) PaymentRefunded(paymentKey string) bool {
	var found bool
	_ = l.withLock(func(st *ledgerState) error {
		id, ok := st.ByPayment[paymentKey]
		if !ok {
			return errNoSave
		}
		rec := st.ByReceipt[id]
		found = rec.Status == StatusReserved || rec.Status == StatusQueued || rec.Status == StatusPaid || rec.Status == StatusFailed
		return errNoSave
	})
	return found
}

// Reserve atomically claims receiptID and paymentKey. If either is
// already claimed, it returns the existing record and reserved=false.
func (l *Ledger) Reserve(rec Record) (existing Record, reserved bool, err error) {
	err = l.withLock(func(st *ledgerState) error {
		if prev, ok := st.ByReceipt[rec.ReceiptID]; ok {
			existing = prev
			return errNoSave
		}
		if id, ok := st.ByPayment[rec.PaymentKey]; ok {
			existing = st.ByReceipt[id]
			return errNoSave
		}
		now := rec.At
		if now == 0 {
			now = time.Now().Unix()
		}
		rec.At, rec.Updated = now, now
		st.ByReceipt[rec.ReceiptID] = rec
		st.ByPayment[rec.PaymentKey] = rec.ReceiptID
		existing = rec
		reserved = true
		return nil
	})
	if err == errNoSave {
		err = nil
	}
	return existing, reserved, err
}

// Save writes rec over the existing claim for its receipt.
func (l *Ledger) Save(rec Record) error {
	return l.withLock(func(st *ledgerState) error {
		if _, ok := st.ByReceipt[rec.ReceiptID]; !ok {
			return fmt.Errorf("refund %s is not reserved", rec.ReceiptID)
		}
		rec.Updated = time.Now().Unix()
		st.ByReceipt[rec.ReceiptID] = rec
		st.ByPayment[rec.PaymentKey] = rec.ReceiptID
		return nil
	})
}

// NoteRate records a payer request at unix time at.
func (l *Ledger) NoteRate(payer string, at int64) error {
	return l.withLock(func(st *ledgerState) error {
		st.Rates = append(st.Rates, rateEvent{Payer: payer, At: at})
		return nil
	})
}

// RateCount is how many requests payer made in (at-window, at].
func (l *Ledger) RateCount(payer string, at, window int64) (int, error) {
	var n int
	err := l.withLock(func(st *ledgerState) error {
		cut := at - window
		kept := st.Rates[:0]
		for _, e := range st.Rates {
			if e.At > cut {
				kept = append(kept, e)
				if e.Payer == payer && e.At <= at {
					n++
				}
			}
		}
		st.Rates = kept
		return nil
	})
	return n, err
}

// BudgetUsed sums payouts of denom in (at-window, at]. Simulated
// dry-run records are not payouts.
func (l *Ledger) BudgetUsed(denom string, at, window int64) (int64, error) {
	var sum int64
	err := l.withLock(func(st *ledgerState) error {
		cut := at - window
		kept := st.Payouts[:0]
		for _, e := range st.Payouts {
			if e.At > cut {
				kept = append(kept, e)
				if e.Denom == denom && e.At <= at {
					var v int64
					fmt.Sscan(e.Amount, &v)
					sum += v
				}
			}
		}
		st.Payouts = kept
		return nil
	})
	return sum, err
}

// NotePayout records a payout against the rolling budget.
func (l *Ledger) NotePayout(amount, denom string, at int64) error {
	return l.withLock(func(st *ledgerState) error {
		st.Payouts = append(st.Payouts, payoutEvent{Amount: amount, Denom: denom, At: at})
		return nil
	})
}

// Queue lists records waiting for the operator.
func (l *Ledger) Queue() ([]Record, error) {
	var out []Record
	err := l.withLock(func(st *ledgerState) error {
		for _, rec := range st.ByReceipt {
			if rec.Status == StatusQueued {
				out = append(out, rec)
			}
		}
		return errNoSave
	})
	if err == errNoSave {
		err = nil
	}
	return out, err
}

// errNoSave tells withLock the caller only read, or refused without a
// change: skip the write. loadLocked still ran under the flock.
var errNoSave = fmt.Errorf("refunds: no save")
