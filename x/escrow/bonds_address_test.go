package escrow

import (
	"strings"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// bech32 spells every address two ways, all lower case and all upper
// case. The bond index files a bond under its arbiter's address, so a
// bond whose terms spell the arbiter in upper case is listed as naming
// it; compared as strings, no refund ever took from it. From the app's
// height the comparison is by address.
func TestBonds_ArbiterSpelledInUpperCaseIsTheSameArbiter(t *testing.T) {
	for _, byAddress := range []bool{false, true} {
		f := bondFixture(t, nil)
		f.k = f.k.WithBondAddressCompare(func(sdk.Context) bool { return byAddress })
		f.srv = NewMsgServerImpl(f.k)

		b := f.bond(t, aeth(10_000_000), BondTerms(payee, strings.ToUpper(arbiter)))
		require.True(t, f.ctx.KVStore(f.k.storeKey).Has(join(bondPrefix(sdk.MustAccAddressFromBech32(payee), sdk.MustAccAddressFromBech32(arbiter)), u64(b))),
			"the index files the bond under the arbiter's address, however the terms spell it")
		h := f.hire(t, aeth(4_000_000))
		before := f.balance(payer)
		f.refund(t, h, arbiter)

		if byAddress {
			require.EqualValues(t, before+8_000_000, f.balance(payer), "the hire back, and the same again from the bond")
			require.EqualValues(t, 6_000_000, f.left(b))
		} else {
			require.EqualValues(t, before+4_000_000, f.balance(payer), "before the height: compared as strings, the bond is never taken from")
			require.EqualValues(t, 10_000_000, f.left(b))
		}
	}
}

// The same for a hire that spells its seller in upper case (as a QR code
// of an address does).
func TestBonds_SellerSpelledInUpperCaseIsTheSameSeller(t *testing.T) {
	for _, byAddress := range []bool{false, true} {
		f := bondFixture(t, nil)
		f.k = f.k.WithBondAddressCompare(func(sdk.Context) bool { return byAddress })
		f.srv = NewMsgServerImpl(f.k)

		b := f.bond(t, aeth(10_000_000), BondTerms(payee, arbiter))
		h := f.hire(t, aeth(4_000_000), func(m *MsgCreateEscrow) { m.Payee = strings.ToUpper(payee) })
		before := f.balance(payer)
		f.refund(t, h, arbiter)

		if byAddress {
			require.EqualValues(t, before+8_000_000, f.balance(payer))
			require.EqualValues(t, 6_000_000, f.left(b))
		} else {
			require.EqualValues(t, before+4_000_000, f.balance(payer), "before the height the upper-case spelling dodges the bond")
			require.EqualValues(t, 10_000_000, f.left(b))
		}
	}
}

// Another arbiter, however spelled, still takes nothing.
func TestBonds_AddressCompareStillNeedsTheNamedArbiter(t *testing.T) {
	f := bondFixture(t, nil)
	f.k = f.k.WithBondAddressCompare(func(sdk.Context) bool { return true })
	f.srv = NewMsgServerImpl(f.k)
	b := f.bond(t, aeth(10_000_000), BondTerms(payee, strings.ToUpper(arbiter2)))
	h := f.hire(t, aeth(4_000_000))
	before := f.balance(payer)
	f.refund(t, h, arbiter)
	require.EqualValues(t, before+4_000_000, f.balance(payer))
	require.EqualValues(t, 10_000_000, f.left(b))
}
