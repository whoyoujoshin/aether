package directory

import (
	sdkmath "cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/wallet"
)

// OpenerAccount is aether-1's account opener (cmd/faucet --opener), which
// sends 0.001 AETH to every account it opens. A payee it opened received
// that before anyone bought anything, so it is never a purchase. Shared
// with the TypeScript and Python clients through clients/testdata/opener.json.
const OpenerAccount = "aether1ey6gvlzhaw2qvfde2uhvk2ghwdajaaljuzp52g92rutgz3v8sftqqa9nwz"

// NotPurchase reports whether a payment from `from` is never counted as a
// purchase: the opener's opening transfer.
func NotPurchase(from string) bool { return from == OpenerAccount }

// PaymentFits reports whether a payment of `amount` can be attributed to a
// service charging `price`, given every listed price that shares the payee
// (including this service's own price).
//
// Invoice memos are hashes, so the chain does not name which service a
// payment bought. When several services share a payee, a payment is
// attributed to the listings whose price is the highest price the payment
// covers. A 500 uaeth payment then counts for services priced 500, not for
// hello at 1 uaeth or the arbiter at 20 AETH.
func PaymentFits(amount, price sdkmath.Int, siblingPrices []sdkmath.Int) bool {
	if amount.IsNil() || price.IsNil() || !price.IsPositive() || amount.LT(price) {
		return false
	}
	maxCovered := price
	for _, p := range siblingPrices {
		if p.IsNil() || !p.IsPositive() {
			continue
		}
		if amount.GTE(p) && p.GT(maxCovered) {
			maxCovered = p
		}
	}
	return price.Equal(maxCovered)
}

// ParsePrice reads a manifest price in base units. Zero and unparsable
// prices are refused.
func ParsePrice(s string) (sdkmath.Int, bool) {
	if s == "" {
		return sdkmath.Int{}, false
	}
	n, ok := sdkmath.NewIntFromString(s)
	if !ok || !n.IsPositive() {
		return sdkmath.Int{}, false
	}
	return n, true
}

// FilterPayments keeps the payments Assess should count for one listing.
// unique is true when this payee has only one listing in denom: every
// payment still goes to Assess, which skips failures and self-pays as
// before. When several listings share the payee, PaymentFits decides.
func FilterPayments(paid []wallet.IncomingPayment, payTo, denom string, price sdkmath.Int, siblings []sdkmath.Int, unique bool) []wallet.IncomingPayment {
	if unique {
		return paid
	}
	out := make([]wallet.IncomingPayment, 0, len(paid))
	for _, p := range paid {
		if p.Code != 0 || p.From == "" || p.From == payTo || NotPurchase(p.From) {
			continue
		}
		if PaymentFits(p.Amount.AmountOf(denom), price, siblings) {
			out = append(out, p)
		}
	}
	return out
}
