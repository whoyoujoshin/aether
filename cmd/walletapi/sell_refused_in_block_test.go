package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/whoyoujoshin/aether/wallet"
)

// A sell's transfer to Osmosis passes CheckTx and is then refused in its
// block (seen in the desktop app against a devnet with no channel-0:
// "channel not found", code 3). The job must fail with the chain's
// reason, not wait 40 minutes as "in flight" holding the job lock.
func TestRefusedInBlock(t *testing.T) {
	refused := func(string) (*wallet.TransactionDetail, error) {
		return &wallet.TransactionDetail{Code: 3, RawLog: "port ID (transfer) channel ID (channel-0): channel not found"}, nil
	}
	err := refusedInBlock(refused, "8D15")
	if err == nil || !strings.Contains(err.Error(), "channel not found") || !strings.Contains(err.Error(), "code 3") {
		t.Fatalf("a transfer refused in its block: got %v", err)
	}
	ok := func(string) (*wallet.TransactionDetail, error) { return &wallet.TransactionDetail{Code: 0}, nil }
	if err := refusedInBlock(ok, "8D15"); err != nil {
		t.Fatalf("a transfer that succeeded: got %v", err)
	}
	notYet := func(string) (*wallet.TransactionDetail, error) { return nil, wallet.ErrTransactionNotFound }
	if err := refusedInBlock(notYet, "8D15"); err != nil {
		t.Fatalf("a transaction not in a block yet: got %v", err)
	}
	down := func(string) (*wallet.TransactionDetail, error) { return nil, errors.New("node unreachable") }
	if err := refusedInBlock(down, "8D15"); err != nil {
		t.Fatalf("a node that can't be asked: got %v", err)
	}
}
