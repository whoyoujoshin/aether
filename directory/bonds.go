package directory

import (
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/paywall"
)

// Bonds at the point of purchase (docs/JOBS.md, "Bonds"): a listing's
// payee is its seller, so each listing carries that account's open bonds
// and the takes arbiters made from them, the same records get_job shows
// for a job's sellers. They are read from the chain by the Directory's
// SellerBonds, never from the service, so a seller can't claim a bond it
// doesn't have.

// addBonds sets each listing's Bond. A failed read leaves them nil
// ("unknown" to a reader), which is never shown as "no bond".
func (d *Directory) addBonds(listings []Listing) {
	if d.SellerBonds == nil || len(listings) == 0 {
		return
	}
	seen := map[string]bool{}
	var sellers []string
	for _, l := range listings {
		if !seen[l.Announcer] {
			seen[l.Announcer] = true
			sellers = append(sellers, l.Announcer)
		}
	}
	bonds, err := d.SellerBonds(sellers)
	if err != nil {
		return
	}
	for i := range listings {
		if b, ok := bonds[listings[i].Announcer]; ok {
			b := b
			listings[i].Bond = &b
		}
	}
}

// BondOf is what a listing says about its seller's bonds: its Bond, or
// "unknown" when they weren't read.
func BondOf(l Listing) jobs.SellerBonds {
	if l.Bond == nil {
		return jobs.SellerBondsUnknown()
	}
	return *l.Bond
}

// addCalls sets the Calls of each listing that sells escrowed calls
// (docs/ESCROWED-CALLS.md). A failed read leaves them nil.
func (d *Directory) addCalls(listings []Listing) {
	if d.SellerCalls == nil {
		return
	}
	seen := map[string]bool{}
	var sellers []string
	for _, l := range listings {
		if l.Manifest.OffersEscrow() && !seen[l.Announcer] {
			seen[l.Announcer] = true
			sellers = append(sellers, l.Announcer)
		}
	}
	if len(sellers) == 0 {
		return
	}
	calls, err := d.SellerCalls(sellers)
	if err != nil {
		return
	}
	for i := range listings {
		if c, ok := calls[listings[i].Announcer]; ok && listings[i].Manifest.OffersEscrow() {
			c := c
			listings[i].Calls = &c
		}
	}
}

// EscrowOf is what a listing says about escrowed calls: nil unless it
// sells them; otherwise the arbiters it accepts, its dispute window and
// its seller's call-dispute record ("unknown" when that wasn't read).
func EscrowOf(l Listing) *EscrowedCalls {
	if !l.Manifest.OffersEscrow() {
		return nil
	}
	e := &EscrowedCalls{Arbiters: l.Manifest.Escrow.Arbiters, DisputeWindowSeconds: l.Manifest.Escrow.DisputeWindowSeconds, Record: paywall.CallDisputesUnknown()}
	if l.Calls != nil {
		e.Record = *l.Calls
	}
	return e
}

// EscrowedCalls is a listing's escrowed-call offer, for a reader.
type EscrowedCalls struct {
	// Arbiters are the accounts the seller lets rule on its calls, as its
	// manifest states them: the buyer names one in the escrow.
	Arbiters []string `json:"arbiters"`
	// DisputeWindowSeconds is how long after the call the buyer has to
	// ask an arbiter before the escrow pays the seller.
	DisputeWindowSeconds int64 `json:"disputeWindowSeconds"`
	// Record is how the seller's escrowed calls ended, from the chain.
	Record paywall.CallDisputes `json:"record"`
}
