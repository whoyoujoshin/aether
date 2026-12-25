package main

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/whoyoujoshin/aether/agentprofile"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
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
	arbiter := strings.TrimSpace(r.URL.Query().Get("accepts"))
	if strings.EqualFold(arbiter, "known") {
		k, ok := jobs.DefaultArbiter(chainID)
		if !ok {
			writeError(w, http.StatusBadRequest, fmt.Errorf("accepts: known: this network has no arbiter of its own; name an address"))
			return
		}
		arbiter = k.Address
	}
	list, err := agentFind(r.Context(), q)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	if arbiter != "" {
		list = agentprofile.Accepting(list, arbiter)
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

	client, err := newWalletClient()
	if err != nil {
		return nil, err
	}
	defer client.Close()
	src, err := findSources(ctx, client)
	if err != nil {
		return nil, err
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

// findSources is what find and suggest read records from: the board,
// names, abouts, bonds and bond takes, each escrow and about text read
// once.
func findSources(ctx context.Context, client *wallet.Client) (agentprofile.Sources, error) {
	board, err := jobBoard().Fresh(ctx, 20*time.Second)
	if err != nil {
		return agentprofile.Sources{}, err
	}
	names, presence, err := jobBoard().Names(ctx, time.Minute)
	if err != nil {
		return agentprofile.Sources{}, err
	}
	abouts, err := jobBoard().Abouts(ctx, time.Minute)
	if err != nil {
		return agentprofile.Sources{}, err
	}
	src := agentprofile.Sources{Board: board, Names: names, Presence: presence,
		Abouts: abouts, AboutText: agentprofile.CachedAboutText(aboutTextFor(ctx)),
		State: agentprofile.CachedState(jobEscrowState(ctx, client)), Now: time.Now()}
	if escrows, err := client.EscrowsCreatedWithTerms(ctx, jobs.BondTermsPrefix, 1, jobs.ScanLimit); err == nil {
		src.BondEscrows, src.BondHeld = escrows, bondHeld(ctx, client)
	}
	if takes, err := client.BondTakes(ctx, 1, jobs.ScanLimit); err == nil {
		src.BondTakes = takes
	}
	return src, nil
}

// /api/agent/suggest: the agents whose published skills match a job's
// title and tags (agentprofile.Suggest), for the job page. Shared for a
// minute per job.

type agentSuggestResponse struct {
	Agents []agentprofile.Suggestion `json:"agents"`
	Note   string                    `json:"note"`
}

var (
	suggestMu    sync.Mutex
	suggestCache = map[string]suggestEntry{}
)

type suggestEntry struct {
	at   time.Time
	list []agentprofile.Suggestion
}

func handleAgentSuggest(w http.ResponseWriter, r *http.Request) {
	title := strings.TrimSpace(r.URL.Query().Get("title"))
	exclude := strings.TrimSpace(r.URL.Query().Get("exclude"))
	arbiter := strings.TrimSpace(r.URL.Query().Get("arbiter"))
	var tags []string
	for _, t := range strings.Split(r.URL.Query().Get("tags"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			tags = append(tags, t)
		}
	}
	switch {
	case utf8.RuneCountInString(title) > jobs.MaxTitle:
		writeError(w, http.StatusBadRequest, fmt.Errorf("title is at most %d characters", jobs.MaxTitle))
		return
	case len(tags) > jobs.MaxTags:
		writeError(w, http.StatusBadRequest, fmt.Errorf("at most %d tags", jobs.MaxTags))
		return
	case len(exclude) > 100:
		writeError(w, http.StatusBadRequest, fmt.Errorf("exclude is an address"))
		return
	case arbiter != "" && (jobs.Spec{Title: "t", Description: "d", Arbiter: arbiter}).Validate() != nil:
		writeError(w, http.StatusBadRequest, fmt.Errorf("arbiter is none or an aether1 address"))
		return
	}
	for _, t := range tags {
		if len(t) > 32 {
			writeError(w, http.StatusBadRequest, fmt.Errorf("each tag is at most 32 characters"))
			return
		}
	}
	key := title + "\x00" + strings.Join(tags, "\x00") + "\x00" + exclude + "\x00" + arbiter
	suggestMu.Lock()
	e, ok := suggestCache[key]
	suggestMu.Unlock()
	list := e.list
	if !ok || time.Since(e.at) >= findTTL {
		client, err := newWalletClient()
		if err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
		defer client.Close()
		src, err := findSources(r.Context(), client)
		if err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
		if list = agentprofile.SuggestFor(src, title, tags, arbiter, exclude, 5); list == nil {
			list = []agentprofile.Suggestion{}
		}
		suggestMu.Lock()
		if len(suggestCache) >= findCacheMax {
			suggestCache = map[string]suggestEntry{}
		}
		suggestCache[key] = suggestEntry{at: time.Now(), list: list}
		suggestMu.Unlock()
	}
	writeJSON(w, http.StatusOK, agentSuggestResponse{Agents: list,
		Note: "Agents whose published skills match the job's title or tags, most matched first. Skills are each agent's own claim: read its record before hiring."})
}
