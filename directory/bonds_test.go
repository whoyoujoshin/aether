package directory

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// Each listing carries its payee's bonds, read from the chain: one with
// a bond, one without, one whose bond was taken from.
func TestDirectory_ListingsCarryThePayeesBonds(t *testing.T) {
	bonded, plain, taken := addr("bonded"), addr("plain"), addr("taken")
	payees := map[string]string{"https://bonded.example": bonded, "https://plain.example": plain, "https://taken.example": taken, "https://bonded.example/two": bonded}
	var asked [][]string
	d := &Directory{
		Network: "aether-1",
		Fetch: func(_ context.Context, u string) (*paywall.Manifest, error) {
			// A manifest's own bond statement is never what a listing shows.
			return &paywall.Manifest{X402Version: paywall.X402Version, Network: "aether-1", PayTo: payees[u], Price: "1",
				Bond: &paywall.BondInfo{Status: jobs.SellerBonded, Held: "999000000", Denom: "uaeth"}}, nil
		},
		Scan: func() ([]wallet.IncomingPayment, error) {
			return []wallet.IncomingPayment{
				pay(1, bonded, AnnouncePrefix+"https://bonded.example", 1, 0),
				pay(2, plain, AnnouncePrefix+"https://plain.example", 1, 0),
				pay(3, taken, AnnouncePrefix+"https://taken.example", 1, 0),
				pay(4, bonded, AnnouncePrefix+"https://bonded.example/two", 1, 0),
			}, nil
		},
		SellerBonds: func(sellers []string) (map[string]jobs.SellerBonds, error) {
			asked = append(asked, sellers)
			return map[string]jobs.SellerBonds{
				bonded: {Status: jobs.SellerBonded, Bonded: "25 AETH", Uaeth: "25000000", Covered: "25 AETH", CoveredUaeth: "25000000", Arbiters: []string{"aether1arb"}, Bonds: 1, LockedThrough: 1_800_000_000, Note: jobs.SellerBondedNote},
				plain:  jobs.SellerBondsOf(nil, nil),
				taken:  {Status: jobs.SellerBonded, Bonded: "3 AETH", Uaeth: "3000000", Covered: "3 AETH", CoveredUaeth: "3000000", Arbiters: []string{"aether1arb"}, Bonds: 1, LockedThrough: 1_800_000_000, Takes: 2, Taken: "2 AETH", TakenUaeth: "2000000", LastTakeAt: 900, Note: jobs.SellerBondedNote},
			}, nil
		},
	}
	got, err := d.Listings(context.Background())
	require.NoError(t, err)
	require.Len(t, got, 4)
	require.Len(t, asked, 1, "one read for the whole list")
	require.ElementsMatch(t, []string{bonded, plain, taken}, asked[0], "each payee once")

	by := map[string]Listing{}
	for _, l := range got {
		by[l.URL] = l
	}
	require.Equal(t, "25 AETH", BondOf(by["https://bonded.example"]).Bonded)
	require.Equal(t, jobs.SellerBonded, BondOf(by["https://bonded.example/two"]).Status, "every listing of a payee")
	require.Equal(t, jobs.SellerBonds{Status: jobs.SellerNoBond, Note: jobs.SellerNoBondNote}, BondOf(by["https://plain.example"]))
	require.Equal(t, 2, BondOf(by["https://taken.example"]).Takes)
	require.Equal(t, "2 AETH", BondOf(by["https://taken.example"]).Taken)
}

// A failed read, or a Directory that can't read bonds, says "unknown":
// never "no bond".
func TestDirectory_BondsUnknownWhenTheChainCantBeRead(t *testing.T) {
	seller := addr("seller")
	var calls atomic.Int32
	scan := func() ([]wallet.IncomingPayment, error) {
		return []wallet.IncomingPayment{pay(1, seller, AnnouncePrefix+"https://a.example", 1, 0)}, nil
	}
	for _, d := range []*Directory{
		{Network: "aether-1", Fetch: okFetch(seller, &calls), Scan: scan},
		{Network: "aether-1", Fetch: okFetch(seller, &calls), Scan: scan,
			SellerBonds: func([]string) (map[string]jobs.SellerBonds, error) { return nil, errors.New("node down") }},
	} {
		got, err := d.Listings(context.Background())
		require.NoError(t, err, "the list is still served")
		require.Len(t, got, 1)
		require.Nil(t, got[0].Bond)
		require.Equal(t, jobs.SellerBondsUnknown(), BondOf(got[0]))
	}
}
