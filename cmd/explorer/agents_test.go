package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

func TestAgentCard(t *testing.T) {
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"result":{"sync_info":{"latest_block_height":"113900"}}}`))
	}))
	defer node.Close()
	faucetGets := 0
	faucet := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method, "checking the faucet never asks it for funds")
		faucetGets++
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer faucet.Close()

	saved := []string{rpcEndpoint, chainID, publicRPC, publicGRPC, publicFaucet, publicSeed}
	t.Cleanup(func() {
		rpcEndpoint, chainID, publicRPC, publicGRPC, publicFaucet, publicSeed = saved[0], saved[1], saved[2], saved[3], saved[4], saved[5]
	})

	get := func() agentCardDTO {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/agents", nil)
		req.Host = "explorer.example:8081"
		handleAgents(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		var card agentCardDTO
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &card))
		return card
	}

	// Full defaults on aether-1: its public endpoints from wallet.Network,
	// all TLS; no faucet, and no seed unless the flag names one. No
	// plain-HTTP warning here.
	rpcEndpoint, chainID = node.URL, "aether-1"
	publicRPC, publicGRPC, publicSeed, publicFaucet = "", "", "", ""
	resolvePublicEndpoints()
	card := get()
	require.Equal(t, "aether-1", card.ChainID)
	require.Equal(t, int64(113900), card.Height)
	require.Equal(t, agentEndpointsDTO{RPC: wallet.MainnetNetwork.RPC, GRPC: wallet.MainnetNetwork.GRPC,
		Explorer: "http://explorer.example:8081"}, card.Endpoints)
	require.NotContains(t, card.Endpoints.RPC, "157-245-252-221", "never the retired testnet's seed")
	require.True(t, strings.HasPrefix(card.Endpoints.RPC, "https://"), "the default is TLS now, not the plain-HTTP seed port")
	require.NotContains(t, card.Warnings, "Endpoints are plain HTTP (no TLS): some sandboxes won't reach them.")

	// An operator who overrides the faucet with a plain-HTTP one still gets
	// warned -- the check is real, not just satisfied by the new defaults.
	publicFaucet = faucet.URL
	resolvePublicEndpoints()
	card = get()
	require.Equal(t, faucet.URL, card.Endpoints.Faucet, "flags win over the default")
	require.True(t, card.Authz.Active)
	require.NotNil(t, card.Faucet)
	require.True(t, *card.Faucet.Reachable)
	require.Contains(t, card.MCP.Install, "@latest")
	require.Contains(t, card.Warnings, "Endpoints are plain HTTP (no TLS): some sandboxes won't reach them.")
	get()
	require.Equal(t, 1, faucetGets, "the faucet check is cached")

	// Another chain advertises only what it's told to.
	chainID, publicRPC, publicGRPC, publicFaucet, publicSeed = "aether-devnet", "", "", "", ""
	resolvePublicEndpoints()
	card = get()
	require.Empty(t, card.Endpoints.RPC)
	require.Nil(t, card.Faucet)
}

// The card must list exactly the tools agentmcp registers, each once.
// Public mode (--http) registers its read-only tools again under the
// same names, so a name found twice is still one tool.
func TestAgentCard_ListsEveryAgentmcpTool(t *testing.T) {
	files, err := filepath.Glob("../agentmcp/*.go")
	require.NoError(t, err)
	re := regexp.MustCompile(`Name:\s+"([a-z0-9_]+)"`)
	// The hosted test wallet (sandbox.go, jobs_sandbox.go) is its own
	// server with its own list; every other file registers the wallet's
	// tools.
	names := func(include func(string) bool) []string {
		seen := map[string]bool{}
		var out []string
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") || !include(filepath.Base(f)) {
				continue
			}
			src, err := os.ReadFile(f)
			require.NoError(t, err)
			for _, m := range re.FindAllStringSubmatch(string(src), -1) {
				if !seen[m[1]] {
					seen[m[1]] = true
					out = append(out, m[1])
				}
			}
		}
		sort.Strings(out)
		return out
	}
	sorted := func(s []string) []string {
		out := append([]string(nil), s...)
		sort.Strings(out)
		return out
	}
	testWallet := func(f string) bool { return f == "sandbox.go" || f == "jobs_sandbox.go" }
	wallet := names(func(f string) bool { return !testWallet(f) })
	require.NotEmpty(t, wallet)
	require.Equal(t, wallet, sorted(agentmcpTools))
	require.Equal(t, names(testWallet), sorted(testWalletTools))
}

// The explorer's list of tools agentmcp leaves out on aether-1 is
// agentmcp's own testnetOnlyTools, and a mainnet card lists none of them.
func TestAgentCard_MainnetLeavesOutTestnetTools(t *testing.T) {
	src, err := os.ReadFile("../agentmcp/main.go")
	require.NoError(t, err)
	m := regexp.MustCompile(`var testnetOnlyTools = \[\]string\{([^}]*)\}`).FindSubmatch(src)
	require.NotNil(t, m, "cmd/agentmcp/main.go still declares testnetOnlyTools")
	var theirs []string
	for _, q := range regexp.MustCompile(`"([a-z_]+)"`).FindAllSubmatch(m[1], -1) {
		theirs = append(theirs, string(q[1]))
	}
	require.ElementsMatch(t, theirs, mainnetOffTools)

	saved := chainID
	t.Cleanup(func() { chainID = saved })
	chainID = "aether-1"
	for _, name := range mainnetOffTools {
		require.NotContains(t, walletTools(), name)
	}
	chainID = "aether-testnet-1"
	for _, name := range mainnetOffTools {
		require.Contains(t, walletTools(), name)
	}
}
