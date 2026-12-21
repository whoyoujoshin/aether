package wallet

import (
	"context"
	"log"
	"os"
	"sync"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"google.golang.org/grpc"
)

// HistoryEnv names historyd's gRPC address (docs/HISTORY-INDEXER.md). When it
// is set, NewClient sends the wide searches (an address's history, job terms,
// bond takes, payments over a long window) there instead of to the node, and
// falls back to the node's bounded searches whenever historyd can't answer.
const HistoryEnv = "AETHER_HISTORY_GRPC"

// historyTimeout bounds one historyd call before the node is asked instead.
const historyTimeout = 10 * time.Second

// historyRecent: a scan starting this close to the tip stays on the node, which
// has the newest block first (the indexer node is a peer, a block or two
// behind), and a short range costs the node little.
const historyRecent = 1000

// UseHistory sends the wide searches to historyd at addr (see HistoryEnv).
func (c *Client) UseHistory(addr string) error {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(GRPCCredentials(addr)))
	if err != nil {
		return err
	}
	if c.history != nil {
		c.history.Close()
	}
	c.history = conn
	return nil
}

func (c *Client) useHistoryFromEnv() error {
	if addr := os.Getenv(HistoryEnv); addr != "" {
		return c.UseHistory(addr)
	}
	return nil
}

// historySearcher asks historyd first and the node when historyd errs.
type historySearcher struct {
	history txSearcher
	node    txSearcher
}

func (h historySearcher) GetTxsEvent(ctx context.Context, in *txtypes.GetTxsEventRequest, opts ...grpc.CallOption) (*txtypes.GetTxsEventResponse, error) {
	hctx, cancel := context.WithTimeout(ctx, historyTimeout)
	resp, err := h.history.GetTxsEvent(hctx, in, opts...)
	cancel()
	if err == nil {
		return resp, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	noteHistoryFallback(err)
	return h.node.GetTxsEvent(ctx, in, opts...)
}

var historyFallbackLog struct {
	sync.Mutex
	last time.Time
}

// noteHistoryFallback logs a fallback at most once a minute.
func noteHistoryFallback(err error) {
	historyFallbackLog.Lock()
	defer historyFallbackLog.Unlock()
	if time.Since(historyFallbackLog.last) < time.Minute {
		return
	}
	historyFallbackLog.last = time.Now()
	log.Printf("wallet: history search failed, using the node's bounded search: %v", err)
}

func (c *Client) nodeSearcher() txSearcher { return txtypes.NewServiceClient(c.conn) }

// wideSearcher is historyd (with the node behind it) when one is configured.
func (c *Client) wideSearcher() txSearcher {
	if c.history == nil {
		return c.nodeSearcher()
	}
	return historySearcher{history: txtypes.NewServiceClient(c.history), node: c.nodeSearcher()}
}

// searcherFrom picks historyd for a scan from sinceHeight unless the scan is
// recent (within historyRecent of the tip).
func (c *Client) searcherFrom(sinceHeight int64) txSearcher {
	if c.history == nil {
		return c.nodeSearcher()
	}
	if sinceHeight > 1 {
		if tip, err := c.GetLatestHeight(); err == nil && tip-sinceHeight <= historyRecent {
			return c.nodeSearcher()
		}
	}
	return c.wideSearcher()
}

// newestFromHistory asks historyd for the newest limit matches in one search
// (a page of at most 100 at a time), which the node can't do without loading
// every match. An empty query means every transaction.
func newestFromHistory(ctx context.Context, h txSearcher, query string, limit int) ([]*sdk.TxResponse, []*txtypes.Tx, error) {
	if query == "" {
		query = "tx.height>=1"
	}
	var resps []*sdk.TxResponse
	var txs []*txtypes.Tx
	// One page size throughout: the server pages by (page-1)*size.
	want := min(limit, 100)
	for page := uint64(1); len(resps) < limit; page++ {
		hctx, cancel := context.WithTimeout(ctx, historyTimeout)
		resp, err := h.GetTxsEvent(hctx, &txtypes.GetTxsEventRequest{
			Query: query, OrderBy: txtypes.OrderBy_ORDER_BY_DESC, Page: page, Limit: uint64(want),
		})
		cancel()
		if err != nil {
			return nil, nil, err
		}
		for i, r := range resp.TxResponses {
			if len(resps) == limit {
				break
			}
			resps = append(resps, r)
			var tx *txtypes.Tx
			if i < len(resp.Txs) {
				tx = resp.Txs[i]
			}
			txs = append(txs, tx)
		}
		if len(resp.TxResponses) < want {
			break
		}
	}
	return resps, txs, nil
}
