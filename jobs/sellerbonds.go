package jobs

import (
	"sort"
	"time"

	sdkmath "cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/wallet"
)

// What a buyer reads about a seller's bonds at the point of purchase
// (find_services, the explorer's services page, a paywall's 402): one
// small object per seller, present whether or not there is a bond, so
// "no bond" is said and never left out.

const (
	// SellerBonded: the seller has at least one open bond.
	SellerBonded = "bonded"
	// SellerNoBond: the chain was read and the seller has none.
	SellerNoBond = "no bond"
	// SellerBondUnknown: the chain couldn't be read. Not "no bond".
	SellerBondUnknown = "unknown"
)

// SellerBonds is a seller's bonds and the takes against them, summed.
type SellerBonds struct {
	Status string `json:"status" jsonschema:"bonded, \"no bond\" (the chain was read and this seller has none), or unknown (the chain couldn't be read)"`
	Bonded string `json:"bonded,omitempty" jsonschema:"everything its open bonds hold now, e.g. \"25 AETH\""`
	Uaeth  string `json:"uaeth,omitempty"`
	// Covered is the part of Uaeth in bonds that name an arbiter: only
	// that part can ever pay a buyer.
	Covered      string   `json:"covered,omitempty" jsonschema:"the part of bonded held in bonds that name an arbiter, e.g. \"20 AETH\": only that part can pay a buyer, and only through a hire (a job-board escrow) one of those arbiters refunds"`
	CoveredUaeth string   `json:"coveredUaeth,omitempty"`
	Arbiters     []string `json:"arbiters,omitempty" jsonschema:"the arbiters its bonds name, between them"`
	Bonds        int      `json:"bonds,omitempty" jsonschema:"how many open bonds"`
	// LockedThrough is the soonest unlock among them.
	LockedThrough int64 `json:"lockedThrough,omitempty" jsonschema:"unix seconds: until then all of bonded is locked"`

	Takes      int    `json:"takes" jsonschema:"how many times an arbiter's refund of a hire of this seller took from its bonds to repay the buyer"`
	Taken      string `json:"taken,omitempty" jsonschema:"everything taken, e.g. \"4 AETH\""`
	TakenUaeth string `json:"takenUaeth,omitempty"`
	LastTakeAt int64  `json:"lastTakeAt,omitempty" jsonschema:"block height of the newest take"`

	Note string `json:"note"`
}

// The notes a SellerBonds carries, by status.
const (
	SellerBondedNote  = "A bond is AETH the seller can't take back before lockedThrough. It does not insure a direct purchase: it pays a buyer only when one of the arbiters it names refunds that buyer's hire of this seller (an escrow with job terms, docs/JOBS.md, Bonds). At a paywall it shows what the seller has at stake and, with takes, how arbiters have ruled on it."
	SellerNoBondNote  = "This seller has locked no bond: nothing of its own is at stake beyond this sale. Its payment counts and ratings are the other signals."
	SellerUnknownNote = "The chain couldn't be read for this seller's bonds just now: this is not \"no bond\". Ask again."
)

// SellerBondsOf sums a seller's open bonds (rec, nil for none) and the
// takes against it (takes, nil for none).
func SellerBondsOf(rec *BondRecord, takes *BondTakeRecord) SellerBonds {
	out := SellerBonds{Status: SellerNoBond, Note: SellerNoBondNote}
	if rec != nil && len(rec.Bonds) > 0 {
		out.Status, out.Note = SellerBonded, SellerBondedNote
		out.Bonded, out.Uaeth, out.Bonds, out.LockedThrough = rec.Bonded, rec.Uaeth, len(rec.Bonds), rec.LockedThrough
		covered := sdkmath.ZeroInt()
		seen := map[string]bool{}
		for _, b := range rec.Bonds {
			if len(b.Arbiters) == 0 {
				continue
			}
			if n, ok := sdkmath.NewIntFromString(b.Uaeth); ok {
				covered = covered.Add(n)
			}
			for _, a := range b.Arbiters {
				if !seen[a] {
					seen[a] = true
					out.Arbiters = append(out.Arbiters, a)
				}
			}
		}
		sort.Strings(out.Arbiters)
		out.Covered, out.CoveredUaeth = wallet.FormatAeth(covered)+" AETH", covered.String()
	}
	if takes != nil {
		out.Takes, out.Taken, out.TakenUaeth, out.LastTakeAt = takes.Times, takes.Taken, takes.Uaeth, takes.LastAt
	}
	return out
}

// SellerBondsUnknown is what a listing says when the chain couldn't be
// read.
func SellerBondsUnknown() SellerBonds {
	return SellerBonds{Status: SellerBondUnknown, Note: SellerUnknownNote}
}

// SellerBondsFor is SellerBondsOf for each of sellers: escrows are the
// chain's escrows with bond terms, takes its bond takes, held what each
// bond holds now.
func SellerBondsFor(escrows []wallet.EscrowCreated, takes []wallet.BondTake, sellers []string, now time.Time, held BondHeld) (map[string]SellerBonds, error) {
	out := make(map[string]SellerBonds, len(sellers))
	for _, s := range sellers {
		if _, done := out[s]; done {
			continue
		}
		bonds, err := BondsOf(escrows, s, now, held)
		if err != nil {
			return nil, err
		}
		out[s] = SellerBondsOf(BondRecordOf(bonds), BondTakeRecordOf(takes, s))
	}
	return out, nil
}
