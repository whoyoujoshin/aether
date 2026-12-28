package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

const testBasePayee = "0x224F319286af68cb958918CA423f6A7a76c77302"

type baseLog struct {
	block  uint64
	from   int
	amount int64
}

// fakeBase is a Base JSON-RPC node at block 400,000 holding USDC transfers
// to testBasePayee; it refuses eth_getLogs ranges over 10,000 blocks.
func fakeBase(t *testing.T, logs []baseLog, down *atomic.Bool) string {
	t.Helper()
	usdc, _ := x402.EVMUSDC(x402.NetworkBase)
	topic := func(a string) string { return "0x" + strings.Repeat("0", 24) + strings.ToLower(a[2:]) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down != nil && down.Load() {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		var req struct {
			ID     int64             `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var result any
		var rpcErr any
		switch req.Method {
		case "eth_blockNumber":
			result = "0x61a80" // 400,000
		case "eth_getLogs":
			var f struct {
				FromBlock, ToBlock string
			}
			_ = json.Unmarshal(req.Params[0], &f)
			var from, to uint64
			fmt.Sscanf(f.FromBlock, "0x%x", &from)
			fmt.Sscanf(f.ToBlock, "0x%x", &to)
			if to-from+1 > 10_000 {
				rpcErr = map[string]any{"code": -32614, "message": "eth_getLogs is limited to a 10,000 range"}
				break
			}
			out := []map[string]any{}
			for i, l := range logs {
				if l.block < from || l.block > to {
					continue
				}
				out = append(out, map[string]any{
					"address": usdc.Address,
					"topics": []string{"0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef",
						topic(fmt.Sprintf("0x%040x", l.from)), topic(testBasePayee)},
					"data": fmt.Sprintf("0x%064x", l.amount), "blockNumber": fmt.Sprintf("0x%x", l.block),
					"transactionHash": fmt.Sprintf("0x%064x", 0xb0+i), "logIndex": "0x0",
				})
			}
			result = out
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result, "error": rpcErr})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func useBase(t *testing.T, rpcURL string) {
	t.Helper()
	usdc, _ := x402.EVMUSDC(x402.NetworkBase)
	r := &erc8004.TransferReader{RPC: &erc8004.RPC{URL: rpcURL}, Token: usdc.Address, Chunk: 20_000}
	old := baseTransfers
	baseTransfers = func() func(context.Context, string) (erc8004.Transfers, error) { return r.To }
	t.Cleanup(func() { baseTransfers = old })
}

func baseListing(t *testing.T, name, uaeth, usdcUnits string) string {
	t.Helper()
	u := manifestAt(t, paywall.Manifest{X402Version: 1, Name: name, Network: chainID, PayTo: sellerAddr(), Price: uaeth,
		Offers: []paywall.ManifestOffer{{Scheme: x402.SchemeExact, Network: x402.NetworkBase, Asset: "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913",
			PayTo: testBasePayee, Price: usdcUnits, Symbol: "USDC", PriceAmount: paywall.FormatUSDC(math.NewInt(mustInt(usdcUnits)))}}})
	return u
}

func mustInt(s string) int64 {
	var v int64
	fmt.Sscan(s, &v)
	return v
}

// find_services shows a service's USDC payments on Base beside its Aether
// ones: three strangers bought hello on Base, one account paid on Aether.
func TestFindServices_BasePaymentsBesideAetherOnes(t *testing.T) {
	f := setupAgent(t)
	resetDirectory(t)
	useBase(t, fakeBase(t, []baseLog{
		{block: 50_000, from: 9, amount: 1000},  // over a week ago: outside the window
		{block: 150_000, from: 1, amount: 1000}, // hello, 0.001 USDC
		{block: 250_000, from: 2, amount: 1000},
		{block: 390_000, from: 3, amount: 1000},
		{block: 390_100, from: 3, amount: 1000},
		{block: 395_000, from: 4, amount: 5000},   // pulse, 0.005 USDC
		{block: 396_000, from: 5, amount: 250000}, // not a price: someone sending the payee USDC
	}, nil))
	hello := baseListing(t, "hello", "1", "1000")
	pulse := baseListing(t, "pulse", "500", "5000")
	plain := manifestAt(t, paywall.Manifest{X402Version: 1, Name: "plain", Network: chainID, PayTo: sellerAddr(), Price: "700"})
	one := sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))
	buyer := sdk.AccAddress("buyer_______________").String()
	f.mu.Lock()
	f.height = 100
	f.payments = []wallet.IncomingPayment{
		{Hash: "A1", Height: 10, From: sellerAddr(), Memo: directory.AnnouncePrefix + hello, Amount: one},
		{Hash: "A2", Height: 11, From: sellerAddr(), Memo: directory.AnnouncePrefix + pulse, Amount: one},
		{Hash: "A3", Height: 12, From: sellerAddr(), Memo: directory.AnnouncePrefix + plain, Amount: one},
	}
	f.paymentsTo = map[string][]wallet.IncomingPayment{
		sellerAddr(): {{Hash: "P1", Height: 50, From: buyer, Amount: one}},
	}
	f.mu.Unlock()

	out, err := findServices(context.Background(), findServicesInput{}, map[string]bool{}, nil)
	require.NoError(t, err)
	byName := map[string]serviceDTO{}
	for _, s := range out.Services {
		byName[s.Name] = s
	}
	h := byName["hello"].Reputation
	require.Equal(t, "3 payers on Base, 1 payer on Aether", h.Summary)
	require.Equal(t, 1, h.Payments, "the Aether fields still count Aether only")
	require.Equal(t, 1, h.Payers)
	require.Equal(t, "ok", h.Base.Status)
	require.Equal(t, 4, *h.Base.Payments)
	require.Equal(t, 3, *h.Base.Payers)
	require.Equal(t, "0.004", h.Base.Volume)
	require.Equal(t, "4000", h.Base.VolumeUnits)
	require.Equal(t, []string{"0.001"}, h.Base.Prices)
	require.Equal(t, uint64(erc8004.BaseWindow), h.Base.WindowBlocks)
	require.True(t, h.Base.SharedPayee)
	require.False(t, h.Base.SharedPrice)
	require.Len(t, h.Base.Recent, 4)
	require.Equal(t, uint64(390_100), h.Base.Recent[0].Block)

	p := byName["pulse"].Reputation
	require.Equal(t, "1 payer on Base, 0 payers on Aether", p.Summary)
	require.Equal(t, 1, *p.Base.Payments)

	pl := byName["plain"].Reputation
	require.Nil(t, pl.Base, "no Base offer: nothing about Base")
	require.Equal(t, "0 payers on Aether", pl.Summary)

	sample, _ := json.MarshalIndent(byName["hello"].Reputation, "", "  ")
	t.Logf("find_services reputation for hello:\n%s", sample)
}

// Base down: the Aether figures stand, and Base is unavailable with no
// counts at all, not zeros.
func TestFindServices_BaseDownIsUnavailable(t *testing.T) {
	f := setupAgent(t)
	resetDirectory(t)
	var down atomic.Bool
	down.Store(true)
	useBase(t, fakeBase(t, nil, &down))
	hello := baseListing(t, "hello", "1", "1000")
	one := sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))
	f.mu.Lock()
	f.height = 100
	f.payments = []wallet.IncomingPayment{{Hash: "A1", Height: 10, From: sellerAddr(), Memo: directory.AnnouncePrefix + hello, Amount: one}}
	f.paymentsTo = map[string][]wallet.IncomingPayment{
		sellerAddr(): {{Hash: "P1", Height: 50, From: sdk.AccAddress("buyer_______________").String(), Amount: one}},
	}
	f.mu.Unlock()

	out, err := findServices(context.Background(), findServicesInput{}, map[string]bool{}, nil)
	require.NoError(t, err)
	r := out.Services[0].Reputation
	require.Equal(t, 1, r.Payers)
	require.Equal(t, "Base unavailable, 1 payer on Aether", r.Summary)
	require.Equal(t, "unavailable", r.Base.Status)
	require.Nil(t, r.Base.Payments)
	require.Nil(t, r.Base.Payers)
	bz, _ := json.Marshal(r.Base)
	require.NotContains(t, string(bz), `"payments"`)
	require.NotContains(t, string(bz), `"volume"`)
	t.Logf("with Base down:\n%s", bz)
}
