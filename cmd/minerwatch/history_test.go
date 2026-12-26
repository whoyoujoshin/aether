package main

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/cosmos/cosmos-sdk/client/grpc/cmtservice"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/wallet"
)

type fakeTx struct {
	txtypes.UnimplementedServiceServer
	mu      sync.Mutex
	queries []string
	fail    error
	hash    string
}

func (f *fakeTx) GetTxsEvent(_ context.Context, in *txtypes.GetTxsEventRequest) (*txtypes.GetTxsEventResponse, error) {
	f.mu.Lock()
	f.queries = append(f.queries, in.Query)
	fail := f.fail
	hash := f.hash
	f.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	if hash == "" {
		return &txtypes.GetTxsEventResponse{}, nil
	}
	return &txtypes.GetTxsEventResponse{
		TxResponses: []*sdk.TxResponse{{TxHash: hash, Height: 1000}},
		Txs: []*txtypes.Tx{{Body: &txtypes.TxBody{Messages: []*codectypes.Any{
			{TypeUrl: wallet.MsgSubmitPoWTypeURL},
		}}}},
		Total: 1,
	}, nil
}

func (f *fakeTx) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.queries...)
}

type fakeCmt struct {
	cmtservice.UnimplementedServiceServer
}

func (fakeCmt) GetLatestBlock(context.Context, *cmtservice.GetLatestBlockRequest) (*cmtservice.GetLatestBlockResponse, error) {
	return &cmtservice.GetLatestBlockResponse{
		SdkBlock: &cmtservice.Block{Header: cmtservice.Header{Height: 1000, ChainID: "aether-1"}},
	}, nil
}

func startTxNode(t *testing.T, tx txtypes.ServiceServer, withCmt bool) string {
	t.Helper()
	enc := app.MakeEncodingConfig()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.ForceServerCodec(codec.NewProtoCodec(enc.InterfaceRegistry).GRPCCodec()))
	txtypes.RegisterServiceServer(srv, tx)
	if withCmt {
		cmtservice.RegisterServiceServer(srv, &fakeCmt{})
	}
	go srv.Serve(lis) //nolint:errcheck
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func TestHistoryGRPC_PoWSubmissionsUseHistorydWhenSet(t *testing.T) {
	nodeTx := &fakeTx{hash: "NODE"}
	histTx := &fakeTx{hash: "HIST"}
	node := startTxNode(t, nodeTx, true)
	hist := startTxNode(t, histTx, false)

	t.Setenv(wallet.HistoryEnv, hist)
	c, err := newChainClient(node)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	addr := sdk.AccAddress("minerwatch_hist_____").String()
	subs, err := c.PoWSubmissions(context.Background(), addr, submissionsPerPoll)
	require.NoError(t, err)
	require.Len(t, subs, 1)
	require.Equal(t, "HIST", subs[0].Hash)

	require.NotEmpty(t, histTx.snapshot())
	for _, q := range histTx.snapshot() {
		require.Contains(t, q, "tx.fee_payer=")
		require.NotContains(t, q, "tx.height>=", "historyd gets one unbounded newest-first search")
	}
	require.Empty(t, nodeTx.snapshot(), "the node is not asked while historyd answers")
}

func TestHistoryGRPC_PoWSubmissionsUseNodeWhenUnset(t *testing.T) {
	nodeTx := &fakeTx{hash: "NODE"}
	histTx := &fakeTx{hash: "HIST"}
	node := startTxNode(t, nodeTx, true)
	_ = startTxNode(t, histTx, false)

	t.Setenv(wallet.HistoryEnv, "")
	c, err := newChainClient(node)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	addr := sdk.AccAddress("minerwatch_node_____").String()
	subs, err := c.PoWSubmissions(context.Background(), addr, submissionsPerPoll)
	require.NoError(t, err)
	require.NotEmpty(t, subs)
	require.Equal(t, "NODE", subs[0].Hash)

	require.NotEmpty(t, nodeTx.snapshot())
	for _, q := range nodeTx.snapshot() {
		require.True(t, strings.Contains(q, "tx.height>="), "unset: the node gets bounded slabs, got %q", q)
	}
	require.Empty(t, histTx.snapshot())
}

func TestHistoryGRPC_PoWSubmissionsFallBackWhenHistorydDown(t *testing.T) {
	nodeTx := &fakeTx{hash: "NODE"}
	histTx := &fakeTx{fail: grpcstatus.Error(codes.Unavailable, "history has 1 unrepaired gap(s)")}
	node := startTxNode(t, nodeTx, true)
	hist := startTxNode(t, histTx, false)

	t.Setenv(wallet.HistoryEnv, hist)
	c, err := newChainClient(node)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	addr := sdk.AccAddress("minerwatch_fall_____").String()
	subs, err := c.PoWSubmissions(context.Background(), addr, submissionsPerPoll)
	require.NoError(t, err)
	require.NotEmpty(t, subs)
	require.Equal(t, "NODE", subs[0].Hash)
	require.NotEmpty(t, histTx.snapshot())
	require.NotEmpty(t, nodeTx.snapshot())
}
