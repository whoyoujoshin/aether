package main

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/agentprofile"
	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

// Agent profiles (docs/AGENT-PROFILE.md): one account's record from the
// job board, bonds, the service directory, mining and ERC-8004, at
// /api/agent, as a badge at /api/agent/badge.svg, and the accounts that
// claim names at /api/agent/names. Built from what the board and the
// directory already hold, so no address-wide history search.

const (
	profileTTL      = 30 * time.Second
	profileCacheMax = 512
	namesListed     = 200
)

var (
	profileMu    sync.Mutex
	profileCache = map[string]profileEntry{}
)

type profileEntry struct {
	at time.Time
	p  agentprofile.Profile
}

func handleAgentProfile(w http.ResponseWriter, r *http.Request) {
	addr := strings.TrimSpace(r.URL.Query().Get("addr"))
	if _, err := sdk.AccAddressFromBech32(addr); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid 'addr': %w", err))
		return
	}
	p, err := agentProfile(r.Context(), addr)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func handleAgentBadge(w http.ResponseWriter, r *http.Request) {
	addr := strings.TrimSpace(r.URL.Query().Get("addr"))
	if _, err := sdk.AccAddressFromBech32(addr); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid 'addr': %w", err))
		return
	}
	p, err := agentProfile(r.Context(), addr)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	_, _ = w.Write(agentprofile.Badge(p))
}

// namedAgentDTO is one account that claims a name.
type namedAgentDTO struct {
	jobs.Name
	Summary string `json:"summary,omitempty"`
}

type namedAgentsResponse struct {
	// Agents are the claims matching ?name= (earliest first), or with no
	// name the newest claims.
	Agents []namedAgentDTO `json:"agents"`
	Total  int             `json:"total" jsonschema:"accounts that claim a name"`
	Memo   string          `json:"memo" jsonschema:"how an account claims a name"`
	Note   string          `json:"note"`
}

func handleAgentNames(w http.ResponseWriter, r *http.Request) {
	names, _, err := jobBoard().Names(r.Context(), time.Minute)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	out := namedAgentsResponse{Agents: []namedAgentDTO{}, Total: len(names),
		Memo: "send 1 uaeth to " + jobs.Address() + " from the account with memo " + jobs.NamePrefix + "<name> (" + jobs.NamePrefix + "none removes it)",
		Note: "Names are each account's own claim and aren't unique; compare addresses, and see firstClaimedBy."}
	var list []jobs.Name
	if q := strings.TrimSpace(r.URL.Query().Get("name")); q != "" {
		list = jobs.ClaimantsOf(names, q)
	} else {
		for _, n := range names {
			list = append(list, n)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Height > list[j].Height })
	}
	for i, n := range list {
		if i >= namesListed {
			break
		}
		out.Agents = append(out.Agents, namedAgentDTO{Name: n})
	}
	writeJSON(w, http.StatusOK, out)
}

func agentProfile(ctx context.Context, addr string) (agentprofile.Profile, error) {
	profileMu.Lock()
	if e, ok := profileCache[addr]; ok && time.Since(e.at) < profileTTL {
		profileMu.Unlock()
		return e.p, nil
	}
	profileMu.Unlock()

	board, err := jobBoard().Fresh(ctx, 20*time.Second)
	if err != nil {
		return agentprofile.Profile{}, err
	}
	names, presence, err := jobBoard().Names(ctx, time.Minute)
	if err != nil {
		return agentprofile.Profile{}, err
	}
	links, err := jobBoard().Links(ctx, time.Minute)
	if err != nil {
		return agentprofile.Profile{}, err
	}
	abouts, err := jobBoard().Abouts(ctx, time.Minute)
	if err != nil {
		return agentprofile.Profile{}, err
	}
	client, err := newWalletClient()
	if err != nil {
		return agentprofile.Profile{}, err
	}
	defer client.Close()

	src := agentprofile.Sources{Board: board, Names: names, Presence: presence, Links: links,
		Abouts: abouts, AboutText: aboutTextFor(ctx),
		State: jobEscrowState(ctx, client), Now: time.Now(),
		Miner: func(a string) (*wallet.MinerStatus, error) { return client.MinerStatus(ctx, a) }}
	if escrows, err := client.EscrowsCreatedWithTerms(ctx, jobs.BondTermsPrefix, 1, jobs.ScanLimit); err == nil {
		src.BondEscrows, src.BondHeld = escrows, bondHeld(ctx, client)
	} else {
		src.Missing = append(src.Missing, "bonds")
	}
	if takes, err := client.BondTakes(ctx, 1, jobs.ScanLimit); err == nil {
		src.BondTakes = takes
	} else {
		src.Missing = append(src.Missing, "bond takes")
	}
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	if listings, err := serviceDirectory().Listings(dctx); err == nil {
		src.Listings = listings
	} else {
		src.Missing = append(src.Missing, "services")
	}
	cancel()
	if agentReader() != nil {
		src.Agent = func(account string, l jobs.Link) erc8004.AgentInfo {
			if l.ChainID != erc8004.ChainBase {
				return erc8004.AgentInfo{ChainID: l.ChainID, AgentID: l.AgentID, LinkTx: l.TxHash, Problem: "only links on Base are checked"}
			}
			return agentReader().Agent(ctx, account, l.AgentID, l.TxHash)
		}
	}
	p := agentprofile.Build(addr, src)

	profileMu.Lock()
	if len(profileCache) >= profileCacheMax {
		for k, e := range profileCache {
			if time.Since(e.at) >= profileTTL {
				delete(profileCache, k)
			}
		}
		if len(profileCache) >= profileCacheMax {
			profileCache = map[string]profileEntry{}
		}
	}
	profileCache[addr] = profileEntry{at: time.Now(), p: p}
	profileMu.Unlock()
	return p, nil
}
