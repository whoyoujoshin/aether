package directory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

const (
	basePayee = "0x224F319286af68cb958918CA423f6A7a76c77302"
	baseUSDC  = "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"
)

func baseOffer(payTo, price string) paywall.ManifestOffer {
	return paywall.ManifestOffer{Scheme: x402.SchemeExact, Network: x402.NetworkBase, Asset: baseUSDC, PayTo: payTo, Price: price, Symbol: "USDC"}
}

func evm(n int) string { return fmt.Sprintf("0x%040x", n) }

func transfer(block uint64, from string, amount int64) erc8004.Transfer {
	return erc8004.Transfer{Block: block, TxHash: fmt.Sprintf("0x%064x", block), From: from, Amount: big.NewInt(amount)}
}

func TestBaseOfferOf_CountsOnlyBaseUSDCExactOffers(t *testing.T) {
	m := paywall.Manifest{Offers: []paywall.ManifestOffer{
		{Scheme: x402.SchemeExact, Network: x402.NetworkBaseSepolia, Asset: baseUSDC, PayTo: basePayee, Price: "1000"}, // testnet
		{Scheme: x402.SchemeExact, Network: x402.NetworkBase, Asset: evm(5), PayTo: basePayee, Price: "1000"},          // another token
		baseOffer("0x1234", "1000"),   // not an address
		baseOffer(basePayee, "0"),     // no price
		baseOffer(basePayee, "0.001"), // not base units
		baseOffer(basePayee, "5000"),
		baseOffer(basePayee, "1000"),
		baseOffer(basePayee, "1000"), // twice
		baseOffer(evm(9), "7000"),    // a second payee: not counted
	}}
	o, ok := BaseOfferOf(m)
	require.True(t, ok)
	require.Equal(t, "0x224f319286af68cb958918ca423f6a7a76c77302", o.PayTo)
	require.Len(t, o.Prices, 2)
	require.Equal(t, "1000", o.Prices[0].String())
	require.Equal(t, "5000", o.Prices[1].String())

	_, ok = BaseOfferOf(paywall.Manifest{})
	require.False(t, ok)
}

// Only transfers of exactly a listed price are payments, and the ones
// counted are named.
func TestAssessBase_CountsTransfersOfExactlyAListedPrice(t *testing.T) {
	o, _ := BaseOfferOf(paywall.Manifest{Offers: []paywall.ManifestOffer{baseOffer(basePayee, "1000")}})
	alice, bob := evm(1), evm(2)
	got := AssessBase(o, erc8004.Transfers{FromBlock: 100, ToBlock: 399, Transfers: []erc8004.Transfer{
		transfer(110, alice, 1000),
		transfer(120, alice, 1000),
		transfer(130, bob, 1000),
		transfer(140, bob, 999),       // not the price
		transfer(150, evm(3), 250000), // someone sending the payee money
		transfer(160, o.PayTo, 1000),  // the payee paying itself
	}})
	require.False(t, got.Unavailable)
	require.Equal(t, 3, got.Payments)
	require.Equal(t, 2, got.Payers)
	require.Equal(t, "3000", got.Volume)
	require.Equal(t, uint64(300), got.WindowBlocks)
	require.Equal(t, x402.NetworkBase, got.Network)
	require.Equal(t, []string{"1000"}, got.Prices)
	require.Len(t, got.Recent, 3)
	require.Equal(t, uint64(130), got.Recent[0].Block, "newest first")
	require.Equal(t, bob, got.Recent[0].Payer)
	require.Equal(t, "1000", got.Recent[0].Amount)
}

func baseDirectory(t *testing.T, manifests map[string]paywall.Manifest, scan func(context.Context, string) (erc8004.Transfers, error)) *Directory {
	t.Helper()
	seller := addr("seller")
	var payments []wallet.IncomingPayment
	h := int64(1)
	for _, u := range []string{"https://hello.example", "https://pulse.example", "https://miners.example", "https://plain.example"} {
		if _, ok := manifests[u]; ok {
			payments = append(payments, pay(h, seller, AnnouncePrefix+u, 1, 0))
			h++
		}
	}
	return &Directory{Network: "aether-1",
		Scan: func() ([]wallet.IncomingPayment, error) { return payments, nil },
		Fetch: func(_ context.Context, u string) (*paywall.Manifest, error) {
			m := manifests[u]
			m.X402Version, m.Network, m.PayTo = paywall.X402Version, "aether-1", seller
			return &m, nil
		},
		ScanPayee: func(string, int64) ([]wallet.IncomingPayment, error) {
			return []wallet.IncomingPayment{pay(50, addr("alice"), "inv", 500, 0)}, nil
		},
		LatestHeight: func() (int64, error) { return 100, nil },
		ScanBase:     scan,
	}
}

func byURL(t *testing.T, ls []Listing, u string) Listing {
	t.Helper()
	for _, l := range ls {
		if l.URL == u {
			return l
		}
	}
	t.Fatalf("no listing %s", u)
	return Listing{}
}

