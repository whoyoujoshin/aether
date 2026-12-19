package escrow

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

var (
	board    = sdk.AccAddress("escrow_test_board___")
	arbiter2 = sdk.AccAddress("escrow_test_arbiter2").String()
)

// bondFixture: the escrow fixture with the bond rule (on unless off is
// set), the seller (payee in the default messages) funded.
func bondFixture(t *testing.T, on *bool) *fixture {
	f := setup(t)
	f.bank.balances[payee] = aeth(100_000_000).Add(sdk.NewCoin("usdc", math.NewInt(100_000_000)))
	f.bank.balances[payer] = f.bank.balances[payer].Add(sdk.NewCoin("usdc", math.NewInt(100_000_000)))
	f.k = f.k.WithBondRule(board, func(sdk.Context) bool { return on == nil || *on })
	f.srv = NewMsgServerImpl(f.k)
	return f
}

// bond posts seller's (payee's) bond.
func (f *fixture) bond(t *testing.T, amt sdk.Coins, terms string, mut ...func(*MsgCreateEscrow)) uint64 {
	t.Helper()
	m := &MsgCreateEscrow{Payer: payee, Payee: board.String(), Amount: amt,
		ExpiresAt: start.Add(30 * 24 * time.Hour).Unix(), OnExpiry: ON_EXPIRY_REFUND, Terms: terms}
	for _, fn := range mut {
		fn(m)
	}
	res, err := f.srv.CreateEscrow(f.ctx, m)
	require.NoError(t, err)
	return res.Id
}

// hire is the buyer (payer) hiring the seller with arbiter.
func (f *fixture) hire(t *testing.T, amt sdk.Coins, mut ...func(*MsgCreateEscrow)) uint64 {
	return f.create(t, append([]func(*MsgCreateEscrow){func(m *MsgCreateEscrow) {
		m.Amount, m.Terms = amt, "job:0123456789abcdef"
	}}, mut...)...)
}

func (f *fixture) refund(t *testing.T, id uint64, by string) sdk.Context {
	t.Helper()
	ctx := f.at(time.Minute)
	_, err := f.srv.RefundEscrow(ctx, &MsgRefundEscrow{Sender: by, Id: id})
	require.NoError(t, err)
	return ctx
}

func (f *fixture) left(id uint64) int64 {
	e, ok := f.k.GetEscrow(f.ctx, id)
	if !ok {
		return -1
	}
	return e.Amount.AmountOf("uaeth").Int64()
}

func TestBonds_ArbiterRefundPaysBuyerFromBond(t *testing.T) {
	f := bondFixture(t, nil)
	b := f.bond(t, aeth(10_000_000), BondTerms(payee, arbiter))
	h := f.hire(t, aeth(4_000_000))
	before := f.balance(payer)

	ctx := f.refund(t, h, arbiter)
	require.EqualValues(t, before+8_000_000, f.balance(payer), "the hire back, and the same again from the bond")
	require.EqualValues(t, 6_000_000, f.left(b))
	require.EqualValues(t, 6_000_000, f.balance("module:escrow"))

	var ev sdk.Event
	for _, e := range ctx.EventManager().Events() {
		if e.Type == EventTypeBondTaken {
			ev = e
		}
	}
	attrs := map[string]string{}
	for _, a := range ev.Attributes {
		attrs[a.Key] = a.Value
	}
	require.Equal(t, map[string]string{"id": "1", "hire_id": "2", "seller": payee, "buyer": payer, "arbiter": arbiter, "amount": "4000000uaeth"}, attrs)
}

func TestBonds_TakesNothingWithoutTheSellersConsentOrARuling(t *testing.T) {
	off := false
	for name, tc := range map[string]struct {
		on    *bool
		terms string
		by    string
		hire  func(*MsgCreateEscrow)
		bond  func(*MsgCreateEscrow)
	}{
		"version A bond":            {terms: BondTerms(payee), by: arbiter},
		"bond names another":        {terms: BondTerms(payee, arbiter2), by: arbiter},
		"seller refunds":            {terms: BondTerms(payee, arbiter), by: payee},
		"rule off":                  {on: &off, terms: BondTerms(payee, arbiter), by: arbiter},
		"not a hire":                {terms: BondTerms(payee, arbiter), by: arbiter, hire: func(m *MsgCreateEscrow) { m.Terms = "invoice #42" }},
		"another denom":             {terms: BondTerms(payee, arbiter), by: arbiter, hire: func(m *MsgCreateEscrow) { m.Amount = sdk.NewCoins(sdk.NewCoin("usdc", math.NewInt(4_000_000))) }},
		"bond payee not the board":  {terms: BondTerms(payee, arbiter), by: arbiter, bond: func(m *MsgCreateEscrow) { m.Payee = other }},
		"bond with an arbiter":      {terms: BondTerms(payee, arbiter), by: arbiter, bond: func(m *MsgCreateEscrow) { m.Arbiter = arbiter2 }},
		"bond released at expiry":   {terms: BondTerms(payee, arbiter), by: arbiter, bond: func(m *MsgCreateEscrow) { m.OnExpiry = ON_EXPIRY_RELEASE }},
		"terms name another seller": {terms: BondTerms(other, arbiter), by: arbiter},
	} {
		t.Run(name, func(t *testing.T) {
			f := bondFixture(t, tc.on)
			var bm []func(*MsgCreateEscrow)
			if tc.bond != nil {
				bm = append(bm, tc.bond)
			}
			b := f.bond(t, aeth(10_000_000), tc.terms, bm...)
			var hm []func(*MsgCreateEscrow)
			if tc.hire != nil {
				hm = append(hm, tc.hire)
			}
			h := f.hire(t, aeth(4_000_000), hm...)
			f.refund(t, h, tc.by)
			require.EqualValues(t, 10_000_000, f.left(b))
		})
	}
}

