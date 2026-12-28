package directory

import "github.com/whoyoujoshin/aether/jobs"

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
