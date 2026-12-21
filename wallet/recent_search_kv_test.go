package wallet

import (
	"context"
	"fmt"
	"sort"
	"testing"

	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/libs/pubsub/query"
	"github.com/cometbft/cometbft/state/txindex/kv"
	"github.com/stretchr/testify/require"
)

// TestWalkRecent_CometBFTIndexer runs the slab queries through
// CometBFT's own tx indexer and query parser: the syntax is accepted,
// the answer is the newest matches, and no one search loads more than
// its slab's matches (the indexer reads every result it returns into
// memory, which is what stalled the public node).
func TestWalkRecent_CometBFTIndexer(t *testing.T) {
	idx := kv.NewTxIndex(dbm.NewMemDB())
	const tip = 3000
	var want []int64 // heights where aether1v is paid, newest last
	for h := int64(1); h <= tip; h++ {
		// aether1v is a transfer recipient in every block; aether1x
		// only in every 500th.
		rcpts := []string{"aether1v"}
		if h%500 == 0 {
			rcpts = append(rcpts, "aether1x")
		}
		for i, r := range rcpts {
			ev := abci.Event{Type: "transfer", Attributes: []abci.EventAttribute{{Key: "recipient", Value: r, Index: true}}}
			require.NoError(t, idx.Index(&abci.TxResult{
				Height: h, Index: uint32(i), Tx: []byte(fmt.Sprintf("tx-%d-%d", h, i)),
				Result: abci.ExecTxResult{Events: []abci.Event{ev}},
			}))
		}
		want = append(want, h)
	}

	search := func(addr string, limit int) (heights []int64, maxLoaded, queries int) {
		err := WalkRecent(fmt.Sprintf("transfer.recipient='%s'", addr), tip, limit, func(q string, n int) (int, error) {
			queries++
			parsed, err := query.New(q)
			if err != nil {
				return 0, err
			}
			res, err := idx.Search(context.Background(), parsed)
			if err != nil {
				return 0, err
			}
			maxLoaded = max(maxLoaded, len(res))
			sort.Slice(res, func(i, j int) bool { return res[i].Height > res[j].Height })
			got := min(n, len(res))
			for _, r := range res[:got] {
				heights = append(heights, r.Height)
			}
			return got, nil
		})
		require.NoError(t, err)
		return
	}

	heights, loaded, _ := search("aether1v", 20)
	require.Len(t, heights, 20)
	require.Equal(t, int64(tip), heights[0])
	require.Equal(t, int64(tip-19), heights[19])
	require.Equal(t, recentFirstSlab, loaded, "one slab's matches, not the address's %d", len(want))

	heights, loaded, queries := search("aether1x", 20)
	require.Equal(t, []int64{3000, 2500, 2000, 1500, 1000, 500}, heights)
	require.LessOrEqual(t, loaded, len(heights), "never more than the address has")
	require.Less(t, queries, 10)
}
