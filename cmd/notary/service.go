package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/notary"
	"github.com/whoyoujoshin/aether/wallet"
)

// chain is what the notary needs from aether-1 (walletChain in main.go;
// a fake in the tests).
type chain interface {
	Height(ctx context.Context) (int64, error)
	// Sign makes the anchoring transaction: 1 uaeth from the notary to
	// itself with memo, valid up to timeout.
	Sign(ctx context.Context, memo string, timeout uint64) (signedTx, error)
	// Broadcast sends it. err: it isn't known whether a node took it;
	// code != 0: the node refused it.
	Broadcast(ctx context.Context, tx signedTx) (code uint32, rawLog string, err error)
	// Tx looks a transaction up; wallet.ErrTransactionNotFound if it's in
	// no block.
	Tx(ctx context.Context, hash string) (*wallet.TransactionDetail, error)
	Address() string
	ChainID() string
}

type signedTx struct {
	Hash string
	raw  any
}

// timeoutBlocks is how long an anchoring transaction may take to land
// before the notary sends another (about 3 minutes at ~6 s blocks).
const timeoutBlocks = 30

// errFull is the notary holding as many unanchored hashes as it takes.
var errFull = errors.New("the notary is holding as many hashes as it takes; try again shortly")

type service struct {
	chain      chain
	store      store
	maxBatch   int
	maxPending int
	now        func() time.Time

	mu      sync.Mutex
	batches []*batch
	pending []entry
	// where each leaf is: in a batch (and its index) or pending.
	inBatch   map[notary.Hash]leafAt
	isPending map[notary.Hash]bool
	byHash    map[notary.Hash][]notary.Hash
	// changed is closed, and replaced, whenever a batch is anchored.
	changed chan struct{}
}

type leafAt struct {
	batch *batch
	index int
}

func newService(c chain, st store, maxBatch, maxPending int) (*service, error) {
	if err := st.init(); err != nil {
		return nil, err
	}
	batches, pending, err := st.load()
	if err != nil {
		return nil, err
	}
	s := &service{
		chain: c, store: st, maxBatch: maxBatch, maxPending: maxPending, now: time.Now,
		batches: batches, pending: pending,
		inBatch: map[notary.Hash]leafAt{}, isPending: map[notary.Hash]bool{}, byHash: map[notary.Hash][]notary.Hash{},
		changed: make(chan struct{}),
	}
	for _, b := range batches {
		if !b.anchored() && b != batches[len(batches)-1] {
			return nil, fmt.Errorf("batch %d isn't anchored but a later one exists", b.ID)
		}
		for i, e := range b.Entries {
			s.index(e, b.leaves[i])
			s.inBatch[b.leaves[i]] = leafAt{b, i}
		}
	}
	for _, e := range pending {
		l := e.leaf()
		s.index(e, l)
		s.isPending[l] = true
	}
	return s, nil
}

func (s *service) index(e entry, l notary.Hash) {
	h, _ := notary.ParseHash(e.Hash)
	s.byHash[h] = append(s.byHash[h], l)
}

// open is the batch waiting for its transaction, if any. Caller holds mu.
func (s *service) open() *batch {
	if n := len(s.batches); n > 0 && !s.batches[n-1].anchored() {
		return s.batches[n-1]
	}
	return nil
}

// add takes hash and agent, durably, unless it already has them.
func (s *service) add(hash notary.Hash, agent string) (notary.Hash, error) {
	l := notary.Leaf(hash, agent)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.inBatch[l]; ok || s.isPending[l] {
		return l, nil
	}
	if len(s.pending) >= s.maxPending {
		return l, errFull
	}
	e := entry{Hash: fmt.Sprintf("%x", hash), Agent: agent, At: s.now().UTC()}
	if err := s.store.appendPending(e); err != nil {
		return l, err
	}
	s.pending = append(s.pending, e)
	s.isPending[l] = true
	s.index(e, l)
	return l, nil
}

