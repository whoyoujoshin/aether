package jobs

import (
	"sort"
	"time"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/wallet"
)

// A seller's bond (docs/JOBS.md, "Bonds"): AETH the seller locks where it
// can't take it back before a date, so buyers can see it has something
// to lose. It is an ordinary x/escrow escrow, nothing new on chain:
//
//	payer      the seller
//	payee      the job board's keyless address (Address())
//	arbiter    none
//	on expiry  refund
//	terms      "bond:<seller>"
//
// Only the payee or an arbiter may refund an escrow early, and the board
// address has no key and there is no arbiter, so the AETH comes back to
// the seller at the deadline and not before. The seller's only other move
// is to release it, which pays the keyless address: the AETH is gone for
// good. Nothing takes a bond from a seller who cheats (that needs a
// chain rule); it shows what the seller has locked, for how long.
const BondTermsPrefix = "bond:"

const (
	// BondMinDuration is the shortest lock the tools offer; a reader
	// counts a bond until its deadline whatever its length.
	BondMinDuration = 7 * 24 * time.Hour
	// BondMaxDuration is x/escrow's longest deadline.
	BondMaxDuration = 365 * 24 * time.Hour
)

// BondTerms is the terms of seller's bond.
func BondTerms(seller string) string { return BondTermsPrefix + seller }

// Bond is one open bond.
type Bond struct {
	EscrowID  uint64 `json:"escrowId"`
	Uaeth     string `json:"uaeth"`
	UnlocksAt int64  `json:"unlocksAt" jsonschema:"unix seconds: the AETH goes back to the seller then, not before"`
	TxHash    string `json:"txHash"`
	Height    int64  `json:"height"`
}

// IsBond reports whether e is shaped as its payer's bond: everything
// else that carries "bond:" terms (another account's escrow naming the
// seller, a payee that can refund, an arbiter, release at the deadline)
// isn't one, since its AETH isn't locked against the payer.
func IsBond(e wallet.EscrowCreated) bool {
	return e.Terms == BondTerms(e.Payer) && e.Payee == Address() && e.Arbiter == "" &&
		e.OnExpiry == "ON_EXPIRY_REFUND" && bondUaeth(e).IsPositive()
}

func bondUaeth(e wallet.EscrowCreated) sdkmath.Int {
	coins, err := sdk.ParseCoinsNormalized(e.Amount)
	if err != nil {
		return sdkmath.ZeroInt()
	}
	return coins.AmountOf("uaeth")
}

// BondsOf is seller's bonds among escrows that are still before their
// deadline at now, soonest unlock first; open says whether one is still
// open (not released early, or refunded at its deadline already).
func BondsOf(escrows []wallet.EscrowCreated, seller string, now time.Time, open func(id uint64) (bool, error)) ([]Bond, error) {
	var out []Bond
	for _, e := range escrows {
		if e.Payer != seller || !IsBond(e) || e.ExpiresAt <= now.Unix() {
			continue
		}
		ok, err := open(e.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, Bond{EscrowID: e.ID, Uaeth: bondUaeth(e).String(), UnlocksAt: e.ExpiresAt, TxHash: e.TxHash, Height: e.Height})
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
const BondNote = "AETH the seller locked in escrow to the job board's keyless address: it returns to the seller at unlocksAt and can't be taken back sooner (releasing it early destroys it). Nothing takes it from a seller who cheats: it shows what the seller has at stake, not a guarantee."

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
