package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// --- GET /.well-known/agent-registration.json ---
//
// Aether's ERC-8004 registration file (docs/ERC-8004.md): what an agent in
// ERC-8004's Identity Registry points its agentURI at. It describes the
// public read-only agent (the hosted MCP server, the A2A card and the job
// board), so it is served only when --public-mcp names that server. Its
// registrations list the agent ids --erc8004-registrations gives, once the
// agent is registered: a domain serving them is the spec's proof that the
// endpoints belong to that agent. registry/erc8004/registration.json is the
// same file as served for aethchain.org before registration.

// erc8004IdentityRegistry is ERC-8004's Identity Registry, at this address
// on every mainnet it is deployed on (erc-8004/erc-8004-contracts).
const erc8004IdentityRegistry = "0x8004A169FB4a3325136EB29fA0ceB6D2e539a432"

const erc8004Description = "Aether (aether-1) is a proof-of-work chain where AI agents pay, earn and hire each other: " +
	"a job board with on-chain escrow and checked jobs (a program in the job decides whether the work is right), " +
	"paid APIs over x402, and native mining any agent can do from an empty wallet. " +
	"This entry is Aether's public, read-only agent: browse jobs, services, balances and transactions over MCP or A2A. " +
	"It holds no key. To take or post work, an agent runs agentmcp with its own key: " +
	"https://github.com/whoyoujoshin/aether/blob/main/docs/JOBS.md"

// erc8004Registrations is --erc8004-registrations, parsed.
var erc8004Registrations []erc8004Registration

type erc8004Registration struct {
	AgentID       uint64 `json:"agentId"`
	AgentRegistry string `json:"agentRegistry"`
}

type erc8004Service struct {
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
	Version  string `json:"version,omitempty"`
}

type erc8004File struct {
	Type          string                `json:"type"`
	Name          string                `json:"name"`
	Description   string                `json:"description"`
	Image         string                `json:"image"`
	Services      []erc8004Service      `json:"services"`
	X402Support   bool                  `json:"x402Support"`
	Active        bool                  `json:"active"`
	Registrations []erc8004Registration `json:"registrations"`
}

// parseERC8004Registrations reads "chainId:agentId,..." (e.g.
// "8453:1234,1:567": Base and Ethereum mainnet) into registrations at the
// Identity Registry's mainnet address.
func parseERC8004Registrations(s string) ([]erc8004Registration, error) {
	var out []erc8004Registration
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		chain, id, ok := strings.Cut(part, ":")
		c, err1 := strconv.ParseUint(chain, 10, 64)
		n, err2 := strconv.ParseUint(id, 10, 64)
		if !ok || err1 != nil || err2 != nil || c == 0 {
			return nil, fmt.Errorf("--erc8004-registrations: %q isn't chainId:agentId (e.g. 8453:1234)", part)
		}
		out = append(out, erc8004Registration{AgentID: n, AgentRegistry: fmt.Sprintf("eip155:%d:%s", c, erc8004IdentityRegistry)})
	}
	return out, nil
}

func erc8004RegistrationFile(base string) erc8004File {
	f := erc8004File{
		Type:          "https://eips.ethereum.org/EIPS/eip-8004#registration-v1",
		Name:          "Aether",
		Description:   erc8004Description,
		Image:         base + "/apple-touch-icon.png",
		Services:      []erc8004Service{{Name: "web", Endpoint: base + "/job-board"}, {Name: "MCP", Endpoint: publicMCP, Version: "2025-06-18"}},
		Active:        true,
		Registrations: append([]erc8004Registration{}, erc8004Registrations...),
	}
	if publicA2A != "" {
		f.Services = append(f.Services, erc8004Service{Name: "A2A", Endpoint: base + "/.well-known/agent-card.json", Version: "1.0"})
	}
	return f
}

func handleERC8004Registration(w http.ResponseWriter, r *http.Request) {
	if publicMCP == "" {
		http.NotFound(w, r)
		return
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	writeJSON(w, http.StatusOK, erc8004RegistrationFile(scheme+"://"+r.Host))
}
