package wallet

import (
	"context"
	"fmt"
	"sort"

	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
)

// MsgSubmitPoWTypeURL is the message a miner's PoW submission carries.
const MsgSubmitPoWTypeURL = "/aether.pow.v1.MsgSubmitPoW"

// PoWSubmission is one of an address's own MsgSubmitPoW transactions
// that made it into a block. Code is 0 when it was accepted; otherwise
// it failed in the block (stale block hash, too little work, ...) and
// RawLog says why.
type PoWSubmission struct {
	Hash      string `json:"txHash"`
	Height    int64  `json:"height"`
	Code      uint32 `json:"code"`
	Codespace string `json:"codespace,omitempty"`
	RawLog    string `json:"rawLog,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
}

// PoWSubmissions returns address's most recent PoW submissions, newest
// first, failed ones included. A failed transaction keeps only the
// events its fees were charged under, so they're found by fee payer
// (tx.fee_payer, emitted even for a zero fee) rather than by
// message.sender, which only a successful one records.
func (c *Client) PoWSubmissions(ctx context.Context, address string, limit uint64) ([]PoWSubmission, error) {
	tip, err := c.GetLatestHeight()
	if err != nil {
		return nil, fmt.Errorf("pow submissions of %s: latest height: %w", address, err)
	}
	return powSubmissions(ctx, txtypes.NewServiceClient(c.conn), tip, address, limit)
}

// powSubmissions reads height slabs back from tip (RecentTxs): a miner
// submitting every minute has tens of thousands of transactions, and an
// unbounded search loads them all.
func powSubmissions(ctx context.Context, s txSearcher, tip int64, address string, limit uint64) ([]PoWSubmission, error) {
	resps, txs, err := RecentTxs(ctx, s, fmt.Sprintf("tx.fee_payer='%s'", address), tip, int(limit))
	if err != nil {
		return nil, fmt.Errorf("pow submissions of %s: %w", address, err)
	}
	var out []PoWSubmission
	for i, r := range resps {
		if !carriesMsg(txs, i, MsgSubmitPoWTypeURL) {
			continue
		}
		out = append(out, PoWSubmission{
			Hash:      r.TxHash,
			Height:    r.Height,
			Code:      r.Code,
			Codespace: r.Codespace,
			RawLog:    r.RawLog,
			Timestamp: r.Timestamp,
		})
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Height > out[b].Height })
	return out, nil
}

func carriesMsg(txs []*txtypes.Tx, i int, typeURL string) bool {
	if i >= len(txs) || txs[i] == nil || txs[i].Body == nil {
		return false
	}
	for _, m := range txs[i].Body.Messages {
		if m.TypeUrl == typeURL {
			return true
		}
	}
	return false
}
