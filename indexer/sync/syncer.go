package sync

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/indexer/store"
)

// Event is one live notification after a height is committed.
type Event struct {
	Type      string    `json:"type"`
	Height    int64     `json:"height"`
	TxHash    string    `json:"tx_hash,omitempty"`
	Timestamp time.Time `json:"timestamp"`
	Payload   any       `json:"payload,omitempty"`
}

// Listener receives events after each committed height.
type Listener func(Event)

// Syncer walks the chain from the stored cursor, one height at a time.
type Syncer struct {
	Store       store.Store
	Chain       Chain
	ChainID     string
	StartHeight int64
	Batch       int
	Poll        time.Duration
	MinBackoff  time.Duration
	MaxBackoff  time.Duration
	Listen      Listener

	mu      sync.Mutex
	tip     NodeStatus
	lastErr error
}

// New returns a Syncer with production defaults.
func New(st store.Store, chain Chain, chainID string) *Syncer {
	return &Syncer{
		Store: st, Chain: chain, ChainID: chainID,
		StartHeight: 1, Batch: 50,
		Poll: 2 * time.Second, MinBackoff: 200 * time.Millisecond, MaxBackoff: 30 * time.Second,
	}
}

// Tip is the last node status the syncer observed.
func (s *Syncer) Tip() NodeStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tip
}

// LastError is the last cycle error, or nil.
func (s *Syncer) LastError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

// Run polls until ctx is cancelled. RPC errors back off exponentially.
func (s *Syncer) Run(ctx context.Context) {
	backoff := s.MinBackoff
	if backoff <= 0 {
		backoff = 200 * time.Millisecond
	}
	max := s.MaxBackoff
	if max <= 0 {
		max = 30 * time.Second
	}
	for {
		err := s.Cycle(ctx)
		s.mu.Lock()
		s.lastErr = err
		s.mu.Unlock()
		wait := s.Poll
		if wait <= 0 {
			wait = 2 * time.Second
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("indexer: %v", err)
			wait = backoff
			backoff *= 2
			if backoff > max {
				backoff = max
			}
		} else {
			backoff = s.MinBackoff
			if backoff <= 0 {
				backoff = 200 * time.Millisecond
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Cycle indexes up to Batch new heights, or returns when caught up.
func (s *Syncer) Cycle(ctx context.Context) error {
	st, err := s.Chain.Status(ctx)
	if err != nil {
		return fmt.Errorf("node status: %w", err)
	}
	s.mu.Lock()
	s.tip = st
	s.mu.Unlock()
	if s.ChainID != "" && st.ChainID != s.ChainID {
		return fmt.Errorf("node serves %q, not %q", st.ChainID, s.ChainID)
	}
	cur, err := s.Store.SyncState(ctx)
	if err != nil {
		return err
	}
	if cur.ChainID != "" && s.ChainID != "" && cur.ChainID != s.ChainID {
		return fmt.Errorf("database holds chain %q, want %q", cur.ChainID, s.ChainID)
	}

	next := cur.Height + 1
	if cur.Height == 0 {
		next = s.StartHeight
		if next < 1 {
			next = 1
		}
	}
	if next > st.Height {
		return nil
	}
	batch := s.Batch
	if batch <= 0 {
		batch = 50
	}
	end := next + int64(batch) - 1
	if end > st.Height {
		end = st.Height
	}
	chainID := s.ChainID
	if chainID == "" {
		chainID = st.ChainID
	}
	for h := next; h <= end; h++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.indexHeight(ctx, chainID, h); err != nil {
			return err
		}
	}
	return nil
}

func (s *Syncer) indexHeight(ctx context.Context, chainID string, height int64) error {
	block, err := s.Chain.Block(ctx, height)
	if err != nil {
		return fmt.Errorf("block %d: %w", height, err)
	}
	res, err := s.Chain.BlockResults(ctx, height)
	if err != nil {
		return fmt.Errorf("block_results %d: %w", height, err)
	}
	indexed, err := Extract(ctx, s.Store, chainID, block, res)
	if err != nil {
		return fmt.Errorf("extract %d: %w", height, err)
	}
	if err := s.Store.ApplyBlock(ctx, indexed); err != nil {
		return fmt.Errorf("store %d: %w", height, err)
	}
	s.emit(indexed)
	return nil
}

func (s *Syncer) emit(b store.IndexedBlock) {
	if s.Listen == nil {
		return
	}
	ts := b.Block.Time
	s.Listen(Event{Type: "block", Height: b.Block.Height, Timestamp: ts, Payload: b.Block})
	for _, p := range b.Payments {
		s.Listen(Event{Type: "payment", Height: p.Height, TxHash: p.TxHash, Timestamp: p.Timestamp, Payload: p})
	}
	for _, e := range b.Escrows {
		s.Listen(Event{Type: "escrow", Height: e.Height, TxHash: e.TxHash, Timestamp: e.Timestamp, Payload: e})
	}
	for _, bond := range b.Bonds {
		s.Listen(Event{Type: "bond", Height: bond.UpdatedHeight, Timestamp: ts, Payload: bond})
	}
	for _, d := range b.Directory {
		s.Listen(Event{Type: "directory", Height: d.Height, TxHash: d.TxHash, Timestamp: d.Timestamp, Payload: d})
	}
}
