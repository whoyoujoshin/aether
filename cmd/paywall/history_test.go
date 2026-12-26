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

// The address paywall looks a payment up by hash (GetTx) on --grpc.
// Wide searches, if a later change adds them, follow AETHER_HISTORY_GRPC
// through newChainClient the same way agentservices does.

type fakeTx struct {
	txtypes.UnimplementedServiceServer
	mu      sync.Mutex
	queries []string
	gets    []string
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

func (f *fakeTx) GetTx(_ context.Context, in *txtypes.GetTxRequest) (*txtypes.GetTxResponse, error) {
	f.mu.Lock()
	f.gets = append(f.gets, in.Hash)
	hash := f.hash
	f.mu.Unlock()
	if hash == "" {
		hash = in.Hash
	}
	return &txtypes.GetTxResponse{
		Tx:         &txtypes.Tx{Body: &txtypes.TxBody{}},
		TxResponse: &sdk.TxResponse{TxHash: hash, Height: 1000},
	}, nil
}

func (f *fakeTx) snapshotQueries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.queries...)
}

func (f *fakeTx) snapshotGets() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.gets...)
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

func TestHistoryGRPC_PaymentLookupStaysOnNodeWhenSet(t *testing.T) {
	nodeTx := &fakeTx{hash: "NODETX"}
	histTx := &fakeTx{hash: "HISTTX"}
	node := startTxNode(t, nodeTx, true)
	hist := startTxNode(t, histTx, false)

	t.Setenv(wallet.HistoryEnv, hist)
	c, err := newChainClient(node)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	detail, err := c.GetTransactionByHash("ABCD")
	require.NoError(t, err)
	require.Equal(t, "NODETX", detail.Hash)
	require.Equal(t, []string{"ABCD"}, nodeTx.snapshotGets(), "GetTx stays on the node")
	require.Empty(t, histTx.snapshotGets(), "historyd is not asked for a payment lookup")
}

func TestHistoryGRPC_PaymentLookupUsesNodeWhenUnset(t *testing.T) {
	nodeTx := &fakeTx{hash: "NODETX"}
	histTx := &fakeTx{hash: "HISTTX"}
	node := startTxNode(t, nodeTx, true)
	_ = startTxNode(t, histTx, false)

	t.Setenv(wallet.HistoryEnv, "")
	c, err := newChainClient(node)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	detail, err := c.GetTransactionByHash("ABCD")
	require.NoError(t, err)
	require.Equal(t, "NODETX", detail.Hash)
	require.Equal(t, []string{"ABCD"}, nodeTx.snapshotGets())
	require.Empty(t, histTx.snapshotGets())
}

func TestHistoryGRPC_WideSearchUsesHistorydWhenSet(t *testing.T) {
	nodeTx := &fakeTx{hash: "NODE"}
	histTx := &fakeTx{hash: "HIST"}
	node := startTxNode(t, nodeTx, true)
	hist := startTxNode(t, histTx, false)

	t.Setenv(wallet.HistoryEnv, hist)
	c, err := newChainClient(node)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	addr := sdk.AccAddress("paywall_address_hist").String()
	txs, err := c.GetTransactionHistory(addr, 10)
	require.NoError(t, err)
	require.NotEmpty(t, txs)
	require.Equal(t, "HIST", txs[0].Hash)
	require.NotEmpty(t, histTx.snapshotQueries())
	for _, q := range histTx.snapshotQueries() {
		require.NotContains(t, q, "tx.height>=")
	}
	require.Empty(t, nodeTx.snapshotQueries())
}

func TestHistoryGRPC_WideSearchUsesNodeWhenUnset(t *testing.T) {
	nodeTx := &fakeTx{hash: "NODE"}
	histTx := &fakeTx{hash: "HIST"}
	node := startTxNode(t, nodeTx, true)
	_ = startTxNode(t, histTx, false)

	t.Setenv(wallet.HistoryEnv, "")
	c, err := newChainClient(node)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	addr := sdk.AccAddress("paywall_address_node").String()
	txs, err := c.GetTransactionHistory(addr, 10)
	require.NoError(t, err)
	require.NotEmpty(t, txs)
	require.Equal(t, "NODE", txs[0].Hash)
	require.NotEmpty(t, nodeTx.snapshotQueries())
	for _, q := range nodeTx.snapshotQueries() {
		require.True(t, strings.Contains(q, "tx.height>="), "unset: the node gets bounded slabs, got %q", q)
	}
	require.Empty(t, histTx.snapshotQueries())
}

func TestHistoryGRPC_WideSearchFallsBackWhenHistorydDown(t *testing.T) {
	nodeTx := &fakeTx{hash: "NODE"}
	histTx := &fakeTx{fail: status.Error(codes.Unavailable, "history has 1 unrepaired gap(s)")}
	node := startTxNode(t, nodeTx, true)
	hist := startTxNode(t, histTx, false)

	t.Setenv(wallet.HistoryEnv, hist)
	c, err := newChainClient(node)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	addr := sdk.AccAddress("paywall_address_fall").String()
	txs, err := c.GetTransactionHistory(addr, 10)
	require.NoError(t, err)
	require.NotEmpty(t, txs)
	require.Equal(t, "NODE", txs[0].Hash)
}
