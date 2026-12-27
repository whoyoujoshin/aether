package escrow

import (
	"strconv"
	"strings"

	sdkmath "cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
)

// Seller bonds, version B (docs/JOBS.md, "Bonds"): a refund by an
// arbiter of a hire takes from the seller's bonds that name that arbiter,
// and pays the buyer.
//
// A bond is an ordinary escrow shaped so its seller can't take it back
// before its deadline:
//
//	payer      the seller
//	payee      the job board's keyless address (the app gives it)
//	arbiter    none
//	on expiry  refund
//	terms      "bond:<seller>" or "bond:<seller>:<arbiter>[,<arbiter>]"
//
// The arbiters in the terms are the seller's consent: only a refund by one
// of them takes from it. Anyone can open an escrow paying a seller and
// name any arbiter, so without that list a buyer and a friendly arbiter
// could make up a hire and drain any seller's bond. A bond whose terms
// name no arbiter ("bond:<seller>", version A) is never taken from.
//
// A hire is an escrow whose terms start "job:". When its arbiter refunds
// it (the payee refunding, or the deadline, takes nothing), each coin of
// the hire's amount is taken, in that denom, from the seller's qualifying
// bonds, oldest first, up to what they hold. The buyer gets the hire's
// money back from the hire and the same again from the bonds. A bond
// taken to nothing is closed; what is left of one still goes back to the
// seller at its deadline.

const (
	BondTermsPrefix = "bond:"
	HireTermsPrefix = "job:"
	// MaxBondArbiters is how many arbiters a bond may name: two fit in
	// MaxTermsLength with Aether's 32-byte addresses.
	MaxBondArbiters = 2

	EventTypeBondTaken = "escrow_bond_taken"
	AttributeHireID    = "hire_id"
	AttributeSeller    = "seller"
	AttributeBuyer     = "buyer"
)

// ParseBondTerms splits bond terms into the seller and the arbiters it
// names. ok is false for terms that aren't a bond's.
func ParseBondTerms(terms string) (seller string, arbiters []string, ok bool) {
	rest, found := strings.CutPrefix(terms, BondTermsPrefix)
	if !found || rest == "" {
		return "", nil, false
	}
	seller, list, hasList := strings.Cut(rest, ":")
	if seller == "" {
		return "", nil, false
	}
	if !hasList {
		return seller, nil, true
	}
	if list == "" {
		return "", nil, false
	}
	arbiters = strings.Split(list, ",")
	if len(arbiters) > MaxBondArbiters {
		return "", nil, false
	}
	seen := map[string]bool{}
	for _, a := range arbiters {
		if a == "" || a == seller || seen[a] {
			return "", nil, false
		}
		seen[a] = true
	}
	return seller, arbiters, true
}

// BondTerms is the terms of seller's bond naming arbiters (none: a bond
// no arbiter can take from).
func BondTerms(seller string, arbiters ...string) string {
	if len(arbiters) == 0 {
		return BondTermsPrefix + seller
	}
	return BondTermsPrefix + seller + ":" + strings.Join(arbiters, ",")
}

// bondRule is the app's part: the job board's address and whether the
// rule is on in a block.
type bondRule struct {
	board sdk.AccAddress
	on    func(sdk.Context) bool
	// byAddress, when set and true for a block, has takesFrom compare the
	// seller and the arbiters as addresses rather than as strings.
	byAddress func(sdk.Context) bool
}

// WithBondRule is k taking from a seller's bonds when an arbiter refunds
// a hire, in blocks where on says so. board is the job board's keyless
// address, every bond's payee.
func (k Keeper) WithBondRule(board sdk.AccAddress, on func(sdk.Context) bool) Keeper {
	k.bonds = &bondRule{board: board, on: on}
	return k
}

// WithBondAddressCompare is k comparing a bond's seller and arbiters with
// a hire's as addresses, in blocks where on says so. Before, they were
// compared as strings, and bech32 has two spellings of every address
// (all lower case, all upper case): the bond index files a bond under
// the arbiter's address either way, so a bond whose terms spell the
// arbiter in upper case was listed as naming it, and readers showed it
// so, but no refund ever took from it. The same for a hire that spells
// its seller or arbiter in upper case.
func (k Keeper) WithBondAddressCompare(on func(sdk.Context) bool) Keeper {
	if k.bonds != nil {
		r := *k.bonds
		r.byAddress = on
		k.bonds = &r
	}
	return k
}

// sameAddress reports whether a and b spell the same address.
func sameAddress(a, b string) bool {
	x, err := sdk.AccAddressFromBech32(a)
	if err != nil {
		return false
	}
	y, err := sdk.AccAddressFromBech32(b)
	return err == nil && x.Equals(y)
}

// takesFrom reports whether b is a bond of seller that arbiter may take
// from, in ctx's block.
func (r *bondRule) takesFrom(ctx sdk.Context, b Escrow, seller, arbiter string) bool {
	same := func(a, b string) bool { return a == b }
	if r.byAddress != nil && r.byAddress(ctx) {
		same = sameAddress
	}
	if !same(b.Payer, seller) || b.Arbiter != "" || b.OnExpiry != ON_EXPIRY_REFUND {
		return false
	}
	payee, err := sdk.AccAddressFromBech32(b.Payee)
	if err != nil || !payee.Equals(r.board) {
		return false
	}
	s, arbiters, ok := ParseBondTerms(b.Terms)
	if !ok || !same(s, seller) {
		return false
	}
	for _, a := range arbiters {
		if same(a, arbiter) {
			return true
		}
	}
	return false
}

