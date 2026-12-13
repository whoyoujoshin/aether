package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

// The explorer run on aether-1 words everything for mainnet: no testnet
// text, no faucet, no request_testnet_funds, no endpoints nobody published.
// The testnet's own text is pinned by the other tests.
func TestMainnet_PagesAndCardsHaveNoTestnetWording(t *testing.T) {
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"result":{"sync_info":{"latest_block_height":"5000"}}}`))
	}))
	defer node.Close()
	saved := []string{rpcEndpoint, chainID, publicRPC, publicGRPC, publicFaucet, publicSeed, publicTestWallet, publicMCP}
	t.Cleanup(func() {
		rpcEndpoint, chainID, publicRPC, publicGRPC, publicFaucet, publicSeed, publicTestWallet, publicMCP =
			saved[0], saved[1], saved[2], saved[3], saved[4], saved[5], saved[6], saved[7]
	})
	rpcEndpoint, chainID = node.URL, "aether-1"
	publicRPC, publicGRPC, publicFaucet, publicSeed, publicTestWallet, publicMCP = "", "", "", "", "", ""
	resolvePublicEndpoints()
	require.True(t, isMainnet())

	serve := func(path string, h http.HandlerFunc) string {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		req.Host = "explorer.example"
		req.Header.Set("X-Forwarded-Proto", "https")
		h(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, path)
		return rec.Body.String()
	}
	pages := map[string]string{
		"/api/agents":                       serve("/api/agents", handleAgents),
		"/llms.txt":                         serve("/llms.txt", handleLLMsTxt),
		"/start.md":                         serve("/start.md", handleStartMd),
		"/.well-known/mcp/server-card.json": serve("/.well-known/mcp/server-card.json", handleServerCard),
	}
	for path, body := range pages {
		// The card's JSON keeps its "faucet" key (null here); that's the schema.
		low := strings.ToLower(strings.ReplaceAll(body, `"faucet"`, `""`))
		for _, bad := range []string{"testnet", "test funds", "disposable", "faucet", "157.245.252.221", "157-245-252-221"} {
			require.NotContains(t, low, bad, "%s mentions %q on mainnet", path, bad)
		}
		require.Contains(t, body, "aether-1", path)
	}

	var card agentCardDTO
	require.NoError(t, json.Unmarshal([]byte(pages["/api/agents"]), &card))
	require.Nil(t, card.Faucet, "no faucet is advertised when none is configured")
	require.Equal(t, agentEndpointsDTO{RPC: wallet.MainnetNetwork.RPC, GRPC: wallet.MainnetNetwork.GRPC, Explorer: "https://explorer.example"},
		card.Endpoints, "aether-1's published RPC and gRPC (wallet.Network), and no seed unless a flag names one")
	require.NotContains(t, card.MCP.Tools, "request_testnet_funds")
	require.Contains(t, card.MCP.Tools, "send_aeth")
	require.Nil(t, card.MCP.TestWallet)
	require.Len(t, card.MCP.Tools, len(agentmcpTools)-len(mainnetOffTools))

	var sc serverCardDTO
	require.NoError(t, json.Unmarshal([]byte(pages["/.well-known/mcp/server-card.json"]), &sc))
	require.NotContains(t, sc.Install.Tools, "request_testnet_funds")
}

// Every other chain ID keeps the testnet's text, tools and start page.
func TestMainnet_OtherChainsKeepTheirWording(t *testing.T) {
	saved := chainID
	t.Cleanup(func() { chainID = saved })
	chainID = "aether-testnet-1"
	require.False(t, isMainnet())
	require.Equal(t, agentmcpTools, walletTools())
	require.Contains(t, chainWarnings()[0], "Testnet")
	chainID = "aether-devnet-7"
	require.False(t, isMainnet())
	require.Equal(t, agentmcpTools, walletTools())
	require.Contains(t, renderStart(startParams{ChainID: chainID, Faucet: "http://f/request"}), "Testnet only")
}
