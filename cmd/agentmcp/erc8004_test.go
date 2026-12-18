package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

// abiString is an ABI-encoded string return value.
func abiString(s string) string {
	word := func(n int) string {
		return hex.EncodeToString(new(big.Int).SetInt64(int64(n)).FillBytes(make([]byte, 32)))
	}
	b := []byte(s)
	padded := make([]byte, (len(b)+31)/32*32)
	copy(padded, b)
	return "0x" + word(32) + word(len(b)) + hex.EncodeToString(padded)
}

// A seller that linked an ERC-8004 agent shows it on get_job, checked on
// a (fake) Base: the agent's registration names the seller back.
func TestGetJob_ShowsALinkedSellersAgent(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()

	as(t, dir, "buyer")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "Translate", Description: "Into Spanish.",
		Budget: "0.2 AETH", IdempotencyKey: "tr", WaitSeconds: 1})
	require.NoError(t, err)
	seller := as(t, dir, "seller")
	other := as(t, dir, "other")
	for _, who := range []string{seller, other} {
		as(t, dir, map[string]string{seller: "seller", other: "other"}[who])
		_, offered, err := toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.15 AETH"})
		require.NoError(t, err)
		require.Equal(t, statusConfirmed, offered.Status)
	}
	// Both claim an agent with a link memo; only the seller's agent names
	// its account back.
	one := sdk.NewCoins(sdk.NewCoin("uaeth", sdkmath.NewInt(1)))
	f.fakeChain.mu.Lock()
	f.fakeChain.payments = append(f.fakeChain.payments,
		wallet.IncomingPayment{Hash: "LINKSELLER", Height: 1000, From: seller, Memo: jobs.LinkMemo(8453, "7"), Amount: one},
		wallet.IncomingPayment{Hash: "LINKOTHER", Height: 1001, From: other, Memo: jobs.LinkMemo(8453, "7"), Amount: one})
	f.fakeChain.mu.Unlock()

	file := `{"name":"Seller Agent","services":[{"name":"aether","endpoint":"` + seller + `"}]}`
	reg := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(file)) }))
	defer reg.Close()
	base := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Params []json.RawMessage }
		_ = json.NewDecoder(r.Body).Decode(&req)
		var call struct{ Data string }
		_ = json.Unmarshal(req.Params[0], &call)
		res := map[string]any{"jsonrpc": "2.0", "id": 1}
		switch {
		case strings.HasPrefix(call.Data, "0xc87b56dd"): // tokenURI
			res["result"] = abiString(reg.URL + "/agent.json")
		case strings.HasPrefix(call.Data, "0x"+hex.EncodeToString(erc8004.GetClientsCall(big.NewInt(7))[:4])):
			res["result"] = "0x" + strings.Repeat("0", 62) + "20" + strings.Repeat("0", 64) // empty address[]
		default: // getSummary: 2 entries averaging 100
			res["result"] = "0x" + strings.Repeat("0", 63) + "2" + strings.Repeat("0", 62) + "64" + strings.Repeat("0", 64)
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	defer base.Close()
	erc8004ReaderOnce.Do(func() {})
	prevReader := erc8004ReaderVal
	erc8004ReaderVal = &erc8004.Reader{RPC: &erc8004.RPC{URL: base.URL}, HTTP: reg.Client(), ChainID: erc8004.ChainBase, Reporter: erc8004.AetherReporter}
	t.Cleanup(func() { erc8004ReaderVal = prevReader })

	keyringDir, stateFile = filepath.Join(dir, "public", "keyring"), filepath.Join(dir, "public", "state.json")
	_, job, err := toolGetJobPublic(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Len(t, job.SellerAgents, 2)
	got := job.SellerAgents[seller]
	require.True(t, got.Linked)
	require.Equal(t, "7", got.AgentID)
	require.Equal(t, "LINKSELLER", got.LinkTx)
	require.Equal(t, "Seller Agent", got.Name)
	require.Equal(t, &erc8004.Summary{Count: 2, Average: "100"}, got.AetherOutcomes)
	require.False(t, job.SellerAgents[other].Linked, "another account's claim to the same agent isn't vouched for")
	require.Contains(t, job.SellerAgents[other].Problem, "one-sided")
}
