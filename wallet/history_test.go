package wallet

import (
	"context"
	"fmt"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// pagedHistory answers as historyd does: newest first, paged by
// (page-1)*limit, at most 100 a page, from n matches at heights n..1.
type pagedHistory struct {
	n     int
	err   error
	calls []*txtypes.GetTxsEventRequest
}

func (p *pagedHistory) GetTxsEvent(_ context.Context, in *txtypes.GetTxsEventRequest, _ ...grpc.CallOption) (*txtypes.GetTxsEventResponse, error) {
	p.calls = append(p.calls, in)
	if p.err != nil {
		return nil, p.err
	}
	limit := int(min(in.Limit, 100))
	off := (int(in.Page) - 1) * limit
	resp := &txtypes.GetTxsEventResponse{}
	for i := off; i < off+limit && i < p.n; i++ {
		h := int64(p.n - i)
		resp.TxResponses = append(resp.TxResponses, &sdk.TxResponse{TxHash: fmt.Sprintf("H%d", h), Height: h})
		resp.Txs = append(resp.Txs, &txtypes.Tx{Body: &txtypes.TxBody{}})
	}
	resp.Total = uint64(off + len(resp.TxResponses))
	return resp, nil
}

func TestRecentTxs_HistoryOneSearchNoSlabs(t *testing.T) {
	h := &pagedHistory{n: 1000}
	node := &slabSearcher{heights: every(1, 1000, 1)}
	resps, txs, err := RecentTxs(context.Background(), historySearcher{history: h, node: node}, "transfer.recipient='aether1v'", 1000, 20)
	require.NoError(t, err)
	require.Len(t, resps, 20)
	require.Len(t, txs, 20)
	require.Equal(t, int64(1000), resps[0].Height)
	require.Equal(t, int64(981), resps[19].Height)
	require.Len(t, h.calls, 1)
	require.Equal(t, "transfer.recipient='aether1v'", h.calls[0].Query, "no height slabs")
	require.Equal(t, txtypes.OrderBy_ORDER_BY_DESC, h.calls[0].OrderBy)
	require.Empty(t, node.queries, "the node isn't asked")
}

func TestRecentTxs_HistoryPagesPast100WithoutRepeats(t *testing.T) {
	h := &pagedHistory{n: 1000}
	resps, _, err := RecentTxs(context.Background(), historySearcher{history: h, node: &slabSearcher{}}, "", 1000, 250)
	require.NoError(t, err)
	require.Len(t, resps, 250)
	for i, r := range resps {
		require.Equal(t, int64(1000-i), r.Height, "row %d", i)
	}
	require.Equal(t, "tx.height>=1", h.calls[0].Query, "every transaction")
	for _, c := range h.calls {
		require.Equal(t, uint64(100), c.Limit, "one page size throughout")
	}
}

func TestRecentTxs_HistoryDownFallsBackToSlabs(t *testing.T) {
	h := &pagedHistory{err: status.Error(codes.Unavailable, "history has 1 unrepaired gap(s)")}
	node := &slabSearcher{heights: every(1, 3000, 1)}
	resps, _, err := RecentTxs(context.Background(), historySearcher{history: h, node: node}, "transfer.recipient='aether1v'", 3000, 20)
	require.NoError(t, err)
	require.Len(t, resps, 20)
	require.Equal(t, int64(3000), resps[0].Height)
	require.NotEmpty(t, node.queries)
	require.Regexp(t, `tx\.height>=\d+ AND tx\.height<=\d+$`, node.queries[0], "the node gets bounded slabs, never the bare query")
}

func TestHistorySearcher_FallsBackPerCall(t *testing.T) {
	good := &pagedHistory{n: 5}
	node := &pagedHistory{n: 2}
	s := historySearcher{history: good, node: node}
	resp, err := s.GetTxsEvent(context.Background(), &txtypes.GetTxsEventRequest{Query: "a.b='c'", Page: 1, Limit: 10})
	require.NoError(t, err)
	require.Len(t, resp.TxResponses, 5)
	require.Empty(t, node.calls)

	s.history = &pagedHistory{err: status.Error(codes.InvalidArgument, "history: query not supported")}
	resp, err = s.GetTxsEvent(context.Background(), &txtypes.GetTxsEventRequest{Query: "a.b EXISTS", Page: 1, Limit: 10})
	require.NoError(t, err)
	require.Len(t, resp.TxResponses, 2, "answered by the node")
}

func TestHistoryEnv_SetsTheHistoryConnection(t *testing.T) {
	t.Setenv(HistoryEnv, "")
	c, err := NewClient("127.0.0.1:1")
	require.NoError(t, err)
	require.Nil(t, c.history)
	require.NoError(t, c.Close())

	t.Setenv(HistoryEnv, "127.0.0.1:2")
	c, err = NewClient("127.0.0.1:1")
	require.NoError(t, err)
	require.NotNil(t, c.history)
	_, isHistory := c.wideSearcher().(historySearcher)
	require.True(t, isHistory)
	require.NoError(t, c.Close())
}
