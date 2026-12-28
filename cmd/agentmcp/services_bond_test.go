package main

import (
	"context"
	"encoding/json"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// find_services shows each listing's payee's bonds, read from the chain:
// a seller with a bond naming an arbiter, the same seller after a take,
// and a seller with none, which says "no bond".
func TestFindServices_ShowsThePayeesBonds(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	resetDirectory(t)
	ctx := context.Background()
	dir := t.TempDir()
	arbiter := as(t, dir, "arbiter")
	plain := sdk.AccAddress("seller_plain________").String()

	bonded := as(t, dir, "seller")
	_, bond, err := toolPostBond(ctx, nil, postBondInput{Amount: "0.5 AETH", Arbiters: []string{arbiter}, IdempotencyKey: "b1", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, bond.Status, bond.Message)

	weather := manifestAt(t, paywall.Manifest{X402Version: 1, Name: "Weather", Network: chainID, PayTo: bonded, Price: "20000", Schemes: []string{"aether-memo"}})
	translate := manifestAt(t, paywall.Manifest{X402Version: 1, Name: "Translate", Network: chainID, PayTo: plain, Price: "300000", Schemes: []string{"aether-memo"}})
	one := sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))
	f.fakeChain.mu.Lock()
	f.fakeChain.payments = append(f.fakeChain.payments,
		wallet.IncomingPayment{Hash: "A", Height: 10, From: bonded, Memo: directory.AnnouncePrefix + weather, Amount: one},
		wallet.IncomingPayment{Hash: "B", Height: 11, From: plain, Memo: directory.AnnouncePrefix + translate, Amount: one})
	f.fakeChain.mu.Unlock()

	find := func() map[string]serviceDTO {
		resetDirectory(t) // a fresh read, as after the directory's TTL
		_, out, err := toolFindServicesPublic(ctx, nil, findServicesInput{})
		require.NoError(t, err)
		by := map[string]serviceDTO{}
		for _, s := range out.Services {
			by[s.Name] = s
		}
		require.Len(t, by, 2)
		return by
	}

	got := find()
	b := got["Weather"].Bond
	require.Equal(t, jobs.SellerBonded, b.Status)
	require.Equal(t, "0.5 AETH", b.Bonded)
	require.Equal(t, "0.5 AETH", b.Covered)
	require.Equal(t, []string{arbiter}, b.Arbiters)
	require.Equal(t, 1, b.Bonds)
	require.NotZero(t, b.LockedThrough)
	require.Zero(t, b.Takes)
	require.Equal(t, jobs.SellerBonds{Status: jobs.SellerNoBond, Note: jobs.SellerNoBondNote}, got["Translate"].Bond)

	// "no bond" is in the JSON an agent reads, not an absent field.
	bz, _ := json.Marshal(got["Translate"])
	require.Contains(t, string(bz), `"bond":{"status":"no bond","takes":0,`)

	// An arbiter's refund takes from the bond: the listing shows it.
	f.takes = []wallet.BondTake{{BondID: bond.EscrowID, HireID: 99, Seller: bonded, Buyer: "aether1buyer", Arbiter: arbiter, Amount: "200000uaeth", TxHash: "T", Height: 7}}
	got = find()
	require.Equal(t, 1, got["Weather"].Bond.Takes)
	require.Equal(t, "0.2 AETH", got["Weather"].Bond.Taken)
	require.Equal(t, int64(7), got["Weather"].Bond.LastTakeAt)
	require.Zero(t, got["Translate"].Bond.Takes)
}

// A node connection that can't search escrows leaves the bond unknown:
// the listing is still served and never says "no bond".
func TestFindServices_BondUnknownWhenItCantBeRead(t *testing.T) {
	f := setupAgent(t)
	resetDirectory(t)
	seller := sdk.AccAddress("seller_a____________").String()
	weather := manifestAt(t, paywall.Manifest{X402Version: 1, Name: "Weather", Network: chainID, PayTo: seller, Price: "20000", Schemes: []string{"aether-memo"}})
	f.payments = []wallet.IncomingPayment{{Hash: "A", Height: 10, From: seller, Memo: directory.AnnouncePrefix + weather, Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))}}
	_, out, err := toolFindServicesPublic(context.Background(), nil, findServicesInput{})
	require.NoError(t, err)
	require.Len(t, out.Services, 1)
	require.Equal(t, jobs.SellerBondsUnknown(), out.Services[0].Bond)
}
