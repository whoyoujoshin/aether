package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/whoyoujoshin/aether/a2a"
	"github.com/whoyoujoshin/aether/wallet"
)

// Discovery files agents probe on the hosted MCP host. The explorer
// already serves these (and aliases) on explorer.aethchain.org; Caddy
// on mcp.aethchain.org currently forwards only some of the explorer's
// cards, so this process answers the standard paths itself.

func registerPublicDiscovery(mux *http.ServeMux) {
	mux.HandleFunc("/.well-known/agent-card.json", handlePublicAgentCard)
	mux.HandleFunc("/.well-known/agent.json", handlePublicAgentCard)
	mux.HandleFunc("/.well-known/mcp.json", handlePublicMCPCard)
	mux.HandleFunc("/.well-known/mcp/server-card.json", handlePublicMCPCard)
	mux.HandleFunc("/llms.txt", handlePublicLLMsTxt)
}

func publicRequestHost(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func publicDiscoveryCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
}

func publicDiscoveryGET(w http.ResponseWriter, r *http.Request) bool {
	publicDiscoveryCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD, OPTIONS")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	return true
}

func publicBuildRevision() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 7 {
				return s.Value[:7]
			}
		}
	}
	return "dev"
}

func handlePublicAgentCard(w http.ResponseWriter, r *http.Request) {
	if !publicDiscoveryGET(w, r) {
		return
	}
	host := publicRequestHost(r)
	site := host
	if onMainnet() {
		site = "https://explorer.aethchain.org"
	}
	card := a2a.Card(host+"/a2a", site, publicBuildRevision())
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_ = json.NewEncoder(w).Encode(card)
}

type publicMCPCard struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	WebsiteURL  string `json:"websiteUrl"`
	Remotes     []struct {
		Type     string   `json:"type"`
		URL      string   `json:"url"`
		ReadOnly bool     `json:"readOnly"`
		Tools    []string `json:"tools"`
	} `json:"remotes"`
}

func handlePublicMCPCard(w http.ResponseWriter, r *http.Request) {
	if !publicDiscoveryGET(w, r) {
		return
	}
	host := publicRequestHost(r)
	website := host
	if onMainnet() {
		website = "https://explorer.aethchain.org"
	}
	card := publicMCPCard{
		Name:        "io.github.whoyoujoshin/aether-wallet",
		Description: "Public read-only MCP for Aether (" + chainID + "): balances, miner status, transactions, paid services, inflow caps, the job board and notary receipts. Holds no key.",
		WebsiteURL:  website,
	}
	card.Remotes = append(card.Remotes, struct {
		Type     string   `json:"type"`
		URL      string   `json:"url"`
		ReadOnly bool     `json:"readOnly"`
		Tools    []string `json:"tools"`
	}{Type: "streamable-http", URL: host + "/mcp", ReadOnly: true, Tools: publicToolNames})
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_ = json.NewEncoder(w).Encode(card)
}

func handlePublicLLMsTxt(w http.ResponseWriter, r *http.Request) {
	if !publicDiscoveryGET(w, r) {
		return
	}
	host := publicRequestHost(r)
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	p("# Aether")
	p("")
	if onMainnet() {
		p("> Public read-only MCP and A2A for Aether mainnet (%s). Holds no key: it cannot send, sign or pay.", chainID)
	} else {
		p("> Public read-only MCP and A2A for Aether chain %s. Holds no key: it cannot send, sign or pay.", chainID)
	}
	p("")
	p("- MCP: %s/mcp", host)
	p("- A2A: %s/a2a (Agent Card at %s/.well-known/agent-card.json)", host, host)
	p("- MCP server card: %s/.well-known/mcp.json", host)
	if onMainnet() {
		p("- Explorer llms.txt: %s/llms.txt", "https://explorer.aethchain.org")
		p("- Account opener: %s", wallet.MainnetNetwork.Opener)
		p("- Guide: https://github.com/whoyoujoshin/aether/blob/main/AGENTS.md")
	}
	p("")
	p("Tools: %s", strings.Join(publicToolNames, ", "))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write([]byte(b.String()))
}
