package paywall

import "github.com/whoyoujoshin/aether/jobs"

// Bond info at the point of purchase (docs/JOBS.md, "Bonds"): a paywall
// may state its payee's bonds in every 402's Aether offers, as
// extra.aether.bond, and in its manifest, so a buyer's agent sees what
// the seller has at stake before it pays.
//
// It is what the paywall read from the chain, at most a few minutes old
// (AsOf), and it is the seller's own statement: a buyer that wants it
// checked reads the chain itself (find_services does). It is advertised
// only. The requirement a payment is verified and settled against never
// carries it (exactRequirement), so a refresh between a 402 and its
// payment changes no settlement id or claim, and a client that echoes
// the offer back in "accepted" is checked on amount, asset and payTo as
// before. Offers on other networks (USDC on Base) are left as they are.

// AetherExtraKey is the offer's extra field carrying AetherExtra.
const AetherExtraKey = "aether"

// BondInfo is extra.aether.bond.
type BondInfo struct {
	// Status is jobs.SellerBonded or jobs.SellerNoBond.
	Status string `json:"status"`
	// Held is everything the payee's open bonds hold now, in Denom's
	// base unit; "0" for no bond.
	Held  string `json:"held"`
	Denom string `json:"denom"`
	// Covered is the part of Held in bonds naming an arbiter: only that
	// part can pay a buyer, through a hire one of Arbiters refunds.
	Covered  string   `json:"covered,omitempty"`
	Arbiters []string `json:"arbiters"`
	// LockedThrough is the soonest unlock, unix seconds.
	LockedThrough int64 `json:"lockedThrough,omitempty"`
	// Takes is how many times an arbiter's refund took from the payee's
	// bonds to repay a buyer; Taken is the total, in Denom's base unit.
	Takes int    `json:"takes"`
	Taken string `json:"taken,omitempty"`
	// AsOf is when the chain was read, unix seconds.
	AsOf int64 `json:"asOf"`
}

// AetherExtra is an offer's extra.aether: fields about the seller on
// Aether that no payment scheme reads.
type AetherExtra struct {
	Bond *BondInfo `json:"bond,omitempty"`
}

// BondInfoOf is the BondInfo stating b as read at asOf (nil for an
// unknown b: nothing is stated rather than a guess).
func BondInfoOf(b jobs.SellerBonds, asOf int64) *BondInfo {
	if b.Status != jobs.SellerBonded && b.Status != jobs.SellerNoBond {
		return nil
	}
	info := &BondInfo{Status: b.Status, Held: "0", Denom: Asset, Arbiters: []string{}, Takes: b.Takes, Taken: b.TakenUaeth, AsOf: asOf}
	if b.Status == jobs.SellerBonded {
		info.Held, info.LockedThrough = b.Uaeth, b.LockedThrough
		info.Arbiters = append(info.Arbiters, b.Arbiters...)
		info.Covered = b.CoveredUaeth
	}
	return info
}

// aetherExtra is the extra.aether this paywall states now, or nil.
func (p *Paywall) aetherExtra() *AetherExtra {
	if p.cfg.BondInfo == nil {
		return nil
	}
	if b := p.cfg.BondInfo(); b != nil {
		return &AetherExtra{Bond: b}
	}
	return nil
}
