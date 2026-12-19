package jobs

import (
	"errors"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

func TestBonds(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	day := int64(24 * 3600)
	seller, other := "aether1seller", "aether1other"
	bond := func(id uint64, payer string, uaeth string, days int64) wallet.EscrowCreated {
		return wallet.EscrowCreated{ID: id, Payer: payer, Payee: Address(), Amount: uaeth + "uaeth",
			ExpiresAt: now.Unix() + days*day, OnExpiry: "ON_EXPIRY_REFUND", Terms: BondTerms(payer), TxHash: "T", Height: int64(id)}
	}
	escrows := []wallet.EscrowCreated{
		bond(1, seller, "5000000", 30),
		bond(2, seller, "20000000", 10),
		bond(3, other, "1000000", 30),  // another seller's
		bond(4, seller, "1000000", -1), // past its deadline
		bond(5, seller, "3000000", 60), // released early (not open)
	}
	notBonds := []func(*wallet.EscrowCreated){
		func(e *wallet.EscrowCreated) { e.Payee = "aether1someone" },                  // a payee that could refund it
		func(e *wallet.EscrowCreated) { e.Arbiter = "aether1arbiter" },                // an arbiter that could refund it
		func(e *wallet.EscrowCreated) { e.OnExpiry = "ON_EXPIRY_RELEASE" },            // never comes back
		func(e *wallet.EscrowCreated) { e.Terms = BondTerms(other) },                  // terms naming someone else
		func(e *wallet.EscrowCreated) { e.Amount = "5000000ibc/ABC" },                 // no AETH
		func(e *wallet.EscrowCreated) { e.Payer, e.Terms = other, BondTerms(seller) }, // someone else's money
	}
	for i, f := range notBonds {
		e := bond(uint64(10+i), seller, "9000000", 30)
		f(&e)
		require.False(t, IsBond(e), "case %d", i)
		escrows = append(escrows, e)
	}
	// Version B: a bond naming its arbiters, partly taken already.
	b6 := bond(6, seller, "4000000", 45)
	b6.Terms = BondTerms(seller, "aether1arb", "aether1arb2")
	require.True(t, IsBond(b6))
	escrows = append(escrows, b6)
	created := map[uint64]wallet.EscrowCreated{}
	for _, e := range escrows {
		created[e.ID] = e
	}
	open := func(id uint64) (sdk.Coins, bool, error) {
		if id == 5 {
			return nil, false, nil
		}
		if id == 6 {
			return sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_500_000)), true, nil
		}
		coins, err := sdk.ParseCoinsNormalized(created[id].Amount)
		return coins, true, err
	}

	bonds, err := BondsOf(escrows, seller, now, open)
	require.NoError(t, err)
	require.Equal(t, []uint64{2, 1, 6}, []uint64{bonds[0].EscrowID, bonds[1].EscrowID, bonds[2].EscrowID}, "soonest unlock first")
	require.Empty(t, bonds[0].Arbiters)
	require.Equal(t, []string{"aether1arb", "aether1arb2"}, bonds[2].Arbiters)
	require.Equal(t, "1500000", bonds[2].Uaeth, "what it holds now, not what it was posted with")
	rec := BondRecordOf(bonds)
	require.Equal(t, "26.5 AETH", rec.Bonded)
	require.Equal(t, "26500000", rec.Uaeth)
	require.Equal(t, now.Unix()+10*day, rec.LockedThrough)
	require.Nil(t, BondRecordOf(nil))

	none, err := BondsOf(escrows, "aether1nobody", now, open)
	require.NoError(t, err)
	require.Empty(t, none)

	_, err = BondsOf(escrows, seller, now, func(uint64) (sdk.Coins, bool, error) { return nil, false, errors.New("node down") })
	require.Error(t, err, "a read error isn't taken for no bond")
}