// Base counts sit beside the Aether ones, which don't change; listings
// sharing a Base payee are told apart by price, and two at the same price
// each get the transfers at it.
func TestDirectory_BasePaymentsBesideAetherOnes(t *testing.T) {
	manifests := map[string]paywall.Manifest{
		"https://hello.example":  {Name: "hello", Price: "1", Offers: []paywall.ManifestOffer{baseOffer(basePayee, "1000")}},
		"https://pulse.example":  {Name: "pulse", Price: "500", Offers: []paywall.ManifestOffer{baseOffer(basePayee, "5000")}},
		"https://miners.example": {Name: "miners", Price: "500", Offers: []paywall.ManifestOffer{baseOffer(basePayee, "5000")}},
		"https://plain.example":  {Name: "plain", Price: "500"},
	}
	var scans atomic.Int32
	d := baseDirectory(t, manifests, func(_ context.Context, payee string) (erc8004.Transfers, error) {
		scans.Add(1)
		require.Equal(t, "0x224f319286af68cb958918ca423f6a7a76c77302", payee)
		return erc8004.Transfers{FromBlock: 1, ToBlock: 302_400, Transfers: []erc8004.Transfer{
			transfer(10, evm(1), 1000), transfer(11, evm(2), 1000), transfer(12, evm(3), 1000), transfer(13, evm(3), 1000),
			transfer(20, evm(4), 5000),
			transfer(30, evm(5), 123456),
		}}, nil
	})
	ls, err := d.Listings(context.Background())
	require.NoError(t, err)
	require.Equal(t, int32(1), scans.Load(), "one read per payee, not per listing")

	hello := byURL(t, ls, "https://hello.example").Reputation
	require.Equal(t, 0, hello.Stats.Payments, "500 uaeth isn't hello's price: the Aether count is as before")
	require.NotNil(t, hello.Base)
	require.Equal(t, 4, hello.Base.Payments)
	require.Equal(t, 3, hello.Base.Payers)
	require.Equal(t, "4000", hello.Base.Volume)
	require.True(t, hello.Base.SharedPayee)
	require.False(t, hello.Base.SharedPrice)

	for _, u := range []string{"https://pulse.example", "https://miners.example"} {
		r := byURL(t, ls, u).Reputation
		require.Equal(t, 1, r.Stats.Payments)
		require.Equal(t, 1, r.Base.Payments, u)
		require.True(t, r.Base.SharedPrice, "the same transfer is counted for both: say so")
	}

	plain := byURL(t, ls, "https://plain.example").Reputation
	require.Nil(t, plain.Base, "no Base offer: unchanged")
	bz, err := json.Marshal(plain)
	require.NoError(t, err)
	require.NotContains(t, string(bz), "base")
}

// Base down: the Aether figures stand and Base is unavailable, not zero.
func TestDirectory_BaseDownIsUnavailableNotZero(t *testing.T) {
	manifests := map[string]paywall.Manifest{
		"https://hello.example": {Name: "hello", Price: "500", Offers: []paywall.ManifestOffer{baseOffer(basePayee, "1000")}},
	}
	d := baseDirectory(t, manifests, func(context.Context, string) (erc8004.Transfers, error) {
		return erc8004.Transfers{}, errors.New("Post \"https://rpc.example/?key=SECRET\": 502")
	})
	ls, err := d.Listings(context.Background())
	require.NoError(t, err)
	r := ls[0].Reputation
	require.Equal(t, 1, r.Stats.Payments)
	require.Equal(t, 1, r.Stats.Payers)
	require.True(t, r.Base.Unavailable)
	require.Equal(t, "Base could not be read", r.Base.Problem, "the endpoint's URL stays out of it")
	require.Empty(t, r.Base.Volume)
	require.Equal(t, []string{"1000"}, r.Base.Prices)
}

// Without ScanBase nothing about Base is added.
func TestDirectory_NoBaseReaderNoBaseFields(t *testing.T) {
	manifests := map[string]paywall.Manifest{
		"https://hello.example": {Name: "hello", Price: "500", Offers: []paywall.ManifestOffer{baseOffer(basePayee, "1000")}},
	}
	d := baseDirectory(t, manifests, nil)
	ls, err := d.Listings(context.Background())
	require.NoError(t, err)
	require.Nil(t, ls[0].Reputation.Base)
}

// Only MaxBasePayees distinct payees are read in a refresh.
func TestDirectory_ReadsABoundedNumberOfBasePayees(t *testing.T) {
	seller := addr("seller")
	var payments []wallet.IncomingPayment
	n := MaxBasePayees + 5
	for i := 1; i <= n; i++ {
		payments = append(payments, pay(int64(i), seller, AnnouncePrefix+fmt.Sprintf("https://s%d.example", i), 1, 0))
	}
	var scans atomic.Int32
	d := &Directory{Network: "aether-1",
		Scan: func() ([]wallet.IncomingPayment, error) { return payments, nil },
		Fetch: func(_ context.Context, u string) (*paywall.Manifest, error) {
			var i int
			fmt.Sscanf(u, "https://s%d.example", &i)
			return &paywall.Manifest{X402Version: paywall.X402Version, Network: "aether-1", PayTo: seller, Price: "1",
				Offers: []paywall.ManifestOffer{baseOffer(evm(i), "1000")}}, nil
		},
		ScanPayee:    func(string, int64) ([]wallet.IncomingPayment, error) { return nil, nil },
		LatestHeight: func() (int64, error) { return 100, nil },
		ScanBase: func(context.Context, string) (erc8004.Transfers, error) {
			scans.Add(1)
			return erc8004.Transfers{FromBlock: 1, ToBlock: 2}, nil
		},
	}
	ls, err := d.Listings(context.Background())
	require.NoError(t, err)
	require.Equal(t, int32(MaxBasePayees), scans.Load())
	unread := 0
	for _, l := range ls {
		if l.Reputation.Base.Unavailable {
			unread++
			require.Greater(t, l.Height, int64(MaxBasePayees), "the oldest listings are read first")
		}
	}
	require.Equal(t, 5, unread)
}