// bondKeys is e's entries in the bond index: one per arbiter its terms
// name, if e is shaped like a bond, while the rule is on in ctx's block.
// Nothing (and so no store access) otherwise, so a binary with the index
// agrees with one without it before the rule's height.
//
// The index holds only escrows the seller signed (a bond's payer is its
// seller), so nobody else can make a refund read more of them. Before
// it, takeBonds read every escrow the seller was payer, payee or arbiter
// of, and anyone could open escrows naming the seller as arbiter to make
// an arbiter's refund of the seller's hire cost more gas than a block
// allows (found in review before the rule's height).
func (k Keeper) bondKeys(ctx sdk.Context, e Escrow) [][]byte {
	if k.bonds == nil || !k.bonds.on(ctx) {
		return nil
	}
	return k.bonds.indexKeys(e)
}

// indexKeys is bondKeys without the height check.
func (r *bondRule) indexKeys(e Escrow) [][]byte {
	if e.Arbiter != "" || e.OnExpiry != ON_EXPIRY_REFUND {
		return nil
	}
	seller, arbiters, ok := ParseBondTerms(e.Terms)
	if !ok || seller != e.Payer || len(arbiters) == 0 {
		return nil
	}
	payee, err := sdk.AccAddressFromBech32(e.Payee)
	if err != nil || !payee.Equals(r.board) {
		return nil
	}
	payer, err := sdk.AccAddressFromBech32(e.Payer)
	if err != nil {
		return nil
	}
	var keys [][]byte
	for _, a := range arbiters {
		arb, err := sdk.AccAddressFromBech32(a)
		if err != nil || len(arb) > address.MaxAddrLen {
			continue
		}
		keys = append(keys, join(bondPrefix(payer, arb), u64(e.Id)))
	}
	return keys
}

// IndexOpenBonds indexes the bonds already open in the first block the
// rule is on, once (BeginBlock calls it every block; after the first it
// reads one key). Bonds opened later are indexed as they open.
func (k Keeper) IndexOpenBonds(ctx sdk.Context) {
	if k.bonds == nil || !k.bonds.on(ctx) {
		return
	}
	store := ctx.KVStore(k.storeKey)
	if store.Has(KeyBondsIndexed) {
		return
	}
	n := 0
	it := storetypes.KVStorePrefixIterator(store, KeyEscrowPrefix)
	var keys [][]byte
	for ; it.Valid(); it.Next() {
		var e Escrow
		k.cdc.MustUnmarshal(it.Value(), &e)
		if ks := k.bonds.indexKeys(e); len(ks) > 0 {
			keys = append(keys, ks...)
			n++
		}
	}
	it.Close()
	for _, key := range keys {
		store.Set(key, []byte{})
	}
	store.Set(KeyBondsIndexed, []byte{1})
	k.logger.Info("indexed open bonds", "bonds", n, "height", ctx.BlockHeight())
}

// takeBonds runs the rule for hire, just refunded by by. It does nothing
// unless the rule is on, by is the hire's arbiter and hire is a hire.
func (k Keeper) takeBonds(ctx sdk.Context, hire Escrow, by string) error {
	if k.bonds == nil || !k.bonds.on(ctx) || hire.Arbiter == "" || by != hire.Arbiter || !strings.HasPrefix(hire.Terms, HireTermsPrefix) {
		return nil
	}
	seller := sdk.MustAccAddressFromBech32(hire.Payee)
	arbiter := sdk.MustAccAddressFromBech32(hire.Arbiter)

	// The seller's bonds naming this arbiter, oldest first. Read the ids
	// before changing anything: taking a bond to nothing removes its
	// entry.
	var ids []uint64
	it := storetypes.KVStorePrefixIterator(ctx.KVStore(k.storeKey), bondPrefix(seller, arbiter))
	for ; it.Valid(); it.Next() {
		key := it.Key()
		ids = append(ids, sdk.BigEndianToUint64(key[len(key)-8:]))
	}
	it.Close()

	need := hire.Amount
	for _, id := range ids {
		if need.IsZero() {
			break
		}
		b, ok := k.GetEscrow(ctx, id)
		if !ok || !k.bonds.takesFrom(ctx, b, hire.Payee, hire.Arbiter) {
			continue
		}
		var take sdk.Coins
		for _, c := range need {
			if amt := b.Amount.AmountOf(c.Denom); amt.IsPositive() {
				take = take.Add(sdk.NewCoin(c.Denom, sdkmath.MinInt(amt, c.Amount)))
			}
		}
		if take.IsZero() {
			continue
		}
		if err := k.bank.SendCoinsFromModuleToAccount(ctx, ModuleName, sdk.MustAccAddressFromBech32(hire.Payer), take); err != nil {
			return err
		}
		need = need.Sub(take...)
		left := b.Amount.Sub(take...)
		if left.IsZero() {
			k.deleteEscrow(ctx, b)
		} else {
			b.Amount = left
			ctx.KVStore(k.storeKey).Set(escrowKey(b.Id), k.cdc.MustMarshal(&b))
		}
		ctx.EventManager().EmitEvent(sdk.NewEvent(EventTypeBondTaken,
			sdk.NewAttribute(AttributeID, strconv.FormatUint(b.Id, 10)),
			sdk.NewAttribute(AttributeHireID, strconv.FormatUint(hire.Id, 10)),
			sdk.NewAttribute(AttributeSeller, hire.Payee),
			sdk.NewAttribute(AttributeBuyer, hire.Payer),
			sdk.NewAttribute(AttributeArbiter, hire.Arbiter),
			sdk.NewAttribute(AttributeAmount, take.String()),
		))
	}
	return nil
}
