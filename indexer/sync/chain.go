package sync

import (
	"context"
	"fmt"
	"net/http"
	"time"

	rpchttp "github.com/cometbft/cometbft/rpc/client/http"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
)

// Chain is the sequential block source. Implementations must not call
// tx_search: sentry and archive nodes stall when that loads every match.
type Chain interface {
	Status(ctx context.Context) (NodeStatus, error)
	Block(ctx context.Context, height int64) (*cmttypes.Block, error)
	BlockResults(ctx context.Context, height int64) (*coretypes.ResultBlockResults, error)
}

// NodeStatus is the node's view of the chain tip.
type NodeStatus struct {
	ChainID    string
	Height     int64
	Time       time.Time
	CatchingUp bool
}

// RPCChain reads /status, /block and /block_results over CometBFT RPC.
type RPCChain struct {
	C *rpchttp.HTTP
}

// NewRPCChain connects to a node's RPC, e.g. "http://127.0.0.1:26657".
func NewRPCChain(addr string) (*RPCChain, error) {
	client := &http.Client{Timeout: 20 * time.Second}
	c, err := rpchttp.NewWithClient(addr, "/websocket", client)
	if err != nil {
		return nil, err
	}
	return &RPCChain{C: c}, nil
}

func (r *RPCChain) Status(ctx context.Context) (NodeStatus, error) {
	st, err := r.C.Status(ctx)
	if err != nil {
		return NodeStatus{}, err
	}
	return NodeStatus{
		ChainID:    st.NodeInfo.Network,
		Height:     st.SyncInfo.LatestBlockHeight,
		Time:       st.SyncInfo.LatestBlockTime,
		CatchingUp: st.SyncInfo.CatchingUp,
	}, nil
}

func (r *RPCChain) Block(ctx context.Context, height int64) (*cmttypes.Block, error) {
	b, err := r.C.Block(ctx, &height)
	if err != nil {
		return nil, err
	}
	if b == nil || b.Block == nil {
		return nil, fmt.Errorf("empty block at %d", height)
	}
	return b.Block, nil
}

func (r *RPCChain) BlockResults(ctx context.Context, height int64) (*coretypes.ResultBlockResults, error) {
	return r.C.BlockResults(ctx, &height)
}
