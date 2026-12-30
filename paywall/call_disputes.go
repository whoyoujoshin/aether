package paywall

import (
	"sync"

	"github.com/whoyoujoshin/aether/wallet"
)

// A seller's call-dispute record (docs/ESCROWED-CALLS.md, "The record"):
// how its escrowed calls ended, read from the chain alone. Every call's
// escrow carries call: terms and names the seller as payee, and how an
// escrow was settled says what happened: at its deadline or by the buyer
// (nobody objected), by the seller (it gave the money back), or by the
// arbiter, asked by someone, who refunded the buyer or released to the
// seller. Nothing here comes from the seller, so it can't be dressed up;
// but calls are cheap to make, so a seller can pad the total with calls
// it buys from itself. The figures that can't be padded away are the
// refunds: each is a ruling against it by an arbiter it chose.

// Call-dispute record statuses.
const (
	CallRecordKnown   = "known"
	CallRecordPartial = "partial" // some settled calls weren't read this time
	CallRecordUnknown = "unknown" // the chain couldn't be read
)

// CallDisputes is one seller's record.
type CallDisputes struct {
	Status string `json:"status"`
	// Calls is every escrow opened for a call of this seller's, including
	// ones it never served.
	Calls int `json:"calls"`
	Open  int `json:"open"`
	// Asked is how many an arbiter settled: someone asked for a ruling.
	Asked int `json:"asked"`
	// Refunded of those went back to the buyer (the seller lost);
	// Released went to the seller (the buyer's complaint didn't hold).
	Refunded int `json:"refunded"`
	Released int `json:"released"`
	// SellerRefunds is how many the seller refunded itself.
	SellerRefunds int `json:"sellerRefunds"`
	// Unread is how many settled calls weren't looked up this time
	// (status partial); they are in none of the counts above but Calls.
	Unread int `json:"unread,omitempty"`
}

// CallDisputesUnknown is the record of a seller whose calls weren't read.
func CallDisputesUnknown() CallDisputes { return CallDisputes{Status: CallRecordUnknown} }

// CallOutcomes remembers how settled call escrows ended: a settled
// escrow never changes, so each is looked up once per process.
type CallOutcomes struct {
	mu      sync.Mutex
	settled map[uint64]wallet.EscrowOutcome
}

// maxCallLookups bounds the outcome lookups of one read (each is up to
// three exact transaction searches).
const maxCallLookups = 300

// DisputesFor works out the record of each of sellers from created, the
// escrows with call: terms. open says whether an escrow is still open;
// outcome how a settled one ended (wallet.ErrEscrowNotFound while the
// node hasn't caught up). A failed lookup fails the read: half a record
// would understate the refunds.
func (o *CallOutcomes) DisputesFor(created []wallet.EscrowCreated, sellers []string, open func(id uint64) (bool, error),
	outcome func(id uint64) (*wallet.EscrowOutcome, error)) (map[string]CallDisputes, error) {
	out := map[string]CallDisputes{}
	for _, s := range sellers {
		out[s] = CallDisputes{Status: CallRecordKnown}
	}
	lookups := 0
	// Newest first: when the lookups run out, it is the oldest calls
	// that go unread, and the record says so.
	for i := len(created) - 1; i >= 0; i-- {
		e := created[i]
		rec, ok := out[e.Payee]
		if !ok || !IsCallTerms(e.Terms) {
			continue
		}
		rec.Calls++
		res, known := o.get(e.ID)
		if !known {
			if lookups >= maxCallLookups {
				rec.Unread++
				rec.Status = CallRecordPartial
				out[e.Payee] = rec
				continue
			}
			lookups++
			isOpen, err := open(e.ID)
			if err != nil {
				return nil, err
			}
			if isOpen {
				rec.Open++
				out[e.Payee] = rec
				continue
			}
			got, err := outcome(e.ID)
			if err == wallet.ErrEscrowNotFound || got == nil && err == nil {
				// Settled a moment ago: counted next time.
				rec.Unread++
				rec.Status = CallRecordPartial
				out[e.Payee] = rec
				continue
			}
			if err != nil {
				return nil, err
			}
			res = *got
			o.put(e.ID, res)
		}
		switch {
		case e.Arbiter != "" && res.By == e.Arbiter:
			rec.Asked++
			if res.Released {
				rec.Released++
			} else {
				rec.Refunded++
			}
		case !res.Released && res.By == e.Payee:
			rec.SellerRefunds++
		}
		out[e.Payee] = rec
	}
	return out, nil
}

func (o *CallOutcomes) get(id uint64) (wallet.EscrowOutcome, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	r, ok := o.settled[id]
	return r, ok
}

func (o *CallOutcomes) put(id uint64, r wallet.EscrowOutcome) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.settled == nil {
		o.settled = map[uint64]wallet.EscrowOutcome{}
	}
	o.settled[id] = r
}

// OffersEscrow reports whether a manifest sells escrowed calls.
func (m *Manifest) OffersEscrow() bool {
	if m == nil || m.Escrow == nil {
		return false
	}
	for _, s := range m.Schemes {
		if s == SchemeEscrow {
			return true
		}
	}
	return false
}
