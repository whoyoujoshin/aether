package wallet

import (
	"context"
	"fmt"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x/escrow"
)

func taken(bond, hire int, amount string) abci.Event {
	return abci.Event{Type: escrow.EventTypeBondTaken, Attributes: []abci.EventAttribute{
		{Key: escrow.AttributeID, Value: fmt.Sprint(bond)}, {Key: escrow.AttributeHireID, Value: fmt.Sprint(hire)},
		{Key: escrow.AttributeSeller, Value: "aether1seller"}, {Key: escrow.AttributeBuyer, Value: "aether1buyer"},
		{Key: escrow.AttributeArbiter, Value: "aether1arbiter"}, {Key: escrow.AttributeAmount, Value: amount},
	}}
}

func TestBondTakes(t *testing.T) {
	f := &fakeSearcher{}
	for i := 0; i < 120; i++ {
		f.all = append(f.all, &sdk.TxResponse{TxHash: fmt.Sprintf("TX%03d", i), Height: int64(10 + i), Events: []abci.Event{created(i, "other")}})
	}
	// One refund can take from two bonds.
	f.all[5].Events = []abci.Event{created(5, "x"), taken(1, 9, "1000000uaeth"), taken(2, 9, "500000uaeth")}
	f.all[110].Events = []abci.Event{taken(3, 40, "2000000uaeth")}
	f.all[111].Code = 5
	f.all[111].Events = []abci.Event{taken(4, 41, "1uaeth")}

	got, err := bondTakes(context.Background(), f, 1, 1000)
	require.NoError(t, err)
	require.Len(t, got, 3, "every take on every page, from transactions that succeeded")
	require.Equal(t, BondTake{BondID: 1, HireID: 9, Seller: "aether1seller", Buyer: "aether1buyer", Arbiter: "aether1arbiter",
		Amount: "1000000uaeth", TxHash: "TX005", Height: 15}, got[0])
	require.Equal(t, uint64(2), got[1].BondID)
	require.Equal(t, uint64(3), got[2].BondID)
	require.Equal(t, "escrow_bond_taken.seller CONTAINS 'aether1' AND tx.height>=1", f.queries[0])
}
