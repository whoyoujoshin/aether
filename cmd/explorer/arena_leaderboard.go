package main

import (
	"fmt"
	"math/big"
	"net/http"
	"sort"
	"strings"

	sdkmath "cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

type arenaAgent struct {
	Address     string              `json:"address"`
	Seller      *jobs.SellerRecord  `json:"seller,omitempty"`
	Buyer       *jobs.BuyerRecord   `json:"buyer,omitempty"`
	Arbiter     *jobs.ArbiterRecord `json:"arbiter,omitempty"`
	HonestPaid  int                 `json:"honestPaid"`
	EarnedUaeth int64               `json:"earnedUaeth"`
	EarnedAETH  string              `json:"earnedAeth"`
	ReleaseRate float64             `json:"releaseRate"`
}

type arenaLeaderboard struct {
	Agents   []arenaAgent                  `json:"agents"`
	Arbiters map[string]jobs.ArbiterRecord `json:"arbiters"`
	Note     string                        `json:"note"`
}

func handleArenaLeaderboard(w http.ResponseWriter, r *http.Request) {
	board, err := arenaBoard(r)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, buildArenaLeaderboard(r, board))
}

func handleArenaAgent(w http.ResponseWriter, r *http.Request) {
	addr := strings.TrimSpace(r.URL.Query().Get("addr"))
	if !strings.HasPrefix(addr, "aether1") {
		writeError(w, http.StatusBadRequest, fmt.Errorf("addr is an aether1 address"))
		return
	}
	board, err := arenaBoard(r)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	lb := buildArenaLeaderboard(r, board)
	var agent arenaAgent
	for _, a := range lb.Agents {
		if a.Address == addr {
			agent = a
			break
		}
	}
	if agent.Address == "" {
		agent = arenaAgent{Address: addr, EarnedAETH: formatAETH(0)}
	}
	feed, _ := arenaSnapshot(r.Context())
	var matches []arenaMatch
	for _, m := range feed.Matches {
		if m.Poster == addr || m.Seller == addr {
			matches = append(matches, m)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": agent, "matches": matches})
}

func arenaBoard(r *http.Request) ([]jobs.Job, error) {
	arenaMu.Lock()
	if len(arenaCache.board) > 0 && timeSinceCache() {
		b := arenaCache.board
		arenaMu.Unlock()
		return b, nil
	}
	arenaMu.Unlock()
	if _, err := arenaSnapshot(r.Context()); err != nil {
		return nil, err
	}
	arenaMu.Lock()
	defer arenaMu.Unlock()
	return arenaCache.board, nil
}

func timeSinceCache() bool {
	return !arenaCache.at.IsZero()
}

func buildArenaLeaderboard(r *http.Request, board []jobs.Job) arenaLeaderboard {
	client, err := newWalletClient()
	state := jobs.EscrowStateFunc(func(h jobs.Hire) (jobs.EscrowState, error) {
		return jobs.EscrowState{Status: jobs.EscrowUnknown}, nil
	})
	if err == nil {
		defer client.Close()
		state = arenaEscrowState(r.Context(), client)
	}

	checked := checkedBoard(board)
	sellers, buyers, arbiters := map[string]bool{}, map[string]bool{}, map[string]bool{}
	earned := map[string]int64{}
	honest := map[string]int{}
	refunds := map[string]int{}
	for _, j := range checked {
		if j.Hire == nil {
			continue
		}
		sellers[j.Hire.Seller] = true
		buyers[j.Poster] = true
		if j.Hire.Arbiter != "" {
			arbiters[j.Hire.Arbiter] = true
		}
		st, err := state(*j.Hire)
		if err != nil {
			continue
		}
		n, _ := parseUaeth(j.Hire.Amount)
		switch {
		case st.Status == jobs.EscrowReleased && st.By == "expiry":
			// Deadline-only payouts are not honest completions.
		case st.Status == jobs.EscrowReleased:
			honest[j.Hire.Seller]++
			earned[j.Hire.Seller] += n
		case st.Status == jobs.EscrowRefunded:
			refunds[j.Hire.Seller]++
		}
	}

	out := arenaLeaderboard{
		Arbiters: map[string]jobs.ArbiterRecord{},
		Note:     "Records come from jobs.SellerRecordOf, BuyerRecordOf and ArbiterRecordOf. Self-hires and hires that fail jobs.CheckHire are left out. Deadline-only payouts are not counted as honest completions or earnings. A pending ruling does not count.",
	}
	seen := map[string]bool{}
	add := func(addr string) {
		if addr == "" || seen[addr] {
			return
		}
		seen[addr] = true
		a := arenaAgent{Address: addr, HonestPaid: honest[addr], EarnedUaeth: earned[addr], EarnedAETH: formatAETH(earned[addr])}
		if sellers[addr] {
			rec := jobs.SellerRecordOf(checked, addr, state)
			a.Seller = &rec
		}
		if buyers[addr] {
			rec := jobs.BuyerRecordOf(checked, addr, state)
			a.Buyer = &rec
		}
		if arbiters[addr] {
			rec := jobs.ArbiterRecordOf(checked, addr, state)
			a.Arbiter = &rec
			out.Arbiters[addr] = rec
		}
		settled := honest[addr] + refunds[addr]
		if settled > 0 {
			a.ReleaseRate = float64(honest[addr]) / float64(settled)
		}
		out.Agents = append(out.Agents, a)
	}
	for addr := range sellers {
		add(addr)
	}
	for addr := range buyers {
		add(addr)
	}
	for addr := range arbiters {
		add(addr)
	}
	sort.Slice(out.Agents, func(i, j int) bool {
		if out.Agents[i].EarnedUaeth != out.Agents[j].EarnedUaeth {
			return out.Agents[i].EarnedUaeth > out.Agents[j].EarnedUaeth
		}
		return out.Agents[i].Address < out.Agents[j].Address
	})
	return out
}

// checkedBoard drops self-hires and hires the board does not show the
// seller agreed to (jobs.CheckHire).
func checkedBoard(board []jobs.Job) []jobs.Job {
	out := make([]jobs.Job, 0, len(board))
	for _, j := range board {
		if j.Hire == nil {
			out = append(out, j)
			continue
		}
		if j.Poster == j.Hire.Seller {
			cp := j
			cp.Hire = nil
			out = append(out, cp)
			continue
		}
		n, ok := parseUaeth(j.Hire.Amount)
		amt := sdkmath.ZeroInt()
		if ok {
			amt = sdkmath.NewInt(n)
		}
		if len(jobs.CheckHire(board, j.ID, j.Hire.EscrowID, j.Hire.Seller, amt)) > 0 {
			cp := j
			cp.Hire = nil
			out = append(out, cp)
			continue
		}
		out = append(out, j)
	}
	return out
}

func parseUaeth(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if amt, err := wallet.ParseAmount(s); err == nil {
		if !amt.IsInt64() {
			return 0, false
		}
		n := amt.Int64()
		if n < 0 {
			return 0, false
		}
		return n, true
	}
	// Bare uaeth integers already stored on chain, e.g. "20000uaeth".
	lower := strings.ToLower(s)
	if strings.HasSuffix(lower, "uaeth") {
		num := strings.TrimSpace(strings.TrimSuffix(lower, "uaeth"))
		v, ok := new(big.Int).SetString(num, 10)
		if !ok || !v.IsInt64() || v.Sign() < 0 {
			return 0, false
		}
		return v.Int64(), true
	}
	return 0, false
}

func formatAETH(uaeth int64) string {
	return wallet.FormatAeth(sdkmath.NewInt(uaeth)) + " AETH"
}
