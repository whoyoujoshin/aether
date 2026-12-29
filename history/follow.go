package history

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	abci "github.com/cometbft/cometbft/abci/types"
	rpchttp "github.com/cometbft/cometbft/rpc/client/http"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/gogoproto/proto"
)

// Chain is what the follower reads from the local node.
type Chain interface {
	Status(ctx context.Context) (NodeStatus, error)
	// Blocks returns header time and transaction count for lo..hi (at most
	// 20 heights, CometBFT's blockchain_info page).
	Blocks(ctx context.Context, lo, hi int64) ([]BlockInfo, error)
	BlockTime(ctx context.Context, height int64) (time.Time, error)
	// BlockAndResults returns what the sink would have been given for height.
	BlockAndResults(ctx context.Context, height int64) (*cmttypes.Block, *coretypes.ResultBlockResults, error)
}

// NodeStatus is the local node's view of the chain.
type NodeStatus struct {
	ChainID    string
	Height     int64
	Time       time.Time
	CatchingUp bool
}

// Sink is the part of CometBFT's psql event sink used to repair gaps
// (*psql.EventSink): it writes rows exactly as the node does, and skips rows
// it already has.
type Sink interface {
	IndexBlockEvents(cmttypes.EventDataNewBlockEvents) error
	IndexTxEvents([]*abci.TxResult) error
}

// Follower checks every block the sink wrote against the chain (block row
// present, one tx_results row per transaction), records header times, and
// repairs gaps from the local node.
type Follower struct {
	Store *Store
	Chain Chain
	Sink  Sink
	// ChainID the node must serve.
	ChainID string
	// Settle: heights this close to the tip aren't checked yet (the sink may
	// still be writing them).
	Settle int64
	// Batch: at most this many heights checked a cycle.
	Batch int64
	// MaxLag: Ready fails when the checked height is further than this behind
	// the node's tip.
	MaxLag int64
	// MaxAge: Ready fails when the node's newest block is older than this
	// (the node stalled, or is still catching up).
	MaxAge time.Duration
	// Notify, if set, is told when serving stops or resumes, and why.
	Notify func(string)

	mu       sync.Mutex
	status   NodeStatus
	checked  int64
	gaps     int
	lastErr  error
	notReady string // last reason Ready failed, for Notify transitions
	started  bool
}

// NewFollower uses the defaults: settle 2, batch 2,000, lag 30 blocks, age 2 min.
func NewFollower(store *Store, chain Chain, sink Sink, chainID string) *Follower {
	return &Follower{Store: store, Chain: chain, Sink: sink, ChainID: chainID,
		Settle: 2, Batch: 2000, MaxLag: 30, MaxAge: 2 * time.Minute}
}

