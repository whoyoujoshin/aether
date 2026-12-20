package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whoyoujoshin/aether/notary"
	"github.com/whoyoujoshin/aether/wallet"
)

const testNotary = "aether1notarytest"

// fakeChain is a chain whose blocks the test makes with mine.
type fakeChain struct {
	mu      sync.Mutex
	height  int64
	mempool []*wallet.TransactionDetail
	txs     map[string]*wallet.TransactionDetail
	n       int
	// what the next broadcast does: "" lands, "refuse", "drop" (taken,
	// then lost), "error" (no answer, and lost).
	next []string
}

func newFakeChain() *fakeChain {
	return &fakeChain{height: 100, txs: map[string]*wallet.TransactionDetail{}}
}

func (c *fakeChain) Address() string { return testNotary }
func (c *fakeChain) ChainID() string { return "aether-1" }

func (c *fakeChain) Height(context.Context) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.height, nil
}

func (c *fakeChain) Sign(_ context.Context, memo string, timeout uint64) (signedTx, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	hash := fmt.Sprintf("%064X", c.n)
	return signedTx{Hash: hash, raw: &wallet.TransactionDetail{Hash: hash, Memo: memo, Height: int64(timeout),
		Transfers: []wallet.Transfer{{From: testNotary, To: wallet.FeeCollector}, {From: testNotary, To: testNotary, Amount: "1uaeth"}}}}, nil
}

func (c *fakeChain) Broadcast(_ context.Context, tx signedTx) (uint32, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	what := ""
	if len(c.next) > 0 {
		what, c.next = c.next[0], c.next[1:]
	}
	switch what {
	case "refuse":
		return 32, "account sequence mismatch", nil
	case "drop":
		return 0, "", nil
	case "error":
		return 0, "", errors.New("connection reset")
	}
	d := *tx.raw.(*wallet.TransactionDetail)
	c.mempool = append(c.mempool, &d)
	return 0, "", nil
}

// mine makes a block of the mempool's transactions still in time.
func (c *fakeChain) mine() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.height++
	for _, tx := range c.mempool {
		if tx.Height < c.height { // Height holds the timeout until it lands
			continue
		}
		tx.Height = c.height
		tx.Timestamp = time.Unix(1_766_000_000+c.height*6, 0).UTC().Format(time.RFC3339)
		c.txs[tx.Hash] = tx
	}
	c.mempool = nil
}

func (c *fakeChain) Tx(_ context.Context, hash string) (*wallet.TransactionDetail, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tx, ok := c.txs[strings.ToUpper(hash)]; ok {
		d := *tx
		return &d, nil
	}
	return nil, wallet.ErrTransactionNotFound
}

func sum(s string) notary.Hash { return sha256.Sum256([]byte(s)) }

