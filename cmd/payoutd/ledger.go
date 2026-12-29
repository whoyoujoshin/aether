package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	"cosmossdk.io/math"
)

// The ledger is every send this helper made, one JSON line per change,
// the last line for a transaction winning. It is written and synced
// before each broadcast, so a crash can't forget a send the node may have
// taken: a pool's retry finds it and gets its hash instead of paying
// twice. It also holds what the daily cap counts.

const (
	statusSent      = "sent"      // accepted into the mempool, or broadcast with no answer
	statusConfirmed = "confirmed" // in a block, succeeded
	statusFailed    = "failed"    // in a block, failed
	statusRefused   = "refused"   // the node refused it (CheckTx)
	statusExpired   = "expired"   // past its timeout height, never included
)

type ledgerOut struct {
	Address string `json:"address"`
	Amount  string `json:"amount"` // uaeth
}

type entry struct {
	Key     string      `json:"key"`
	TxID    string      `json:"txid"`
	Total   string      `json:"total"` // uaeth
	Fee     string      `json:"fee"`   // uaeth
	Outs    []ledgerOut `json:"outs"`
	Comment string      `json:"comment,omitempty"`
	At      time.Time   `json:"at"`
	Timeout uint64      `json:"timeoutHeight"`
	Status  string      `json:"status"`
	Height  int64       `json:"height,omitempty"`
	Error   string      `json:"error,omitempty"`
}

func toLedgerOuts(outs []payout) []ledgerOut {
	l := make([]ledgerOut, len(outs))
	for i, o := range outs {
		l[i] = ledgerOut{Address: o.Address, Amount: o.Amount.String()}
	}
	return l
}

func (e *entry) total() math.Int {
	v, ok := math.NewIntFromString(e.Total)
	if !ok {
		return math.ZeroInt()
	}
	return v
}

func (e *entry) fee() math.Int {
	v, ok := math.NewIntFromString(e.Fee)
	if !ok {
		return math.ZeroInt()
	}
	return v
}

type ledger struct {
	mu    sync.Mutex
	path  string
	byID  map[string]*entry
	order []*entry // first record of each transaction, oldest first
}

// openLedger reads path (made if missing) and keeps it open for appends.
func openLedger(path string) (*ledger, error) {
	l := &ledger{path: path, byID: map[string]*entry{}}
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	n := 0
	for sc.Scan() {
		n++
		var e entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			// A torn last line from a crash mid-write is the only expected
			// damage; anything earlier means the file was edited.
			if !sc.Scan() {
				break
			}
			return nil, fmt.Errorf("%s line %d: %v", path, n, err)
		}
		l.apply(&e)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	return l, nil
}

func (l *ledger) apply(e *entry) {
	if prev, ok := l.byID[e.TxID]; ok {
		*prev = *e
		return
	}
	c := *e
	l.byID[e.TxID] = &c
	l.order = append(l.order, &c)
}

// put appends e's current state and syncs it to disk.
func (l *ledger) put(e *entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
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
	l.apply(e)
	// Callers keep e and change it later: keep them pointing at the
	// ledger's own copy's state.
	*e = *l.byID[e.TxID]
	return nil
}

// recent is the newest send with key made at or after since, nil if none.
func (l *ledger) recent(key string, since time.Time) *entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.order) - 1; i >= 0; i-- {
		e := l.order[i]
		if e.At.Before(since) {
			return nil
		}
		if e.Key == key {
			c := *e
			return &c
		}
	}
	return nil
}

func (l *ledger) byTx(txid string) *entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.byID[txid]; ok {
		c := *e
		return &c
	}
	return nil
}

// sentOn is what sends made on now's UTC day paid out (amounts only),
// counting every send that may still land or has.
func (l *ledger) sentOn(now time.Time) math.Int {
	l.mu.Lock()
	defer l.mu.Unlock()
	day := now.UTC().Format("2006-01-02")
	sum := math.ZeroInt()
	for i := len(l.order) - 1; i >= 0; i-- {
		e := l.order[i]
		if e.At.UTC().Format("2006-01-02") != day {
			if e.At.Before(now.UTC().Truncate(24 * time.Hour)) {
				break
			}
			continue
		}
		switch e.Status {
		case statusSent, statusConfirmed:
			sum = sum.Add(e.total())
		}
	}
	return sum
}
