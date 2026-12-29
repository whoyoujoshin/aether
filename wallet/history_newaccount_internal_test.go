package wallet

import (
	"context"
	"sync/atomic"
	"testing"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/client/grpc/cmtservice"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// historyNode answers what GetTransactionHistory asks: the account, the
// tip, and transaction searches (none match), counting the searches.
type historyNode struct {
	authtypes.UnimplementedQueryServer
	known    string
	searches atomic.Int64
}

type historyTip struct {
	cmtservice.UnimplementedServiceServer
}

type historyTxs struct {
	txtypes.UnimplementedServiceServer
	n *historyNode
}

func (n *historyNode) AccountInfo(_ context.Context, req *authtypes.QueryAccountInfoRequest) (*authtypes.QueryAccountInfoResponse, error) {
	if req.Address != n.known {
		return nil, status.Errorf(codes.NotFound, "account %s not found", req.Address)
	}
	return &authtypes.QueryAccountInfoResponse{Info: &authtypes.BaseAccount{Address: req.Address, AccountNumber: 7, Sequence: 3}}, nil
}

func (*historyTip) GetLatestBlock(context.Context, *cmtservice.GetLatestBlockRequest) (*cmtservice.GetLatestBlockResponse, error) {
	return &cmtservice.GetLatestBlockResponse{Block: &cmtproto.Block{Header: cmtproto.Header{Height: 400_000}}}, nil
}

func (h *historyTxs) GetTxsEvent(context.Context, *txtypes.GetTxsEventRequest) (*txtypes.GetTxsEventResponse, error) {
	h.n.searches.Add(1)
	return &txtypes.GetTxsEventResponse{}, nil
}

func historyClient(t *testing.T, n *historyNode) *Client {
	c := bufClient(t, func(s *grpc.Server) {
		authtypes.RegisterQueryServer(s, n)
		cmtservice.RegisterServiceServer(s, &historyTip{})
		txtypes.RegisterServiceServer(s, &historyTxs{n: n})
	})
	c.authClient = authtypes.NewQueryClient(c.conn)
	return c
}

// A new agent's address has no account yet: its (empty) history comes
// back without a single transaction search.
func TestGetTransactionHistory_NoAccountSearchesNothing(t *testing.T) {
	n := &historyNode{known: sdk.AccAddress("history_known_acct__").String()}
	c := historyClient(t, n)
	txs, err := c.GetTransactionHistory(sdk.AccAddress("history_new_account_").String(), 10)
	require.NoError(t, err)
	require.NotNil(t, txs)
	require.Empty(t, txs)
	require.Zero(t, n.searches.Load())
}

// An existing account is still searched (here every slab of all three
// searches back to block 1, since nothing matches).
func TestGetTransactionHistory_ExistingAccountIsSearched(t *testing.T) {
	n := &historyNode{known: sdk.AccAddress("history_known_acct__").String()}
	c := historyClient(t, n)
	txs, err := c.GetTransactionHistory(n.known, 10)
	require.NoError(t, err)
	require.Empty(t, txs)
	require.Greater(t, n.searches.Load(), int64(200), "three searches walking back to block 1")
}
