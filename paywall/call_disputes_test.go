package paywall

import (
	"errors"
	"testing"

	"github.com/whoyoujoshin/aether/wallet"
)

func TestCallDisputes(t *testing.T) {
	const seller, other, arb, buyer = "seller", "other", "arb", "buyer"
	terms := CallTerms("inv", "GET", HashHex(nil))
	created := []wallet.EscrowCreated{
		{ID: 1, Payer: buyer, Payee: seller, Arbiter: arb, Terms: terms}, // paid at the deadline
		{ID: 2, Payer: buyer, Payee: seller, Arbiter: arb, Terms: terms}, // refunded by the arbiter
		{ID: 3, Payer: buyer, Payee: seller, Arbiter: arb, Terms: terms}, // released by the arbiter
		{ID: 4, Payer: buyer, Payee: seller, Arbiter: arb, Terms: terms}, // refunded by the seller
		{ID: 5, Payer: buyer, Payee: seller, Arbiter: arb, Terms: terms}, // released early by the buyer
		{ID: 6, Payer: buyer, Payee: seller, Arbiter: arb, Terms: terms}, // open
		{ID: 7, Payer: buyer, Payee: seller, Arbiter: arb, Terms: terms}, // settled, the node lags
		{ID: 8, Payer: buyer, Payee: other, Arbiter: arb, Terms: terms},  // someone else's
		{ID: 9, Payer: buyer, Payee: seller, Arbiter: arb, Terms: "job:0123456789abcdef"},
	}
	outcomes := map[uint64]wallet.EscrowOutcome{
		1: {Released: true, By: "expiry"}, 2: {By: arb}, 3: {Released: true, By: arb}, 4: {By: seller}, 5: {Released: true, By: buyer}, 8: {By: arb},
	}
	asked := 0
	var o CallOutcomes
	read := func() (map[string]CallDisputes, error) {
		return o.DisputesFor(created, []string{seller, "nobody"}, func(id uint64) (bool, error) { return id == 6, nil },
			func(id uint64) (*wallet.EscrowOutcome, error) {
				asked++
				if r, ok := outcomes[id]; ok {
					return &r, nil
				}
				return nil, wallet.ErrEscrowNotFound
			})
	}
	got, err := read()
	if err != nil {
		t.Fatal(err)
	}
	want := CallDisputes{Status: CallRecordPartial, Calls: 7, Open: 1, Asked: 2, Refunded: 1, Released: 1, SellerRefunds: 1, Unread: 1}
	if got[seller] != want {
		t.Fatalf("got %+v, want %+v", got[seller], want)
	}
	if got["nobody"] != (CallDisputes{Status: CallRecordKnown}) || len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	// Settled escrows are looked up once.
	first := asked
	outcomes[7] = wallet.EscrowOutcome{By: arb}
	if got, err = read(); err != nil || asked != first+1 || got[seller].Refunded != 2 || got[seller].Status != CallRecordKnown {
		t.Fatalf("second read: %+v, %v, %d lookups", got[seller], err, asked-first)
	}
	// A failed read is no record.
	var fresh CallOutcomes
	if _, err := fresh.DisputesFor(created, []string{seller}, func(uint64) (bool, error) { return false, errors.New("node down") }, nil); err == nil {
		t.Fatal("a failed read gave a record")
	}
}
