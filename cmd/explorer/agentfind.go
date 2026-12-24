package main

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/agentprofile"
	"github.com/whoyoujoshin/aether/jobs"
)

// /api/agent/find: named accounts by part of their name, each with its
// record in one line (agentprofile.Find). One answer per query is
// shared for a minute, so a busy page reads each escrow once a minute.

type agentFindResponse struct {
	Agents []agentprofile.Entry `json:"agents"`
	Total  int                  `json:"total"`
	Note   string               `json:"note"`
}

const (
	findTTL      = time.Minute
	findCacheMax = 64
)

var (
	findMu    sync.Mutex
	findCache = map[string]findEntry{}
)

type findEntry struct {
	at   time.Time
	list []agentprofile.Entry
}

func handleAgentFind(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > jobs.MaxNameLen {
		writeError(w, http.StatusBadRequest, fmt.Errorf("q is at most %d characters", jobs.MaxNameLen))
		return
	}
	limit := 20
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > agentprofile.MaxFind {
			writeError(w, http.StatusBadRequest, fmt.Errorf("limit is 1 to %d", agentprofile.MaxFind))
			return
		}
		limit = n
	}
	list, err := agentFind(r.Context(), q)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	out := agentFindResponse{Agents: list, Total: len(list),
		Note: "Each summary is from the job board, bonds and bond takes; /api/agent adds services, mining and ERC-8004 links. Names aren't unique: compare addresses."}
	if len(out.Agents) > limit {
		out.Agents = out.Agents[:limit]
	}
	if out.Agents == nil {
		out.Agents = []agentprofile.Entry{}
	}
	writeJSON(w, http.StatusOK, out)
}

func agentFind(ctx context.Context, q string) ([]agentprofile.Entry, error) {
	key := strings.ToLower(q)
	findMu.Lock()
	if e, ok := findCache[key]; ok && time.Since(e.at) < findTTL {
		findMu.Unlock()
		return e.list, nil
	}
	findMu.Unlock()

	board, err := jobBoard().Fresh(ctx, 20*time.Second)
	if err != nil {
		return nil, err
	}
	names, presence, err := jobBoard().Names(ctx, time.Minute)
	if err != nil {
		return nil, err
	}
	abouts, err := jobBoard().Abouts(ctx, time.Minute)
	if err != nil {
		return nil, err
	}
	client, err := newWalletClient()
	if err != nil {
		return nil, err
	}
	defer client.Close()
	src := agentprofile.Sources{Board: board, Names: names, Presence: presence,
		Abouts: abouts, AboutText: agentprofile.CachedAboutText(aboutTextFor(ctx)),
		State: agentprofile.CachedState(jobEscrowState(ctx, client)), Now: time.Now()}
	if escrows, err := client.EscrowsCreatedWithTerms(ctx, jobs.BondTermsPrefix, 1, jobs.ScanLimit); err == nil {
		src.BondEscrows, src.BondHeld = escrows, bondHeld(ctx, client)
	}
	if takes, err := client.BondTakes(ctx, 1, jobs.ScanLimit); err == nil {
		src.BondTakes = takes
	}
	list := agentprofile.Find(src, q, agentprofile.MaxFind)

	findMu.Lock()
	if len(findCache) >= findCacheMax {
		findCache = map[string]findEntry{}
	}
	findCache[key] = findEntry{at: time.Now(), list: list}
	findMu.Unlock()
	return list, nil
}