// Run checks and repairs every interval until ctx ends.
func (f *Follower) Run(ctx context.Context, interval time.Duration) {
	lastLogged := ""
	for {
		err := f.Cycle(ctx)
		if err != nil && ctx.Err() == nil {
			f.mu.Lock()
			f.lastErr = err
			f.mu.Unlock()
			if msg := err.Error(); msg != lastLogged {
				log.Printf("historyd: %v", err)
				lastLogged = msg
			}
		} else if err == nil {
			lastLogged = ""
		}
		f.transition()
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

// Cycle does one round: status, check up to Batch new heights, repair up to
// ten gaps.
func (f *Follower) Cycle(ctx context.Context) error {
	st, err := f.Chain.Status(ctx)
	if err != nil {
		return fmt.Errorf("node status: %w", err)
	}
	if st.ChainID != f.ChainID {
		return fmt.Errorf("node serves %q, not %q", st.ChainID, f.ChainID)
	}
	checked, err := f.Store.CheckedThrough(ctx)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.status, f.checked, f.lastErr, f.started = st, checked, nil, true
	f.mu.Unlock()

	hi := st.Height - f.Settle
	from := checked + 1
	for done := int64(0); from <= hi && done < f.Batch; {
		to := from + 19
		if to > hi {
			to = hi
		}
		if err := f.check(ctx, from, to); err != nil {
			return err
		}
		done += to - from + 1
		from = to + 1
		f.mu.Lock()
		f.checked = to
		f.mu.Unlock()
	}

	var gaps []int64
	if f.Sink != nil { // nil: check only (historyd check)
		if gaps, err = f.Store.Gaps(ctx, 10); err != nil {
			return err
		}
	}
	var repairErr error
	for _, h := range gaps {
		if err := f.Repair(ctx, h); err != nil {
			repairErr = errors.Join(repairErr, fmt.Errorf("repair %d: %w", h, err))
		}
	}
	n, err := f.Store.GapCount(ctx)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.gaps = n
	f.mu.Unlock()
	return repairErr
}

func (f *Follower) check(ctx context.Context, lo, hi int64) error {
	blocks, err := f.Chain.Blocks(ctx, lo, hi)
	if err != nil {
		return fmt.Errorf("blocks %d-%d: %w", lo, hi, err)
	}
	if int64(len(blocks)) != hi-lo+1 {
		return fmt.Errorf("blocks %d-%d: node returned %d", lo, hi, len(blocks))
	}
	counts, err := f.Store.IndexedCounts(ctx, lo, hi)
	if err != nil {
		return err
	}
	for _, b := range blocks {
		n, ok := counts[b.Height]
		switch {
		case !ok:
			err = f.Store.AddGap(ctx, b.Height, "block not indexed")
		case n < b.NumTxs:
			err = f.Store.AddGap(ctx, b.Height, fmt.Sprintf("%d of %d transactions indexed", n, b.NumTxs))
		default:
			continue
		}
		if err != nil {
			return err
		}
		// Not ready from this moment, before the checked height moves past
		// the gap; the cycle's end sets the true count.
		f.mu.Lock()
		f.gaps++
		f.mu.Unlock()
	}
	return f.Store.PutBlocks(ctx, blocks)
}

// Repair re-indexes one height from the local node through the sink, then
// clears the gap if the counts match.
func (f *Follower) Repair(ctx context.Context, height int64) error {
	block, res, err := f.Chain.BlockAndResults(ctx, height)
	if err != nil {
		return err
	}
	if len(res.TxsResults) != len(block.Txs) {
		return fmt.Errorf("node has %d results for %d transactions (discard_abci_responses on?)", len(res.TxsResults), len(block.Txs))
	}
	// PostgreSQL stores neither a NUL byte nor broken UTF-8, and the chain
	// checks neither in the strings it puts in events (escrow terms, IBC
	// memos), so the node's own sink loses such a transaction and the rest of
	// its block. Here those bytes are replaced in the searchable rows only;
	// the stored result is then put back exactly as the chain has it.
	blockEvents, _ := storableEvents(res.FinalizeBlockEvents)
	if err := f.Sink.IndexBlockEvents(cmttypes.EventDataNewBlockEvents{
		Height: height, Events: blockEvents, NumTxs: int64(len(block.Txs)),
	}); err != nil {
		return fmt.Errorf("block row: %w", err)
	}
	txrs := make([]*abci.TxResult, len(block.Txs))
	var restore []*abci.TxResult
	for i, tx := range block.Txs {
		txrs[i] = &abci.TxResult{Height: height, Index: uint32(i), Tx: tx, Result: *res.TxsResults[i]}
		if evs, changed := storableEvents(txrs[i].Result.Events); changed {
			restore = append(restore, txrs[i])
			c := *txrs[i]
			c.Result.Events = evs
			txrs[i] = &c
		}
	}
	if err := f.Sink.IndexTxEvents(txrs); err != nil {
		return fmt.Errorf("tx rows: %w", err)
	}
	for _, txr := range restore {
		bz, err := proto.Marshal(txr)
		if err != nil {
			return err
		}
		if err := f.Store.PutTxResult(ctx, height, txr.Index, bz); err != nil {
			return fmt.Errorf("tx result %d: %w", txr.Index, err)
		}
	}
	counts, err := f.Store.IndexedCounts(ctx, height, height)
	if err != nil {
		return err
	}
	if n, ok := counts[height]; !ok || n < len(block.Txs) {
		return fmt.Errorf("still %d of %d after repair", n, len(block.Txs))
	}
	return f.Store.ClearGap(ctx, height)
}

// storable returns s as PostgreSQL can store it: NUL bytes and broken UTF-8
// replaced by U+FFFD.
func storable(s string) (string, bool) {
	if utf8.ValidString(s) && strings.IndexByte(s, 0) < 0 {
		return s, false
	}
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD"), true
}

// storableEvents copies events with every type, key and value storable, and
// reports whether anything changed.
func storableEvents(events []abci.Event) ([]abci.Event, bool) {
	changed := false
	for _, e := range events {
		if _, c := storable(e.Type); c {
			changed = true
		}
		for _, a := range e.Attributes {
			_, ck := storable(a.Key)
			_, cv := storable(a.Value)
			changed = changed || ck || cv
		}
	}
	if !changed {
		return events, false
	}
	out := make([]abci.Event, len(events))
	for i, e := range events {
		out[i].Type, _ = storable(e.Type)
		out[i].Attributes = make([]abci.EventAttribute, len(e.Attributes))
		for j, a := range e.Attributes {
			out[i].Attributes[j] = a
			out[i].Attributes[j].Key, _ = storable(a.Key)
			out[i].Attributes[j].Value, _ = storable(a.Value)
		}
	}
	return out, true
}

// Checked is the highest height checked against the chain (Server.Through).
func (f *Follower) Checked() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checked
}

// Ready reports why searches shouldn't be served now, or nil.
func (f *Follower) Ready() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.readyLocked()
}

