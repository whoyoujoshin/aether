package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/whoyoujoshin/aether/wallet"
)

// fakeLookup answers by hash only: there is no history to search, so a
// powminer that searched the miner's history would find nothing here.
type fakeLookup struct {
	calls    int
	foundAt  int // the call (1-based) from which the tx is found; 0 never
	code     uint32
	height   int64
	otherErr bool // fail with a non-NotFound error before foundAt
	hashes   []string
}

func (f *fakeLookup) GetTransactionByHash(hash string) (*wallet.TransactionDetail, error) {
	f.calls++
	f.hashes = append(f.hashes, hash)
	if f.foundAt == 0 || f.calls < f.foundAt {
		if f.otherErr {
			return nil, errors.New("connection refused")
		}
		return nil, fmt.Errorf("%w: %s", wallet.ErrTransactionNotFound, hash)
	}
	return &wallet.TransactionDetail{Hash: hash, Height: f.height, Code: f.code}, nil
}

func TestWaitForInclusion_ConfirmsByHash(t *testing.T) {
	f := &fakeLookup{foundAt: 3, height: 331_201}
	if err := waitForInclusion(f, "ABC123", 15, 0); err != nil {
		t.Fatalf("want confirmed, got %v", err)
	}
	if f.calls != 3 {
		t.Errorf("stopped after %d lookups, want 3", f.calls)
	}
	for _, h := range f.hashes {
		if h != "ABC123" {
			t.Errorf("looked up %q, want the broadcast hash", h)
		}
	}
}

func TestWaitForInclusion_FailedOnChain(t *testing.T) {
	f := &fakeLookup{foundAt: 1, code: 11}
	err := waitForInclusion(f, "ABC123", 15, 0)
	if err == nil || !strings.Contains(err.Error(), "code 11") {
		t.Fatalf("want the on-chain failure, got %v", err)
	}
	if f.calls != 1 {
		t.Errorf("kept looking after the result: %d lookups", f.calls)
	}
}

func TestWaitForInclusion_RetriesErrorsThenGivesUp(t *testing.T) {
	for _, other := range []bool{false, true} {
		f := &fakeLookup{otherErr: other}
		err := waitForInclusion(f, "ABC123", 15, 0)
		if err == nil || !strings.Contains(err.Error(), "not confirmed") {
			t.Fatalf("otherErr=%v: want the timeout, got %v", other, err)
		}
		if f.calls != 15 {
			t.Errorf("otherErr=%v: %d lookups, want 15", other, f.calls)
		}
	}
}
