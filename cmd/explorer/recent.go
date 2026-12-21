package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	cometrpchttp "github.com/cometbft/cometbft/rpc/client/http"
	cmttypes "github.com/cometbft/cometbft/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	gogoproto "github.com/cosmos/gogoproto/proto"

	"github.com/whoyoujoshin/aether/wallet"
)

// The overview's "recent transactions" used to be a tx search for
// "tx.height>0". CometBFT 0.38's tx_search loads the full result of every
// transaction that matches, sorts them, and only then takes the page, so
// each request read the chain's whole transaction history -- every 6 s
// from every open overview. That stalled the public node on 2026-12-20
// (and likely Tokyo main on 2026-12-19). Now the explorer reads the newest
// blocks, walking back from the tip, and keeps each block's transactions
// (a committed block never changes), so a refresh reads only new blocks.
// One answer is shared by every viewer for recentTTL.
const (
	recentMaxLimit  = 100 // most transactions one request may ask for
	recentMaxBlocks = 400 // most blocks one refresh walks back
	recentTTL       = 5 * time.Second
	recentKeep      = 2000 // blocks whose transactions are kept
)

// recentSource reads blocks for the recent-transactions list.
type recentSource interface {
	tip(ctx context.Context) (int64, error)
	// txsAt is block h's transactions in block order.
	txsAt(ctx context.Context, h int64) ([]wallet.RecentTransaction, error)
}

type recentReader struct {
	mu     sync.Mutex // one refresh at a time; the others wait for its answer
	at     time.Time
	answer []wallet.RecentTransaction // newest first, up to recentMaxLimit
	blocks map[int64][]wallet.RecentTransaction
}

var recentTxs = &recentReader{}

// recent is up to limit of the newest transactions, newest first.
func (r *recentReader) recent(ctx context.Context, src recentSource, limit int) ([]wallet.RecentTransaction, error) {
	if limit <= 0 || limit > recentMaxLimit {
		limit = recentMaxLimit
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.answer == nil || time.Since(r.at) >= recentTTL {
		ans, err := r.refresh(ctx, src)
		if err != nil {
			return nil, err
		}
		r.answer, r.at = ans, time.Now()
	}
	if len(r.answer) < limit {
		limit = len(r.answer)
	}
	return append([]wallet.RecentTransaction(nil), r.answer[:limit]...), nil
}

func (r *recentReader) refresh(ctx context.Context, src recentSource) ([]wallet.RecentTransaction, error) {
	tip, err := src.tip(ctx)
	if err != nil {
		return nil, err
	}
	if r.blocks == nil {
		r.blocks = map[int64][]wallet.RecentTransaction{}
	}
	out := make([]wallet.RecentTransaction, 0, recentMaxLimit)
	for h := tip; h >= 1 && h > tip-recentMaxBlocks && len(out) < recentMaxLimit; h-- {
		txs, ok := r.blocks[h]
		if !ok {
			if txs, err = src.txsAt(ctx, h); err != nil {
				return nil, err
			}
			r.blocks[h] = txs
		}
		for i := len(txs) - 1; i >= 0 && len(out) < recentMaxLimit; i-- {
			out = append(out, txs[i])
		}
	}
	for h := range r.blocks {
		if h <= tip-recentKeep {
			delete(r.blocks, h)
		}
	}
	return out, nil
}

// rpcRecentSource reads blocks over the node's CometBFT RPC.
type rpcRecentSource struct {
	rpc      *cometrpchttp.HTTP
	endpoint string
}

func (s rpcRecentSource) tip(ctx context.Context) (int64, error) {
	st, err := s.rpc.Status(ctx)
	if err != nil {
		return 0, err
	}
	return st.SyncInfo.LatestBlockHeight, nil
}

func (s rpcRecentSource) txsAt(ctx context.Context, h int64) ([]wallet.RecentTransaction, error) {
	b, err := s.rpc.Block(ctx, &h)
	if err != nil {
		return nil, err
	}
	if len(b.Block.Txs) == 0 {
		return []wallet.RecentTransaction{}, nil
	}
	res, err := cachedBlockResults(ctx, s.rpc, s.endpoint, h)
	if err != nil {
		return nil, err
	}
	return recentFromBlock(b.Block, res.TxsResults), nil
}

// codeHolder is what recentFromBlock reads from a transaction's result.
type codeHolder interface{ GetCode() uint32 }

func recentFromBlock[R codeHolder](b *cmttypes.Block, results []R) []wallet.RecentTransaction {
	ts := b.Time.UTC().Format(time.RFC3339)
	out := make([]wallet.RecentTransaction, 0, len(b.Txs))
	for i, tx := range b.Txs {
		t := wallet.RecentTransaction{
			Hash:      fmt.Sprintf("%X", tx.Hash()),
			Height:    b.Height,
			MsgType:   firstMsgType(tx),
			Timestamp: ts,
		}
		if i < len(results) {
			t.Code = results[i].GetCode()
		}
		out = append(out, t)
	}
	return out
}

// firstMsgType is the short name of a transaction's first message
// ("MsgSubmitPoW"), or "" if its bytes don't decode.
func firstMsgType(tx []byte) string {
	var raw txtypes.TxRaw
	if gogoproto.Unmarshal(tx, &raw) != nil {
		return ""
	}
	var body txtypes.TxBody
	if gogoproto.Unmarshal(raw.BodyBytes, &body) != nil || len(body.Messages) == 0 || body.Messages[0] == nil {
		return ""
	}
	url := body.Messages[0].TypeUrl
	if i := strings.LastIndex(url, "."); i >= 0 && i < len(url)-1 {
		return url[i+1:]
	}
	return url
}