// status is where leaf stands: "anchored" with its receipt, "pending",
// or "unknown".
func (s *service) status(l notary.Hash) (string, *notary.Receipt, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.inBatch[l]
	switch {
	case ok && at.batch.anchored():
		r := s.receipt(at)
		return "anchored", &r, nil
	case ok || s.isPending[l]:
		return "pending", nil, s.changed
	}
	return "unknown", nil, nil
}

// receipt for a leaf in an anchored batch. Caller holds mu.
func (s *service) receipt(at leafAt) notary.Receipt {
	e := at.batch.Entries[at.index]
	h, _ := notary.ParseHash(e.Hash)
	r, err := notary.NewReceipt(h, e.Agent, at.batch.leaves, at.index)
	if err != nil {
		panic(err) // the batch's leaves were checked when it was made or loaded
	}
	r.ChainID, r.TxHash, r.Height, r.Time, r.Notary = s.chain.ChainID(), at.batch.TxHash, at.batch.Height, at.batch.Time, s.chain.Address()
	return r
}

// leavesOf is every leaf naming hash.
func (s *service) leavesOf(hash notary.Hash) []notary.Hash {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]notary.Hash(nil), s.byHash[hash]...)
}

// wait waits up to d for leaf to be anchored.
func (s *service) wait(ctx context.Context, l notary.Hash, d time.Duration) (string, *notary.Receipt) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		st, r, ch := s.status(l)
		if st != "pending" {
			return st, r
		}
		select {
		case <-ch:
		case <-timer.C:
			return "pending", nil
		case <-ctx.Done():
			return "pending", nil
		}
	}
}