func newTestService(t *testing.T, c chain, dir string) *service {
	t.Helper()
	s, err := newService(c, store{dir: dir}, 4096, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// checkReceipt checks a receipt as anyone would: its proof, and its
// anchor against the chain.
func checkReceipt(t *testing.T, c *fakeChain, r *notary.Receipt, hash notary.Hash, agent string) {
	t.Helper()
	if r == nil {
		t.Fatal("no receipt")
	}
	if r.Hash != fmt.Sprintf("%x", hash) || r.Agent != agent || r.Notary != testNotary || r.ChainID != "aether-1" {
		t.Fatalf("receipt for something else: %+v", r)
	}
	if err := r.CheckProof(); err != nil {
		t.Fatal(err)
	}
	tx, err := c.Tx(context.Background(), r.TxHash)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.CheckAnchor(notary.AnchorOf(tx)); err != nil {
		t.Fatal(err)
	}
}

// Over HTTP: a paid notarize waits for its batch and answers 200 with a
// receipt that checks out; /receipt and /verify agree; the same hash
// again gets the same receipt; a changed receipt doesn't verify.
func TestNotary_HTTP(t *testing.T) {
	c := newFakeChain()
	s := newTestService(t, c, t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.run(ctx, 10*time.Millisecond)
	go func() {
		for ctx.Err() == nil {
			c.mine()
			time.Sleep(15 * time.Millisecond)
		}
	}()
	h := &handler{svc: s, wait: 5 * time.Second, publicURL: "https://example/svc/notary", verifySlots: make(chan struct{}, 4)}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()

	var wg sync.WaitGroup
	results := make([]notarizeResponse, 20)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			agent := ""
			if i%3 == 0 {
				agent = "8453:1237117"
			}
			body := fmt.Sprintf(`{"hash":"%x","agent":%q}`, sum(fmt.Sprint("doc", i)), agent)
			resp, err := http.Post(srv.URL+"/", "application/json", strings.NewReader(body))
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Errorf("doc %d: status %d", i, resp.StatusCode)
			}
			_ = json.NewDecoder(resp.Body).Decode(&results[i])
		}(i)
	}
	wg.Wait()
	for i, r := range results {
		agent := ""
		if i%3 == 0 {
			agent = "8453:1237117"
		}
		if r.Status != "anchored" {
			t.Fatalf("doc %d: %s", i, r.Status)
		}
		checkReceipt(t, c, r.Receipt, sum(fmt.Sprint("doc", i)), agent)
	}

	// The same hash again: no new leaf, the same receipt, by GET.
	resp, err := http.Get(srv.URL + "/?hash=" + fmt.Sprintf("%x", sum("doc1")))
	if err != nil {
		t.Fatal(err)
	}
	var again notarizeResponse
	_ = json.NewDecoder(resp.Body).Decode(&again)
	resp.Body.Close()
	if resp.StatusCode != 200 || again.Receipt == nil || again.Receipt.TxHash != results[1].Receipt.TxHash || again.Receipt.Index != results[1].Receipt.Index {
		t.Fatalf("again: %d %+v", resp.StatusCode, again)
	}

	// /receipt, free.
	resp, err = http.Get(srv.URL + "/receipt?hash=" + fmt.Sprintf("%x", sum("doc3")))
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		Receipts []struct {
			Status  string
			Receipt *notary.Receipt
		}
	}
	_ = json.NewDecoder(resp.Body).Decode(&rec)
	resp.Body.Close()
	if resp.StatusCode != 200 || len(rec.Receipts) != 1 || rec.Receipts[0].Status != "anchored" {
		t.Fatalf("/receipt: %d %+v", resp.StatusCode, rec)
	}
	checkReceipt(t, c, rec.Receipts[0].Receipt, sum("doc3"), "8453:1237117")
	if resp, _ := http.Get(srv.URL + "/receipt?hash=" + fmt.Sprintf("%x", sum("never"))); resp.StatusCode != 404 {
		t.Fatalf("unknown hash: %d", resp.StatusCode)
	}

	verify := func(r notary.Receipt) notary.Result {
		b, _ := json.Marshal(map[string]any{"receipt": r})
		resp, err := http.Post(srv.URL+"/verify", "application/json", strings.NewReader(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var v notary.Result
		_ = json.NewDecoder(resp.Body).Decode(&v)
		return v
	}
	good := *results[4].Receipt
	if v := verify(good); !v.Valid || v.Height != good.Height {
		t.Fatalf("verify: %+v", v)
	}
	bad := good
	bad.Hash = fmt.Sprintf("%x", sum("forged"))
	if v := verify(bad); v.Valid || v.Proof {
		t.Fatalf("a forged hash verified: %+v", v)
	}
	other := good
	other.TxHash = fmt.Sprintf("%064X", 9999)
	if v := verify(other); v.Valid || v.Anchored {
		t.Fatalf("a missing transaction verified: %+v", v)
	}
	stranger := good
	stranger.Notary = "aether1someoneelse"
	if v := verify(stranger); v.Valid || v.TrustedNotary || v.Anchored {
		t.Fatalf("another notary verified: %+v", v)
	}

	for _, body := range []string{`{"hash":"abc"}`, `{"hash":"` + strings.Repeat("0", 64) + `","agent":"has space"}`, `nope`} {
		resp, _ := http.Post(srv.URL+"/", "application/json", strings.NewReader(body))
		if resp.StatusCode != 400 {
			t.Fatalf("%s: %d", body, resp.StatusCode)
		}
	}
}

// Taken hashes survive a restart; a batch whose transaction was lost, or
// refused, or sent with no answer is sent again once it can't land, and
// the receipt names the transaction that did.
func TestNotary_RestartAndLostTransactions(t *testing.T) {
	c := newFakeChain()
	dir := t.TempDir()
	ctx := context.Background()
	s := newTestService(t, c, dir)
	for i := range 5 {
		if _, err := s.add(sum(fmt.Sprint("r", i)), ""); err != nil {
			t.Fatal(err)
		}
	}
	// A crash halfway through writing the next line.
	f, _ := os.OpenFile(filepath.Join(dir, "pending.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(`{"hash":"ab`)
	f.Close()

	s = newTestService(t, c, dir)
	if len(s.pending) != 5 {
		t.Fatalf("%d pending after restart, want 5", len(s.pending))
	}
	c.next = []string{"drop"}
	if err := s.step(ctx); err != nil { // cuts batch 1 and sends it; lost
		t.Fatal(err)
	}
	first := s.batches[0].Attempts[0].TxHash

	// Restart with the batch open: it waits for the lost transaction
	// until its timeout height, then sends another.
	s = newTestService(t, c, dir)
	if len(s.pending) != 0 || s.open() == nil {
		t.Fatalf("pending %d, open %v", len(s.pending), s.open())
	}
	for range timeoutBlocks {
		c.mine()
		if err := s.step(ctx); err != nil {
			t.Fatal(err)
		}
		if len(s.batches[0].Attempts) != 1 {
			t.Fatal("sent again before the first could no longer land")
		}
	}
	c.next = []string{"refuse", "error"}
	c.mine()
	if err := s.step(ctx); err != nil { // timed out; the next is refused
		t.Fatal(err)
	}
	if err := s.step(ctx); err == nil { // sent with no answer
		t.Fatal("no error for a broadcast with no answer")
	}
	for range timeoutBlocks + 1 {
		c.mine()
		_ = s.step(ctx)
	}
	c.mine()
	if err := s.step(ctx); err != nil {
		t.Fatal(err)
	}
	b := s.batches[0]
	if !b.anchored() {
		t.Fatalf("not anchored: %+v", b.Attempts)
	}
	if b.TxHash == first || len(b.Attempts) != 4 {
		t.Fatalf("anchored by %s after %d attempts", b.TxHash, len(b.Attempts))
	}
	for i := range 5 {
		st, r, _ := s.status(notary.Leaf(sum(fmt.Sprint("r", i)), ""))
		if st != "anchored" {
			t.Fatal(st)
		}
		checkReceipt(t, c, r, sum(fmt.Sprint("r", i)), "")
	}

	// And after one more restart, from disk alone.
	s = newTestService(t, c, dir)
	st, r, _ := s.status(notary.Leaf(sum("r2"), ""))
	if st != "anchored" {
		t.Fatal(st)
	}
	checkReceipt(t, c, r, sum("r2"), "")
}

// A batch takes at most max-batch hashes; the rest wait for the next.
func TestNotary_BatchSize(t *testing.T) {
	c := newFakeChain()
	s, err := newService(c, store{dir: t.TempDir()}, 3, 1000)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := range 7 {
		_, _ = s.add(sum(fmt.Sprint("b", i)), "")
	}
	for range 10 {
		_ = s.step(ctx)
		c.mine()
	}
	_ = s.step(ctx)
	if len(s.batches) != 3 || len(s.batches[0].Entries) != 3 || len(s.batches[2].Entries) != 1 {
		t.Fatalf("%d batches", len(s.batches))
	}
	for _, b := range s.batches {
		if !b.anchored() {
			t.Fatalf("batch %d not anchored", b.ID)
		}
	}
	if s.batches[0].Height >= s.batches[1].Height {
		t.Fatal("batches out of order")
	}
}

// Past max-pending, requests are refused before anything is stored.
func TestNotary_Full(t *testing.T) {
	s, err := newService(newFakeChain(), store{dir: t.TempDir()}, 10, 2)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.add(sum("1"), "")
	_, _ = s.add(sum("2"), "")
	if _, err := s.add(sum("3"), ""); !errors.Is(err, errFull) {
		t.Fatalf("got %v", err)
	}
	if _, err := s.add(sum("1"), ""); err != nil {
		t.Fatalf("a hash already held: %v", err)
	}
}
