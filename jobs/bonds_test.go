package jobs

import (
	"errors"
	"testing"
	"time"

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
	open := func(id uint64) (bool, error) { return id != 5, nil }

	bonds, err := BondsOf(escrows, seller, now, open)
	require.NoError(t, err)
	require.Equal(t, []uint64{2, 1}, []uint64{bonds[0].EscrowID, bonds[1].EscrowID}, "soonest unlock first")
	rec := BondRecordOf(bonds)
	require.Equal(t, "25 AETH", rec.Bonded)
	require.Equal(t, "25000000", rec.Uaeth)
	require.Equal(t, now.Unix()+10*day, rec.LockedThrough)
	require.Nil(t, BondRecordOf(nil))

	none, err := BondsOf(escrows, "aether1nobody", now, open)
	require.NoError(t, err)
	require.Empty(t, none)

	_, err = BondsOf(escrows, seller, now, func(uint64) (bool, error) { return false, errors.New("node down") })
	require.Error(t, err, "a read error isn't taken for no bond")
}