// run anchors batches until ctx ends, one step every interval.
func (s *service) run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := s.step(ctx); err != nil && ctx.Err() == nil {
			log.Printf("anchoring: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// step moves the open batch along, or starts one from the pending hashes.
func (s *service) step(ctx context.Context) error {
	s.mu.Lock()
	b := s.open()
	if b == nil && len(s.pending) > 0 {
		n := min(len(s.pending), s.maxBatch)
		nb := newBatch(len(s.batches)+1, append([]entry(nil), s.pending[:n]...), s.now().UTC())
		if err := s.store.saveBatch(nb); err != nil {
			s.mu.Unlock()
			return err
		}
		rest := append([]entry(nil), s.pending[n:]...)
		if err := s.store.writePending(rest); err != nil {
			// The batch file holds them; a restart drops them from
			// pending. Carry on.
			log.Printf("rewriting pending.jsonl: %v", err)
		}
		s.batches = append(s.batches, nb)
		for i, l := range nb.leaves {
			delete(s.isPending, l)
			s.inBatch[l] = leafAt{nb, i}
		}
		s.pending = rest
		b = nb
		log.Printf("batch %d: %d hashes, root %s", nb.ID, len(nb.Entries), nb.Root)
	}
	s.mu.Unlock()
	if b == nil {
		return nil
	}
	return s.advance(ctx, b)
}

// advance checks b's live transaction, and sends one if there's none.
// Only step's goroutine touches an open batch's attempts.
func (s *service) advance(ctx context.Context, b *batch) error {
	if a := b.live(); a != nil {
		tx, err := s.chain.Tx(ctx, a.TxHash)
		switch {
		case err == nil && tx.Code == 0 && tx.Memo == b.memo():
			return s.anchor(b, tx)
		case err == nil && tx.Code == 0:
			return s.fail(b, "landed with another memo")
		case err == nil:
			return s.fail(b, fmt.Sprintf("failed in block %d (code %d): %s", tx.Height, tx.Code, tx.RawLog))
		case !errors.Is(err, wallet.ErrTransactionNotFound):
			return err
		}
		h, err := s.chain.Height(ctx)
		if err != nil {
			return err
		}
		if uint64(h) <= a.Timeout {
			return nil // may still land
		}
		if err := s.fail(b, fmt.Sprintf("in no block by its timeout height %d", a.Timeout)); err != nil {
			return err
		}
	}
	return s.send(ctx, b)
}

func (s *service) send(ctx context.Context, b *batch) error {
	h, err := s.chain.Height(ctx)
	if err != nil {
		return err
	}
	timeout := uint64(h) + timeoutBlocks
	tx, err := s.chain.Sign(ctx, b.memo(), timeout)
	if err != nil {
		return err
	}
	// Its hash is on disk before it's sent: after a crash, the notary
	// looks for it before sending another.
	s.mu.Lock()
	b.Attempts = append(b.Attempts, attempt{TxHash: tx.Hash, Sent: s.now().UTC(), Timeout: timeout})
	err = s.store.saveBatch(b)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	code, rawLog, err := s.chain.Broadcast(ctx, tx)
	switch {
	case err != nil:
		return fmt.Errorf("batch %d: broadcasting %s (it may still land): %w", b.ID, tx.Hash, err)
	case code != 0:
		return s.fail(b, fmt.Sprintf("refused by the node (code %d): %s", code, rawLog))
	}
	log.Printf("batch %d: sent %s", b.ID, tx.Hash)
	return nil
}

func (s *service) fail(b *batch, why string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := b.live()
	a.Failed = why
	log.Printf("batch %d: %s %s", b.ID, a.TxHash, why)
	return s.store.saveBatch(b)
}

func (s *service) anchor(b *batch, tx *wallet.TransactionDetail) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b.TxHash, b.Height, b.Time = strings.ToUpper(tx.Hash), tx.Height, tx.Timestamp
	if b.TxHash == "" {
		b.TxHash = strings.ToUpper(b.live().TxHash)
	}
	if err := s.store.saveBatch(b); err != nil {
		b.TxHash, b.Height, b.Time = "", 0, ""
		return err
	}
	close(s.changed)
	s.changed = make(chan struct{})
	log.Printf("batch %d: anchored at %d in %s", b.ID, b.Height, b.TxHash)
	return nil
}

// verify checks a receipt from the chain: its proof, its transaction, and
// whether the notary it names is this one.
type verifyResult struct {
	Valid bool `json:"valid"`
	// Proof: the path leads from the hash to the root. Anchored: the
	// root is in the memo of a successful send from the receipt's notary
	// to itself at its height. ThisNotary: that notary is this server's.
	Proof      bool     `json:"proof"`
	Anchored   bool     `json:"anchored"`
	ThisNotary bool     `json:"thisNotary"`
	Notary     string   `json:"notary,omitempty"`
	Height     int64    `json:"height,omitempty"`
	Time       string   `json:"time,omitempty"`
	Problems   []string `json:"problems,omitempty"`
}

func (s *service) verify(ctx context.Context, r notary.Receipt) verifyResult {
	out := verifyResult{Notary: r.Notary, ThisNotary: r.Notary == s.chain.Address()}
	if err := r.CheckProof(); err != nil {
		out.Problems = append(out.Problems, "proof: "+err.Error())
	} else {
		out.Proof = true
	}
	switch {
	case r.ChainID != s.chain.ChainID():
		out.Problems = append(out.Problems, fmt.Sprintf("the receipt is for chain %q; this notary checks %s", r.ChainID, s.chain.ChainID()))
	case r.TxHash == "":
		out.Problems = append(out.Problems, "the receipt names no transaction")
	default:
		tx, err := s.chain.Tx(ctx, r.TxHash)
		switch {
		case errors.Is(err, wallet.ErrTransactionNotFound):
			out.Problems = append(out.Problems, "the transaction is in no block")
		case err != nil:
			out.Problems = append(out.Problems, "couldn't read the transaction: "+err.Error())
		default:
			if err := r.CheckAnchor(notary.AnchorOf(tx)); err != nil {
				out.Problems = append(out.Problems, "anchor: "+err.Error())
			} else {
				out.Anchored, out.Height, out.Time = true, tx.Height, tx.Timestamp
			}
		}
	}
	if !out.ThisNotary {
		out.Problems = append(out.Problems, "the receipt's notary isn't this server's ("+s.chain.Address()+")")
	}
	out.Valid = out.Proof && out.Anchored && out.ThisNotary
	return out
}
