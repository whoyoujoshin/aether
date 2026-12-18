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

	useFakeBase(t, func() string {
		return `{"name":"Seller Agent","services":[{"name":"aether","endpoint":"` + seller + `"}]}`
	}, 7)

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

// useFakeBase points agentmcp's ERC-8004 reader at a fake Base whose agent
// agentID has the registration file file() returns at the time of the
// read: getClients is empty and getSummary gives 2 entries averaging 100.
func useFakeBase(t *testing.T, file func() string, agentID int64) {
	t.Helper()
	reg := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(file())) }))
	t.Cleanup(reg.Close)
	base := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Params []json.RawMessage }
		_ = json.NewDecoder(r.Body).Decode(&req)
		var call struct{ Data string }
		_ = json.Unmarshal(req.Params[0], &call)
		res := map[string]any{"jsonrpc": "2.0", "id": 1}
		switch {
		case strings.HasPrefix(call.Data, "0xc87b56dd"): // tokenURI
			if call.Data != "0x"+hex.EncodeToString(erc8004.TokenURICall(big.NewInt(agentID))) {
				res["error"] = map[string]any{"code": 3, "message": "execution reverted"}
				break
			}
			res["result"] = abiString(reg.URL + "/agent.json")
		case strings.HasPrefix(call.Data, "0x"+hex.EncodeToString(erc8004.GetClientsCall(big.NewInt(agentID))[:4])):
			res["result"] = "0x" + strings.Repeat("0", 62) + "20" + strings.Repeat("0", 64) // empty address[]
		default: // getSummary: 2 entries averaging 100
			res["result"] = "0x" + strings.Repeat("0", 63) + "2" + strings.Repeat("0", 62) + "64" + strings.Repeat("0", 64)
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(base.Close)
	erc8004ReaderOnce.Do(func() {})
	prev := erc8004ReaderVal
	erc8004ReaderVal = &erc8004.Reader{RPC: &erc8004.RPC{URL: base.URL}, HTTP: reg.Client(), ChainID: erc8004.ChainBase, Reporter: erc8004.AetherReporter}
	t.Cleanup(func() { erc8004ReaderVal = prev })
}

// link_erc8004_agent checks the agent names this account on Base before
// it sends the link, says exactly what to add when it doesn't, and sends
// nothing when there's nothing to change.
func TestLinkERC8004Agent(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")

	var file string
	useFakeBase(t, func() string { return file }, 42)

	_, _, err := toolLinkERC8004Agent(ctx, nil, linkAgentInput{AgentID: "042"})
	requireCode(t, err, codeInvalidArgument)

	// The registration doesn't list this account yet: refused, with the
	// entry to add, and nothing sent.
	file = `{"name":"Seller Agent","services":[{"name":"aether","endpoint":"aether1someoneelse"}]}`
	_, out, err := toolLinkERC8004Agent(ctx, nil, linkAgentInput{AgentID: "42", WaitSeconds: 1})
	ae := requireCode(t, err, codeERC8004NotLinked)
	require.Contains(t, ae.Message, `{"name": "aether", "endpoint": "`+seller+`"}`)
	require.Empty(t, out.TxHash)

	_, _, err = toolLinkERC8004Agent(ctx, nil, linkAgentInput{AgentID: "43", WaitSeconds: 1})
	ae = requireCode(t, err, codeERC8004NotLinked)
	require.Contains(t, ae.Message, "no agent 43")

	// Once it does, the link is sent and confirmed, and get_job's reader
	// sees it linked.
	file = `{"name":"Seller Agent","services":[{"name":"aether","endpoint":"` + seller + `"}]}`
	_, out, err = toolLinkERC8004Agent(ctx, nil, linkAgentInput{AgentID: "42", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, out.Status, out.Message)
	require.Equal(t, "erc8004:8453:42", out.Memo)
	require.True(t, out.Agent.Linked)
	c, _ := dialChain()
	_, links, err := readBoardLinks(c)
	require.NoError(t, err)
	l, ok := jobs.LinkOn(links, seller, erc8004.ChainBase)
	require.True(t, ok)
	require.Equal(t, "42", l.AgentID)
	require.Equal(t, out.TxHash, l.TxHash)

	// Linking it again sends nothing.
	_, again, err := toolLinkERC8004Agent(ctx, nil, linkAgentInput{AgentID: "42", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, "already_linked", again.Status)
	require.Equal(t, out.TxHash, again.TxHash)

	// Unlinking removes it; a second unlink sends nothing.
	_, gone, err := toolLinkERC8004Agent(ctx, nil, linkAgentInput{AgentID: "none", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, gone.Status, gone.Message)
	_, links, err = readBoardLinks(c)
	require.NoError(t, err)
	_, ok = jobs.LinkOn(links, seller, erc8004.ChainBase)
	require.False(t, ok)
	_, none, err := toolLinkERC8004Agent(ctx, nil, linkAgentInput{AgentID: "none", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, "not_linked", none.Status)

	// Relinking the same agent after an unlink sends a new memo, and
	// allowOneSided sends a claim the registration doesn't back yet.
	file = `{"name":"Seller Agent","services":[]}`
	_, one, err := toolLinkERC8004Agent(ctx, nil, linkAgentInput{AgentID: "42", AllowOneSided: true, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, one.Status, one.Message)
	require.NotEqual(t, out.TxHash, one.TxHash)
	require.False(t, one.Agent.Linked)
	require.Contains(t, one.Message, "one-sided")
}
