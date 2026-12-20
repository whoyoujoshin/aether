package jobs

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

func TestBondTakeRecordOf(t *testing.T) {
	takes := []wallet.BondTake{
		{BondID: 1, HireID: 9, Seller: "s", Buyer: "b1", Arbiter: "a", Amount: "1000000uaeth", Height: 10},
		{BondID: 2, HireID: 9, Seller: "s", Buyer: "b1", Arbiter: "a", Amount: "500000uaeth", Height: 10},
		{BondID: 3, HireID: 12, Seller: "s", Buyer: "b2", Arbiter: "a", Amount: "2000000uaeth", Height: 30},
		{BondID: 4, HireID: 13, Seller: "other", Buyer: "b2", Arbiter: "a", Amount: "7uaeth", Height: 40},
	}
	require.Nil(t, BondTakeRecordOf(takes, "nobody"))
	r := BondTakeRecordOf(takes, "s")
	require.Equal(t, 3, r.Times)
	require.Equal(t, 2, r.Hires, "one refund taking from two bonds is one hire")
	require.Equal(t, 2, r.Buyers)
	require.Equal(t, "3500000", r.Uaeth)
	require.Equal(t, "3.5 AETH", r.Taken)
	require.Equal(t, int64(30), r.LastAt)
	require.Equal(t, uint64(3), r.Takes[0].BondID, "newest first")
	require.Len(t, BondTakesFor(takes, []string{"s", "other", "nobody"}), 2)
	require.Nil(t, BondTakesFor(takes, []string{"nobody"}))
}
