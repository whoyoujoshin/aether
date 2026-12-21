package wallet

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// slabSearcher answers height-bounded searches the way CometBFT does:
// it loads every match in the bounds, then sorts and pages. loaded is
// the most any one query loaded, the memory a real node would hold.
type slabSearcher struct {
	heights []int64 // matching transactions' heights, ascending
	queries []string
	spans   []int64
	loaded  int
	total   int
}

var slabRe = regexp.MustCompile(`tx\.height>=(\d+) AND tx\.height<=(\d+)$`)

func (f *slabSearcher) GetTxsEvent(_ context.Context, in *txtypes.GetTxsEventRequest, _ ...grpc.CallOption) (*txtypes.GetTxsEventResponse, error) {
	f.queries = append(f.queries, in.Query)
	m := slabRe.FindStringSubmatch(in.Query)
	if m == nil {
		return nil, fmt.Errorf("unbounded query %q", in.Query)
	}
	lo, _ := strconv.ParseInt(m[1], 10, 64)
	hi, _ := strconv.ParseInt(m[2], 10, 64)
	f.spans = append(f.spans, hi-lo+1)
	var match []*sdk.TxResponse
	for i := len(f.heights) - 1; i >= 0; i-- { // newest first
		if h := f.heights[i]; h >= lo && h <= hi {
			match = append(match, &sdk.TxResponse{TxHash: fmt.Sprintf("TX%d-%d", h, i), Height: h})
		}
	}
	f.loaded = max(f.loaded, len(match))
	f.total += len(match)
	resp := &txtypes.GetTxsEventResponse{Total: uint64(len(match))}
	n := min(int(in.Limit), len(match))
	resp.TxResponses = match[:n]
	for range resp.TxResponses {
		resp.Txs = append(resp.Txs, &txtypes.Tx{Body: &txtypes.TxBody{}})
	}
	return resp, nil
}

func every(from, to, step int64) []int64 {
	var hs []int64
	for h := from; h <= to; h += step {
		hs = append(hs, h)
	}
	return hs
}

func TestRecentTxs_DenseAddressLoadsOneSlab(t *testing.T) {
	// A validator paid by nearly every find: a match in every block.
	f := &slabSearcher{heights: every(1, 270_000, 1)}
	resps, txs, err := RecentTxs(context.Background(), f, "transfer.recipient='aether1v'", 270_000, 20)
	require.NoError(t, err)
	require.Len(t, resps, 20)
	require.Len(t, txs, 20)
	require.Equal(t, int64(270_000), resps[0].Height)
	require.Equal(t, int64(269_981), resps[19].Height)
	require.Len(t, f.queries, 1)
	require.Equal(t, "transfer.recipient='aether1v' AND tx.height>=269881 AND tx.height<=270000", f.queries[0])
	require.Equal(t, recentFirstSlab, f.loaded, "the node loads one slab, not 270,000 transactions")
}

func TestRecentTxs_NewestFirstAcrossSlabs(t *testing.T) {
	f := &slabSearcher{heights: []int64{3, 50, 9_000, 120_000, 199_990, 199_999}}
	resps, _, err := RecentTxs(context.Background(), f, "message.sender='aether1a'", 200_000, 5)
	require.NoError(t, err)
	var got []int64
	for _, r := range resps {
		got = append(got, r.Height)
	}
	require.Equal(t, []int64{199_999, 199_990, 120_000, 9_000, 50}, got)
	for i, q := range f.queries {
		require.True(t, strings.HasPrefix(q, "message.sender='aether1a' AND tx.height>="), q)
		require.LessOrEqual(t, f.spans[i], int64(recentMaxSlab))
	}
	// Slabs tile the range with no gap or overlap.
	var prevLo int64
	for i, q := range f.queries {
		m := slabRe.FindStringSubmatch(q)
		lo, _ := strconv.ParseInt(m[1], 10, 64)
		hi, _ := strconv.ParseInt(m[2], 10, 64)
		if i == 0 {
			require.Equal(t, int64(200_000), hi)
		} else {
			require.Equal(t, prevLo-1, hi)
		}
		prevLo = lo
	}
}

func TestRecentTxs_SparseAddressReachesGenesis(t *testing.T) {
	f := &slabSearcher{heights: []int64{5}}
	resps, _, err := RecentTxs(context.Background(), f, "transfer.recipient='aether1r'", 300_000, 20)
	require.NoError(t, err)
	require.Len(t, resps, 1)
	require.Equal(t, int64(5), resps[0].Height)
	require.LessOrEqual(t, len(f.queries), recentMaxQueries)
	last := f.queries[len(f.queries)-1]
	require.Contains(t, last, "tx.height>=1 AND")
}

func TestRecentTxs_EmptyQueryIsHeightOnly(t *testing.T) {
	f := &slabSearcher{heights: every(1, 1000, 1)}
	resps, _, err := RecentTxs(context.Background(), f, "", 1000, 3)
	require.NoError(t, err)
	require.Len(t, resps, 3)
	require.Equal(t, "tx.height>=881 AND tx.height<=1000", f.queries[0])
}

func TestRecentTxs_NothingAsked(t *testing.T) {
	f := &slabSearcher{}
	resps, _, err := RecentTxs(context.Background(), f, "x='y'", 0, 20)
	require.NoError(t, err)
	require.Empty(t, resps)
	resps, _, err = RecentTxs(context.Background(), f, "x='y'", 100, 0)
	require.NoError(t, err)
	require.Empty(t, resps)
	require.Empty(t, f.queries)
}
