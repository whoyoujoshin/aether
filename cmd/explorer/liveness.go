package main

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// GET /api/liveness: whether the chain is making blocks, as this
// explorer's node sees it. The pages show a banner when it isn't: during
// the halt at 134,248 (2026-12-11) the Validators page still showed the
// last 25 blocks before the halt, every validator "active", and nothing
// said no block had come for an hour.

// stallAfter is how long without a block counts as stalled: about 24
// blocks at aether-1's ~5 s, long past a slow round or a restart.
const stallAfter = 2 * time.Minute

type livenessDTO struct {
	ChainID        string `json:"chainId"`
	Height         int64  `json:"height"`
	LatestBlock    string `json:"latestBlockTime"` // RFC 3339
	Now            string `json:"now"`             // the explorer's clock, RFC 3339
	SecondsSince   int64  `json:"secondsSinceBlock"`
	StallAfterSecs int64  `json:"stallAfterSeconds"`
	// Stalled: no block for stallAfterSeconds and the node isn't catching
	// up. NodeBehind: the node itself is syncing, so its tip says nothing
	// about the chain.
	Stalled    bool `json:"stalled"`
	NodeBehind bool `json:"nodeBehind"`
}

// assessLiveness is the pure part of the report.
func assessLiveness(chainID string, height int64, latest, now time.Time, catchingUp bool) livenessDTO {
	since := now.Sub(latest)
	if since < 0 {
		since = 0
	}
	return livenessDTO{
		ChainID:        chainID,
		Height:         height,
		LatestBlock:    latest.UTC().Format(time.RFC3339),
		Now:            now.UTC().Format(time.RFC3339),
		SecondsSince:   int64(since / time.Second),
		StallAfterSecs: int64(stallAfter / time.Second),
		Stalled:        !catchingUp && since >= stallAfter,
		NodeBehind:     catchingUp,
	}
}

type livenessTip struct {
	chainID    string
	height     int64
	latest     time.Time
	catchingUp bool
}

var (
	livenessMu      sync.Mutex
	livenessCache   *livenessTip
	livenessFetched time.Time
)

// livenessTTL: one node read every few seconds however many pages poll.
// The age is worked out from the cached tip at each request, so it keeps
// counting between reads.
const livenessTTL = 5 * time.Second

func handleLiveness(w http.ResponseWriter, r *http.Request) {
	livenessMu.Lock()
	defer livenessMu.Unlock()
	if livenessCache == nil || time.Since(livenessFetched) >= livenessTTL {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		rpc, err := newRPC()
		if err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
		st, err := rpc.Status(ctx)
		if err != nil {
			writeError(w, http.StatusBadGateway, fmt.Errorf("failed to fetch chain status: %w", err))
			return
		}
		livenessCache = &livenessTip{st.NodeInfo.Network, st.SyncInfo.LatestBlockHeight, st.SyncInfo.LatestBlockTime, st.SyncInfo.CatchingUp}
		livenessFetched = time.Now()
	}
	t := livenessCache
	writeJSON(w, http.StatusOK, assessLiveness(t.chainID, t.height, t.latest, time.Now(), t.catchingUp))
}
