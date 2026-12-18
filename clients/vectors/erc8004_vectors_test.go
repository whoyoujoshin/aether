package vectors

import (
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

// clients/testdata/erc8004.json: how the Go side reads a seller's ERC-8004
// link (docs/ERC-8004.md), for the TypeScript and Python clients' get_job
// sellerAgents: the link memos among the board's payments, the eth_call
// data for tokenURI, getClients and getSummary with sample returns and
// their decoding, and which registration files name an account back.
// Regenerate with go test ./clients/vectors -update-vectors.

type erc8004Vectors struct {
	Comment    string `json:"comment"`
	ChainID    uint64 `json:"chainId"`
	Identity   string `json:"identity"`
	Reputation string `json:"reputation"`
	Reporter   string `json:"reporter"`
	Tag1       string `json:"tag1"`
	AgentID    string `json:"agentId"`
	Calls      struct {
		TokenURI   string `json:"tokenURI"`
		GetClients string `json:"getClients"`
		GetSummary string `json:"getSummary"` // over [reporter], tag1, ""
	} `json:"calls"`
	Returns struct {
		TokenURI      string   `json:"tokenURI"`
		URI           string   `json:"uri"`
		Clients       string   `json:"clients"`
		ClientList    []string `json:"clientList"`
		Summary       string   `json:"summary"`
		SummaryCount  uint64   `json:"summaryCount"`
		SummaryAvg    string   `json:"summaryAverage"`
		SummaryNeg    string   `json:"summaryNegative"`
		SummaryNegAvg string   `json:"summaryNegativeAverage"`
	} `json:"returns"`
	Decimals []struct {
		Value    string `json:"value"`
		Decimals uint8  `json:"decimals"`
		Text     string `json:"text"`
	} `json:"decimals"`
	Payments      []jobPaymentVector     `json:"payments"`
	Links         map[string][]jobs.Link `json:"links"`
	Registrations []registrationVector   `json:"registrations"`
}

type registrationVector struct {
	File    string `json:"file"`
	Account string `json:"account"`
	Lists   bool   `json:"lists"`
	Name    string `json:"name"`
}

func hexOf(t *testing.T, s string) []byte {
	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	return b
}

func buildERC8004(t *testing.T) erc8004Vectors {
	var v erc8004Vectors
	v.Comment = "go test ./clients/vectors -update-vectors regenerates this from packages erc8004 and jobs"
	v.ChainID = erc8004.ChainBase
	v.Identity, v.Reputation = erc8004.Registries(erc8004.ChainBase)
	v.Reporter, v.Tag1, v.AgentID = erc8004.AetherReporter, "aether-job", "1237117"
	id := big.NewInt(1237117)
	v.Calls.TokenURI = hex.EncodeToString(erc8004.TokenURICall(id))
	v.Calls.GetClients = hex.EncodeToString(erc8004.GetClientsCall(id))
	sum, err := erc8004.GetSummaryCall(id, []string{v.Reporter}, v.Tag1, "")
	require.NoError(t, err)
	v.Calls.GetSummary = hex.EncodeToString(sum)

	// Sample returns (the same bytes eth_abi produced in erc8004/testdata).
	v.Returns.TokenURI = "0000000000000000000000000000000000000000000000000000000000000020" +
		"0000000000000000000000000000000000000000000000000000000000000042" +
		hex.EncodeToString([]byte("https://explorer.aethchain.org/.well-known/agent-registration.json")) +
		"000000000000000000000000000000000000000000000000000000000000"
	uri, err := erc8004.DecodeString(hexOf(t, v.Returns.TokenURI))
	require.NoError(t, err)
	v.Returns.URI = uri
	v.Returns.Clients = "0000000000000000000000000000000000000000000000000000000000000020" +
		"0000000000000000000000000000000000000000000000000000000000000002" +
		"000000000000000000000000912d1e390b04ed0bcd1cec59e3935f4169fbb2f7" +
		"000000000000000000000000224f319286af68cb958918ca423f6a7a76c77302"
	v.Returns.ClientList, err = erc8004.DecodeAddressList(hexOf(t, v.Returns.Clients))
	require.NoError(t, err)
	v.Returns.Summary = "0000000000000000000000000000000000000000000000000000000000000003" +
		"0000000000000000000000000000000000000000000000000000000000001a0b" +
		"0000000000000000000000000000000000000000000000000000000000000002"
	n, val, d, err := erc8004.DecodeSummary(hexOf(t, v.Returns.Summary))
	require.NoError(t, err)
	v.Returns.SummaryCount, v.Returns.SummaryAvg = n, erc8004.FormatDecimal(val, d)
	v.Returns.SummaryNeg = "0000000000000000000000000000000000000000000000000000000000000001" +
		"fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffb" +
		"0000000000000000000000000000000000000000000000000000000000000000"
	_, val, d, err = erc8004.DecodeSummary(hexOf(t, v.Returns.SummaryNeg))
	require.NoError(t, err)
	v.Returns.SummaryNegAvg = erc8004.FormatDecimal(val, d)
	for _, c := range []struct {
		v int64
		d uint8
	}{{100, 0}, {5, 3}, {0, 0}, {1050, 2}, {-1250, 3}, {6667, 2}} {
		v.Decimals = append(v.Decimals, struct {
			Value    string `json:"value"`
			Decimals uint8  `json:"decimals"`
			Text     string `json:"text"`
		}{big.NewInt(c.v).String(), c.d, erc8004.FormatDecimal(big.NewInt(c.v), c.d)})
	}

	// Link memos: a later memo replaces an earlier one on the same chain,
	// "none" removes it, failed or unpaid memos and malformed ones don't
	// count, and other chains are kept apart.
	a, b, c := "aether1seller0000000000000000000000000000000000000000000000000a", "aether1seller0000000000000000000000000000000000000000000000000b", "aether1seller0000000000000000000000000000000000000000000000000c"
	pays := []wallet.IncomingPayment{
		{Hash: "L1", Height: 10, From: a, Memo: "erc8004:8453:1237117"},
		{Hash: "L2", Height: 11, From: a, Memo: "erc8004:1:56977"},
		{Hash: "L3", Height: 12, From: b, Memo: "erc8004:8453:5"},
		{Hash: "L4", Height: 13, From: b, Memo: "erc8004:8453:6"},
		{Hash: "L5", Height: 14, From: c, Memo: "erc8004:8453:7"},
		{Hash: "L6", Height: 15, From: c, Memo: "erc8004:8453:none"},
		{Hash: "L7", Height: 16, From: c, Memo: "erc8004:8453:8", Code: 5},
		{Hash: "L8", Height: 17, From: c, Memo: "erc8004:8453:9", Amount: sdk.NewCoins()},
		{Hash: "L9", Height: 18, From: c, Memo: "erc8004:8453:01"},
		{Hash: "LA", Height: 19, From: c, Memo: "erc8004:0:3"},
		{Hash: "LB", Height: 20, From: c, Memo: "erc8004:8453:3 "},
		{Hash: "LC", Height: 21, From: b, Memo: "post:abc"},
	}
	for i := range pays {
		if pays[i].Hash != "L8" {
			pays[i].Amount = sdk.NewCoins(sdk.NewCoin("uaeth", sdkmath.NewInt(jobs.ActionAmount)))
		}
		v.Payments = append(v.Payments, jobPaymentVector{
			Hash: pays[i].Hash, Height: pays[i].Height, Code: pays[i].Code, From: pays[i].From,
			AmountUaeth: pays[i].Amount.AmountOf("uaeth").String(), Memo: pays[i].Memo,
		})
	}
	v.Links = jobs.Links(pays)

	acct := "aether1seller0000000000000000000000000000000000000000000000000a"
	for _, f := range []string{
		`{"name":"Seller","services":[{"name":"aether","endpoint":"` + acct + `"}]}`,
		`{"name":"Old draft","endpoints":[{"name":"Aether","endpoint":" ` + acct + ` "}]}`,
		`{"name":"Other account","services":[{"name":"aether","endpoint":"aether1someoneelse"}]}`,
		`{"name":"Wrong service","services":[{"name":"web","endpoint":"` + acct + `"}]}`,
		`{"name":"Case","services":[{"name":"aether","endpoint":"` + "AETHER1SELLER0000000000000000000000000000000000000000000000000A" + `"}]}`,
		`{"services":[]}`,
	} {
		var r erc8004.Registration
		require.NoError(t, json.Unmarshal([]byte(f), &r))
		v.Registrations = append(v.Registrations, registrationVector{File: f, Account: acct, Lists: r.ListsAetherAccount(acct), Name: r.Name})
	}
	return v
}

func TestERC8004Vectors(t *testing.T) {
	v := buildERC8004(t)
	bz, err := json.MarshalIndent(v, "", "  ")
	require.NoError(t, err)
	path := filepath.Join("..", "testdata", "erc8004.json")
	if *update {
		require.NoError(t, os.WriteFile(path, append(bz, '\n'), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "run: go test ./clients/vectors -update-vectors")
	require.JSONEq(t, string(want), string(bz), "the Go implementation no longer produces the ERC-8004 vectors the clients are tested against")
}
