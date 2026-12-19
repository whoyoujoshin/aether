package jobs

import (
	"sort"
	"time"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

// A seller's bond (docs/JOBS.md, "Bonds"): AETH the seller locks where it
// can't take it back before a date, so buyers can see it has something
// to lose. It is an ordinary x/escrow escrow:
//
//	payer      the seller
//	payee      the job board's keyless address (Address())
//	arbiter    none
//	on expiry  refund
//	terms      "bond:<seller>" or "bond:<seller>:<arbiter>[,<arbiter>]"
//
// Only the payee or an arbiter may refund an escrow early, and the board
// address has no key and there is no arbiter, so the AETH comes back to
// the seller at the deadline and not before. Releasing it early pays the
// keyless address: the AETH is gone for good.
//
// The arbiters named in the terms are the seller's consent (version B,
// x/escrow/bonds.go): once the chain's bond rule is on, a refund by one
// of them of a hire of this seller ("job:" terms) pays the buyer the
// hire's amount from the bond. A bond naming no arbiter is never taken
// from.
const BondTermsPrefix = escrow.BondTermsPrefix

const (
	// BondMinDuration is the shortest lock the tools offer; a reader
	// counts a bond until its deadline whatever its length.
	BondMinDuration = 7 * 24 * time.Hour
	// BondMaxDuration is x/escrow's longest deadline.
	BondMaxDuration = 365 * 24 * time.Hour
	// MaxBondArbiters is how many arbiters a bond may name.
	MaxBondArbiters = escrow.MaxBondArbiters
)

// BondTerms is the terms of seller's bond naming arbiters (none: a bond
// nothing can take from).
func BondTerms(seller string, arbiters ...string) string {
	return escrow.BondTerms(seller, arbiters...)
}

// Bond is one open bond.
type Bond struct {
	EscrowID uint64 `json:"escrowId"`
	// Uaeth is what the bond holds now: less than it was posted with if
	// arbiters have taken from it.
	Uaeth     string   `json:"uaeth"`
	UnlocksAt int64    `json:"unlocksAt" jsonschema:"unix seconds: what is left goes back to the seller then, not before"`
	Arbiters  []string `json:"arbiters,omitempty" jsonschema:"the arbiters that may take from it: a refund by one of them of a hire of this seller pays the buyer the hire's amount from it. None: nothing can take it"`
	TxHash    string   `json:"txHash"`
	Height    int64    `json:"height"`
}

// IsBond reports whether e is shaped as its payer's bond: everything
// else that carries "bond:" terms (another account's escrow naming the
// seller, a payee that can refund, an arbiter, release at the deadline)
// isn't one, since its AETH isn't locked against the payer.
func IsBond(e wallet.EscrowCreated) bool {
	seller, _, ok := escrow.ParseBondTerms(e.Terms)
	return ok && seller == e.Payer && e.Payee == Address() && e.Arbiter == "" &&
		e.OnExpiry == "ON_EXPIRY_REFUND" && bondUaeth(e).IsPositive()
}

// BondArbiters is the arbiters e's terms name.
func BondArbiters(e wallet.EscrowCreated) []string {
	_, arbiters, _ := escrow.ParseBondTerms(e.Terms)
	return arbiters
}

func bondUaeth(e wallet.EscrowCreated) sdkmath.Int {
	coins, err := sdk.ParseCoinsNormalized(e.Amount)
	if err != nil {
		return sdkmath.ZeroInt()
	}
	return coins.AmountOf("uaeth")
}

// BondHeld looks a bond up on chain: what it holds now, and whether it
// is still open (not released early, taken to nothing, or refunded at
// its deadline already).
type BondHeld func(id uint64) (held sdk.Coins, open bool, err error)

// BondsOf is seller's bonds among escrows that are still before their
// deadline at now and still hold AETH, soonest unlock first.
func BondsOf(escrows []wallet.EscrowCreated, seller string, now time.Time, held BondHeld) ([]Bond, error) {
	var out []Bond
	for _, e := range escrows {
		if e.Payer != seller || !IsBond(e) || e.ExpiresAt <= now.Unix() {
			continue
		}
		coins, ok, err := held(e.ID)
		if err != nil {
			return nil, err
		}
		if amt := coins.AmountOf("uaeth"); ok && amt.IsPositive() {
			out = append(out, Bond{EscrowID: e.ID, Uaeth: amt.String(), UnlocksAt: e.ExpiresAt, Arbiters: BondArbiters(e), TxHash: e.TxHash, Height: e.Height})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UnlocksAt < out[j].UnlocksAt })
	return out, nil
}

// BondRecord is what a buyer reads about a seller's bonds.
type BondRecord struct {
	Bonded string `json:"bonded" jsonschema:"all the seller's open bonds, e.g. \"25 AETH\""`
	Uaeth  string `json:"uaeth"`
	// LockedThrough is when the first of them unlocks: until then all of
	// Bonded is locked.
	LockedThrough int64  `json:"lockedThrough" jsonschema:"unix seconds: until then every bond listed is still locked"`
	Bonds         []Bond `json:"bonds"`
	Note          string `json:"note"`
}

// BondNote says what a bond is and isn't.
const BondNote = "AETH the seller locked in escrow to the job board's keyless address: what is left returns to the seller at unlocksAt and can't be taken back sooner (releasing it early destroys it). A bond that names arbiters pays a buyer from it when one of those arbiters refunds that buyer's hire of this seller, once the chain's bond rule is on (docs/JOBS.md, Bonds); a bond naming none is never taken from, so it shows what the seller has at stake, not a guarantee."

// BondRecordOf sums bonds (nil for none).
func BondRecordOf(bonds []Bond) *BondRecord {
	if len(bonds) == 0 {
		return nil
	}
	total := sdkmath.ZeroInt()
	for _, b := range bonds {
		n, _ := sdkmath.NewIntFromString(b.Uaeth)
		total = total.Add(n)
	}
	return &BondRecord{
		Bonded: wallet.FormatAeth(total) + " AETH", Uaeth: total.String(),
		LockedThrough: bonds[0].UnlocksAt, Bonds: bonds, Note: BondNote,
	}
}
