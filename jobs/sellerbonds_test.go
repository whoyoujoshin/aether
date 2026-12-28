package jobs

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

func TestSellerBonds_BondedNoBondAndTaken(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	day := int64(86400)
	bonded, plain, nobody := "aether1bonded", "aether1plain", "aether1nobody"
	bond := func(id uint64, payer, amount string, days int64, arbiters ...string) wallet.EscrowCreated {
		return wallet.EscrowCreated{ID: id, Payer: payer, Payee: Address(), Amount: amount, ExpiresAt: now.Unix() + days*day,
			OnExpiry: "ON_EXPIRY_REFUND", Terms: BondTerms(payer, arbiters...), TxHash: "B", Height: int64(100 + id)}
	}
	escrows := []wallet.EscrowCreated{
		bond(1, bonded, "5000000uaeth", 30),                                // names nobody
		bond(2, bonded, "20000000uaeth", 10, "aether1arby", "aether1arbx"), // partly taken below
		bond(3, bonded, "1000000uaeth", -1, "aether1arbz"),                 // past its deadline
		bond(4, plain, "9000000uaeth", 30),                                 // closed on chain
	}
	held := func(id uint64) (sdk.Coins, bool, error) {
		switch id {
		case 2:
			return sdk.NewCoins(sdk.NewInt64Coin("uaeth", 18_000_000)), true, nil
		case 4:
			return nil, false, nil
		}
		for _, e := range escrows {
			if e.ID == id {
				c, _ := sdk.ParseCoinsNormalized(e.Amount)
				return c, true, nil
			}
		}
		return nil, false, nil
	}
	takes := []wallet.BondTake{
		{BondID: 2, HireID: 40, Seller: bonded, Buyer: "aether1buyer", Arbiter: "aether1arbx", Amount: "2000000uaeth", TxHash: "T1", Height: 300},
		{BondID: 9, HireID: 41, Seller: plain, Buyer: "aether1buyer", Arbiter: "aether1arbx", Amount: "500000uaeth", TxHash: "T2", Height: 310},
	}
	got, err := SellerBondsFor(escrows, takes, []string{bonded, plain, nobody, bonded}, now, held)
	require.NoError(t, err)
	require.Len(t, got, 3)

	require.Equal(t, SellerBonds{
		Status: SellerBonded, Bonded: "23 AETH", Uaeth: "23000000", Covered: "18 AETH", CoveredUaeth: "18000000",
		Arbiters: []string{"aether1arbx", "aether1arby"}, Bonds: 2, LockedThrough: now.Unix() + 10*day,
		Takes: 1, Taken: "2 AETH", TakenUaeth: "2000000", LastTakeAt: 300, Note: SellerBondedNote,
	}, got[bonded])

	// A seller whose bond is gone but whose takes remain: no bond, said
	// plainly, with the takes still against it.
	require.Equal(t, SellerBonds{Status: SellerNoBond, Takes: 1, Taken: "0.5 AETH", TakenUaeth: "500000", LastTakeAt: 310, Note: SellerNoBondNote}, got[plain])
	require.Equal(t, SellerBonds{Status: SellerNoBond, Note: SellerNoBondNote}, got[nobody])

	// "no bond" is never an omitted field.
	bz, _ := json.Marshal(got[nobody])
	require.JSONEq(t, `{"status":"no bond","takes":0,"note":`+string(mustJSON(SellerNoBondNote))+`}`, string(bz))

	// A node that can't say what a bond holds is an error, not "no bond".
	_, err = SellerBondsFor(escrows, takes, []string{bonded}, now, func(uint64) (sdk.Coins, bool, error) { return nil, false, errors.New("node down") })
	require.Error(t, err)
	require.Equal(t, SellerBondUnknown, SellerBondsUnknown().Status)
}

func mustJSON(v any) []byte {
	bz, _ := json.Marshal(v)
	return bz
}
