package main

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/cosmos/cosmos-sdk/client/grpc/cmtservice"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/wallet"
)

// fakeTx records GetTxsEvent queries. Historyd answers newest-first with
// no height slabs; a kv node gets WalkRecent's bounded slabs.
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
		Txs:         []*txtypes.Tx{{Body: &txtypes.TxBody{}}},
		Total:       1,
	}, nil
}

func (f *fakeTx) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.queries...)
}

type fakeCmt struct {
	cmtservice.UnimplementedServiceServer
	height int64
}

func (f fakeCmt) GetLatestBlock(context.Context, *cmtservice.GetLatestBlockRequest) (*cmtservice.GetLatestBlockResponse, error) {
	return &cmtservice.GetLatestBlockResponse{
		SdkBlock: &cmtservice.Block{Header: cmtservice.Header{Height: f.height, ChainID: "aether-1"}},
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
		cmtservice.RegisterServiceServer(srv, &fakeCmt{height: 1000})
	}
	go srv.Serve(lis) //nolint:errcheck // stopped in Cleanup
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func TestHistoryGRPC_AddressHistoryUsesHistorydWhenSet(t *testing.T) {
	nodeTx := &fakeTx{hash: "NODE"}
	histTx := &fakeTx{hash: "HIST"}
	node := startTxNode(t, nodeTx, true)
	hist := startTxNode(t, histTx, false)

	t.Setenv(wallet.HistoryEnv, hist)
	c, err := newChainClient(node)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	addr := sdk.AccAddress("address_report_hist_").String()
	txs, err := c.GetTransactionHistory(addr, 10)
	require.NoError(t, err)
	require.NotEmpty(t, txs)
	require.Equal(t, "HIST", txs[0].Hash)

	require.NotEmpty(t, histTx.snapshot(), "historyd answers the wide search")
	for _, q := range histTx.snapshot() {
		require.NotContains(t, q, "tx.height>=", "historyd gets one unbounded newest-first search")
	}
	require.Empty(t, nodeTx.snapshot(), "the node is not asked while historyd answers")
}

func TestHistoryGRPC_AddressHistoryUsesNodeWhenUnset(t *testing.T) {
	nodeTx := &fakeTx{hash: "NODE"}
	histTx := &fakeTx{hash: "HIST"}
	node := startTxNode(t, nodeTx, true)
	_ = startTxNode(t, histTx, false)

	t.Setenv(wallet.HistoryEnv, "")
	c, err := newChainClient(node)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	addr := sdk.AccAddress("address_report_node_").String()
	txs, err := c.GetTransactionHistory(addr, 10)
	require.NoError(t, err)
	require.NotEmpty(t, txs)
	require.Equal(t, "NODE", txs[0].Hash)

	require.NotEmpty(t, nodeTx.snapshot())
	for _, q := range nodeTx.snapshot() {
		require.True(t, strings.Contains(q, "tx.height>="), "unset: the node gets bounded slabs, got %q", q)
	}
	require.Empty(t, histTx.snapshot(), "historyd is not dialled when the variable is empty")
}

func TestHistoryGRPC_AddressHistoryFallsBackWhenHistorydDown(t *testing.T) {
	nodeTx := &fakeTx{hash: "NODE"}
	histTx := &fakeTx{fail: status.Error(codes.Unavailable, "history has 1 unrepaired gap(s)")}
	node := startTxNode(t, nodeTx, true)
	hist := startTxNode(t, histTx, false)

	t.Setenv(wallet.HistoryEnv, hist)
	c, err := newChainClient(node)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	addr := sdk.AccAddress("address_report_fall_").String()
	txs, err := c.GetTransactionHistory(addr, 10)
	require.NoError(t, err)
	require.NotEmpty(t, txs)
	require.Equal(t, "NODE", txs[0].Hash)
	require.NotEmpty(t, histTx.snapshot())
	require.NotEmpty(t, nodeTx.snapshot(), "historyd down: the node's bounded search answers")
}
