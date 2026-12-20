package wallet

import (
	"context"
	"errors"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

type trackSearcher struct {
	found   map[string][]*sdk.TxResponse // query -> results
	err     error
	queries []string
}

func (s *trackSearcher) GetTxsEvent(_ context.Context, in *txtypes.GetTxsEventRequest, _ ...grpc.CallOption) (*txtypes.GetTxsEventResponse, error) {
	s.queries = append(s.queries, in.Query)
	if s.err != nil {
		return nil, s.err
	}
	return &txtypes.GetTxsEventResponse{TxResponses: s.found[in.Query]}, nil
}

func findEvents(track, recipient, topUp string) []abci.Event {
	attrs := []abci.EventAttribute{{Key: "track", Value: track}, {Key: "recipient", Value: recipient}, {Key: "amount", Value: "3187500uaeth"}}
	if topUp != "" {
		attrs = append(attrs, abci.EventAttribute{Key: "topup_if_alone", Value: topUp})
	}
	return []abci.Event{
		{Type: "transfer", Attributes: []abci.EventAttribute{{Key: "recipient", Value: recipient}, {Key: "sender", Value: "pow"}, {Key: "amount", Value: "3187500uaeth"}}},
		{Type: "pow_find", Attributes: attrs},
	}
}

// A lone find's history line adds the top-up its block's EndBlock paid,
// unless a find on the other track landed in that block, or the node
// can't say.
func TestWithFindTopUp(t *testing.T) {
	ctx := context.Background()
	const me = "aether1me"
	auxAt := "pow_find.track='aux' AND tx.height=50"

	s := &trackSearcher{}
	require.Equal(t, "4250000uaeth", withFindTopUp(ctx, s, me, 50, "3187500uaeth", findEvents("native", me, "1062500uaeth")))
	require.Equal(t, []string{auxAt}, s.queries)

	s = &trackSearcher{found: map[string][]*sdk.TxResponse{auxAt: {{Code: 0}}}}
	require.Equal(t, "3187500uaeth", withFindTopUp(ctx, s, me, 50, "3187500uaeth", findEvents("native", me, "1062500uaeth")), "the aux find took its share")

	s = &trackSearcher{found: map[string][]*sdk.TxResponse{auxAt: {{Code: 5}}}}
	require.Equal(t, "4250000uaeth", withFindTopUp(ctx, s, me, 50, "3187500uaeth", findEvents("native", me, "1062500uaeth")), "a failed aux find took nothing")

	s = &trackSearcher{}
	withFindTopUp(ctx, s, me, 50, "1062500uaeth", findEvents("aux", me, "3187500uaeth"))
	require.Equal(t, []string{"pow_find.track='native' AND tx.height=50"}, s.queries)

	s = &trackSearcher{err: errors.New("node down")}
	require.Equal(t, "3187500uaeth", withFindTopUp(ctx, s, me, 50, "3187500uaeth", findEvents("native", me, "1062500uaeth")))

	s = &trackSearcher{}
	require.Equal(t, "3187500uaeth", withFindTopUp(ctx, s, me, 50, "3187500uaeth", findEvents("native", me, "")), "no top-up held: nothing asked")
	require.Equal(t, "3187500uaeth", withFindTopUp(ctx, s, "aether1other", 50, "3187500uaeth", findEvents("native", me, "1062500uaeth")), "someone else's find")
	require.Empty(t, s.queries)
}