func (f *Follower) readyLocked() error {
	switch {
	case !f.started:
		if f.lastErr != nil {
			return fmt.Errorf("history not started: %v", f.lastErr)
		}
		return errors.New("history not started")
	case f.status.CatchingUp:
		return fmt.Errorf("history node is catching up (at %d)", f.status.Height)
	case f.MaxAge > 0 && time.Since(f.status.Time) > f.MaxAge:
		return fmt.Errorf("history node's newest block (%d) is %s old", f.status.Height, time.Since(f.status.Time).Round(time.Second))
	case f.gaps > 0:
		return fmt.Errorf("history has %d unrepaired gap(s)", f.gaps)
	case f.status.Height-f.checked > f.MaxLag+f.Settle:
		return fmt.Errorf("history checked through %d, node at %d", f.checked, f.status.Height)
	}
	return nil
}

// Health is the follower's state for /healthz.
type Health struct {
	OK             bool   `json:"ok"`
	Reason         string `json:"reason,omitempty"`
	ChainID        string `json:"chain_id"`
	Tip            int64  `json:"tip"`
	TipTime        string `json:"tip_time,omitempty"`
	CatchingUp     bool   `json:"catching_up"`
	CheckedThrough int64  `json:"checked_through"`
	Gaps           int    `json:"gaps"`
	LastError      string `json:"last_error,omitempty"`
}

// Health reports the follower's state.
func (f *Follower) Health() Health {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := Health{ChainID: f.ChainID, Tip: f.status.Height, CatchingUp: f.status.CatchingUp,
		CheckedThrough: f.checked, Gaps: f.gaps}
	if !f.status.Time.IsZero() {
		h.TipTime = f.status.Time.UTC().Format(time.RFC3339)
	}
	if err := f.readyLocked(); err != nil {
		h.Reason = err.Error()
	} else {
		h.OK = true
	}
	if f.lastErr != nil {
		h.LastError = f.lastErr.Error()
	}
	return h
}

// transition tells Notify when serving stops or resumes.
func (f *Follower) transition() {
	f.mu.Lock()
	reason := ""
	if err := f.readyLocked(); err != nil {
		reason = err.Error()
	}
	prev := f.notReady
	f.notReady = reason
	notify := f.Notify
	f.mu.Unlock()
	if notify == nil || (reason == "") == (prev == "") {
		return
	}
	if reason != "" {
		notify("historyd stopped serving searches: " + reason)
	} else {
		notify("historyd is serving searches again")
	}
}

// RPCChain reads a CometBFT node over RPC.
type RPCChain struct{ C *rpchttp.HTTP }

// NewRPCChain connects to a node's RPC, e.g. "http://127.0.0.1:26657".
func NewRPCChain(addr string) (*RPCChain, error) {
	c, err := rpchttp.New(addr, "/websocket")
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
	return NodeStatus{ChainID: st.NodeInfo.Network, Height: st.SyncInfo.LatestBlockHeight,
		Time: st.SyncInfo.LatestBlockTime, CatchingUp: st.SyncInfo.CatchingUp}, nil
}

func (r *RPCChain) Blocks(ctx context.Context, lo, hi int64) ([]BlockInfo, error) {
	res, err := r.C.BlockchainInfo(ctx, lo, hi)
	if err != nil {
		return nil, err
	}
	out := make([]BlockInfo, 0, len(res.BlockMetas))
	for i := len(res.BlockMetas) - 1; i >= 0; i-- { // newest first from the node
		m := res.BlockMetas[i]
		out = append(out, BlockInfo{Height: m.Header.Height, Time: m.Header.Time, NumTxs: m.NumTxs})
	}
	return out, nil
}

func (r *RPCChain) BlockTime(ctx context.Context, height int64) (time.Time, error) {
	h, err := r.C.Header(ctx, &height)
	if err != nil {
		return time.Time{}, err
	}
	return h.Header.Time, nil
}

func (r *RPCChain) BlockAndResults(ctx context.Context, height int64) (*cmttypes.Block, *coretypes.ResultBlockResults, error) {
	b, err := r.C.Block(ctx, &height)
	if err != nil {
		return nil, nil, err
	}
	res, err := r.C.BlockResults(ctx, &height)
	if err != nil {
		return nil, nil, err
	}
	return b.Block, res, nil
}
