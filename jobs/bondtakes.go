package jobs

import (
	"sort"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/wallet"
)

// MaxBondTakesListed is how many of a seller's takes a record lists,
// newest first; the counts cover them all.
const MaxBondTakesListed = 20

// BondTakeRecord is what a buyer reads about the times arbiters took
// from a seller's bonds: each is a hire an arbiter the seller's bond
// named ruled against the seller, so its buyer was paid from the bond.
type BondTakeRecord struct {
	Times  int    `json:"times" jsonschema:"how many times an arbiter's refund of a hire of this seller took from its bonds"`
	Hires  int    `json:"hires" jsonschema:"how many different hires those takes paid"`
	Buyers int    `json:"buyers" jsonschema:"how many different buyers were paid from its bonds"`
	Taken  string `json:"taken" jsonschema:"everything taken from its bonds, e.g. \"4 AETH\""`
	Uaeth  string `json:"uaeth"`
	LastAt int64  `json:"lastAt" jsonschema:"the block height of the newest take"`
	// Takes are the newest MaxBondTakesListed, newest first.
	Takes []wallet.BondTake `json:"takes"`
	Note  string            `json:"note"`
}

// BondTakeNote says what a take means.
const BondTakeNote = "Each take is a hire of this seller that an arbiter its bond named refunded: the chain paid the buyer the hire's amount again from the seller's bond (docs/JOBS.md, Bonds). It records that arbiter's ruling against the seller, not the arbiter's honesty: check the arbiter's record too."

// BondTakeRecordOf is seller's record among takes (nil for none).
func BondTakeRecordOf(takes []wallet.BondTake, seller string) *BondTakeRecord {
	var mine []wallet.BondTake
	for _, t := range takes {
		if t.Seller == seller {
			mine = append(mine, t)
		}
	}
	if len(mine) == 0 {
		return nil
	}
	sort.SliceStable(mine, func(i, j int) bool { return mine[i].Height > mine[j].Height })
	total := sdkmath.ZeroInt()
	hires, buyers := map[uint64]bool{}, map[string]bool{}
	for _, t := range mine {
		if coins, err := sdk.ParseCoinsNormalized(t.Amount); err == nil {
			total = total.Add(coins.AmountOf("uaeth"))
		}
		hires[t.HireID] = true
		buyers[t.Buyer] = true
	}
	listed := mine
	if len(listed) > MaxBondTakesListed {
		listed = listed[:MaxBondTakesListed]
	}
	return &BondTakeRecord{
		Times: len(mine), Hires: len(hires), Buyers: len(buyers),
		Taken: wallet.FormatAeth(total) + " AETH", Uaeth: total.String(), LastAt: mine[0].Height,
		Takes: append([]wallet.BondTake(nil), listed...), Note: BondTakeNote,
	}
}

// BondTakesFor is the take record of each seller that has one.
func BondTakesFor(takes []wallet.BondTake, sellers []string) map[string]*BondTakeRecord {
	var out map[string]*BondTakeRecord
	for _, s := range sellers {
		if rec := BondTakeRecordOf(takes, s); rec != nil {
			if out == nil {
				out = map[string]*BondTakeRecord{}
			}
			out[s] = rec
		}
	}
	return out
}