func TestBonds_OldestFirstAndEmptiedBondsClose(t *testing.T) {
	f := bondFixture(t, nil)
	b1 := f.bond(t, aeth(3_000_000), BondTerms(payee, arbiter))
	other := f.bond(t, aeth(9_000_000), BondTerms(payee, arbiter2))
	b2 := f.bond(t, aeth(5_000_000), BondTerms(payee, arbiter2, arbiter))
	h := f.hire(t, aeth(7_000_000))
	open := f.k.OpenCount(f.ctx, sdk.MustAccAddressFromBech32(payee))
	before := f.balance(payer)

	f.refund(t, h, arbiter)
	require.EqualValues(t, -1, f.left(b1), "taken to nothing: closed")
	require.EqualValues(t, 1_000_000, f.left(b2))
	require.EqualValues(t, 9_000_000, f.left(other), "names only arbiter2")
	require.EqualValues(t, before+14_000_000, f.balance(payer))
	require.EqualValues(t, open-1, f.k.OpenCount(f.ctx, sdk.MustAccAddressFromBech32(payee)))

	// What is left still goes back to the seller at the deadline.
	sellerBefore := f.balance(payee)
	f.k.ProcessExpired(f.at(31 * 24 * time.Hour))
	require.EqualValues(t, sellerBefore+1_000_000+9_000_000, f.balance(payee))
	require.EqualValues(t, 0, f.balance("module:escrow"))
}

func TestBonds_ShortBondPaysWhatItHas(t *testing.T) {
	f := bondFixture(t, nil)
	b := f.bond(t, aeth(1_000_000), BondTerms(payee, arbiter))
	h := f.hire(t, aeth(4_000_000))
	before := f.balance(payer)
	f.refund(t, h, arbiter)
	require.EqualValues(t, -1, f.left(b))
	require.EqualValues(t, before+5_000_000, f.balance(payer))
}

func TestBonds_USDCBondCoversUSDCHires(t *testing.T) {
	f := bondFixture(t, nil)
	usdc := func(n int64) sdk.Coins { return sdk.NewCoins(sdk.NewCoin("usdc", math.NewInt(n))) }
	b := f.bond(t, usdc(10_000_000), BondTerms(payee, arbiter))
	h := f.hire(t, usdc(2_000_000))
	before := f.bank.balances[payer].AmountOf("usdc").Int64()
	f.refund(t, h, arbiter)
	e, _ := f.k.GetEscrow(f.ctx, b)
	require.EqualValues(t, 8_000_000, e.Amount.AmountOf("usdc").Int64())
	require.EqualValues(t, before+4_000_000, f.bank.balances[payer].AmountOf("usdc").Int64())
}

func TestParseBondTerms(t *testing.T) {
	for terms, want := range map[string]struct {
		seller   string
		arbiters []string
		ok       bool
	}{
		"bond:S":       {"S", nil, true},
		"bond:S:A":     {"S", []string{"A"}, true},
		"bond:S:A,B":   {"S", []string{"A", "B"}, true},
		"bond:S:A,B,C": {},
		"bond:S:":      {},
		"bond:S:A,A":   {},
		"bond:S:S":     {},
		"bond:S:A,":    {},
		"bond:":        {},
		"job:x":        {},
		"bond::A":      {},
	} {
		s, a, ok := ParseBondTerms(terms)
		require.Equal(t, want.ok, ok, terms)
		if ok {
			require.Equal(t, want.seller, s, terms)
			require.Equal(t, want.arbiters, a, terms)
		}
	}
	require.Equal(t, "bond:S:A,B", BondTerms("S", "A", "B"))
	require.Equal(t, "bond:S", BondTerms("S"))
	// Two of Aether's 32-byte addresses and the seller's fit the limit.
	long := sdk.MustBech32ifyAddressBytes("aether", make([]byte, 32))
	require.LessOrEqual(t, len(BondTerms(long, long, long)), MaxTermsLength)
}
