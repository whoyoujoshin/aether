package wallet

import (
	"context"
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
)

// CometBFT's tx search (behind the SDK's GetTxsEvent) loads every
// transaction matching a query into memory, then sorts and pages. A
// "newest N" query with no height bound therefore costs the whole
// history of whatever it names: an active validator is a transfer
// recipient in nearly every find on the chain, so one address page read
// tens of thousands of transactions and stalled the public node
// (2026-12-20 and 2026-12-21). RecentTxs asks for the same newest N one
// height slab at a time, walking back from the tip, so a query never
// loads more than one slab's matches.
const (
	// recentFirstSlab is the first slab's height span (~11 minutes).
	recentFirstSlab = 120
	// recentMaxSlab caps a slab's span (~9 hours at 5.6 s blocks).
	recentMaxSlab = 5760
	// recentMaxQueries caps the slabs one call reads. With the growth
	// below, 80 slabs reach back about 440,000 blocks.
	recentMaxQueries = 80
)

// WalkRecent asks fetch for the newest limit matches of query, one
// height slab at a time from tip back towards block 1, until limit are
// found, block 1 is passed or recentMaxQueries slabs are read. fetch
// gets the slab's full query and how many matches are still wanted,
// and returns how many it kept (at most want). A slab that finds
// nothing grows the next one 4x, one that finds under half of what was
// wanted 2x, up to recentMaxSlab.
func WalkRecent(query string, tip int64, limit int, fetch func(slabQuery string, want int) (int, error)) error {
	if limit <= 0 || tip < 1 {
		return nil
	}
	found := 0
	hi, span := tip, int64(recentFirstSlab)
	for q := 0; hi >= 1 && found < limit && q < recentMaxQueries; q++ {
		lo := max(1, hi-span+1)
		want := limit - found
		got, err := fetch(slabQuery(query, lo, hi), want)
		if err != nil {
			return err
		}
		got = min(max(got, 0), want)
		found += got
		switch {
		case got == 0:
			span *= 4
		case got < want/2:
			span *= 2
		}
		span = min(span, recentMaxSlab)
		hi = lo - 1
	}
	return nil
}

// RecentTxs returns up to limit transactions matching query, newest
// first: from historyd in one search when s is one (history.go), else
// through WalkRecent. An empty query matches every transaction.
// txs[i] is resps[i]'s decoded transaction, or nil.
func RecentTxs(ctx context.Context, s txSearcher, query string, tip int64, limit int) ([]*sdk.TxResponse, []*txtypes.Tx, error) {
	if hs, ok := s.(historySearcher); ok {
		// historyd pages the newest matches without loading them all: one
		// search, no slabs. If it can't answer, walk the node's slabs.
		resps, txs, err := newestFromHistory(ctx, hs.history, query, limit)
		if err == nil {
			return resps, txs, nil
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		noteHistoryFallback(err)
		s = hs.node
	}
	var resps []*sdk.TxResponse
	var txs []*txtypes.Tx
	err := WalkRecent(query, tip, limit, func(q string, want int) (int, error) {
		resp, err := s.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{
			Query:   q,
			OrderBy: txtypes.OrderBy_ORDER_BY_DESC,
			Page:    1,
			Limit:   uint64(want),
		})
		if err != nil {
			return 0, err
		}
		got := 0
		for i, r := range resp.TxResponses {
			if got == want {
				break
			}
			resps = append(resps, r)
			var tx *txtypes.Tx
			if i < len(resp.Txs) {
				tx = resp.Txs[i]
			}
			txs = append(txs, tx)
			got++
		}
		return got, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return resps, txs, nil
}

func slabQuery(query string, lo, hi int64) string {
	bounds := fmt.Sprintf("tx.height>=%d AND tx.height<=%d", lo, hi)
	if query == "" {
		return bounds
	}
	return query + " AND " + bounds
}
