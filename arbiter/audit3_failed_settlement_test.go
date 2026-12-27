package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

// ARB-1: a settlement that fails in its block (out of gas when the seller
// opened bonds after the simulation, or any other in-block failure) leaves
// the escrow open. The ruling must never be recorded as final then.

// flakyChain is fakeChain whose next failInBlock broadcasts land in a
// block with a failing code (the escrow stays open), and which can fail
// lookups or lose a broadcast's answer.
type flakyChain struct {
	*fakeChain
	failInBlock  int   // broadcasts that land failed (code 11)
	txErr        error // Tx answers this
	escrowErr    error // Escrow answers this
	broadcastErr error // Broadcast answers this after the node took the tx
	hideTxs      bool  // Tx finds nothing (an index that lags)
}

func (c *flakyChain) Tx(ctx context.Context, hash string) (*wallet.TransactionDetail, error) {
	if c.txErr != nil {
		return nil, c.txErr
	}
	if c.hideTxs {
		return nil, wallet.ErrTransactionNotFound
	}
	return c.fakeChain.Tx(ctx, hash)
}

func (c *flakyChain) Escrow(ctx context.Context, id uint64) (*escrow.Escrow, error) {
	if c.escrowErr != nil {
		return nil, c.escrowErr
	}
	return c.fakeChain.Escrow(ctx, id)
}

func (c *flakyChain) Broadcast(ctx context.Context, tx signedTx) (uint32, string, error) {
	if c.failInBlock > 0 {
		c.failInBlock--
		s := c.signed[tx.Hash]
		c.sends = append(c.sends, s)
		c.height++
		c.txs[tx.Hash] = &wallet.TransactionDetail{Hash: tx.Hash, Height: c.height, Memo: s.memo, Code: 11,
			RawLog: "out of gas in location: WriteFlat; gasWanted: 31343, gasUsed: 39523: out of gas"}
		return 0, "", nil
	}
	code, log, err := c.fakeChain.Broadcast(ctx, tx)
	if c.broadcastErr != nil {
		return 0, "", c.broadcastErr
	}
	return code, log, err
}

func flakyWorld(t *testing.T, delivered bool) (*world, *flakyChain) {
	t.Helper()
	w := newWorld(t, plainSpec, delivered)
	fc := &flakyChain{fakeChain: w.chain}
	w.svc.chain = fc
	w.svc.confirmWait = 0 // the tests drive reconcileOne themselves
	return w, fc
}

// stored is job's record as the state directory holds it.
func stored(t *testing.T, w *world) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(w.svc.store.dir, jobID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func mustNotBeFinal(t *testing.T, w *world, rec *record, when string) {
	t.Helper()
	if _, open := w.chain.escrows[7]; !open {
		t.Fatalf("%s: test setup: escrow 7 isn't open", when)
	}
	if rec.Status != statusPending {
		t.Fatalf("%s: escrow 7 is still open, but the ruling is recorded %s (note %q)", when, rec.Status, rec.Note)
	}
	if got := stored(t, w)["status"]; got != statusPending {
		t.Fatalf("%s: escrow 7 is still open, but the stored ruling's status is %v", when, got)
	}
}

// The report's case: the refund ran out of gas in its block. The same
// ruling is signed again and settles.
func TestAudit3_FailedSettlementIsSentAgain(t *testing.T) {
	w, fc := flakyWorld(t, false) // nothing delivered, past due: a refund
	fc.failInBlock = 1
	rec, err := w.svc.rule(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ruling.Verdict != verdictRefund {
		t.Fatalf("verdict %s", rec.ruling.Verdict)
	}
	failed := rec.TxHash
	done, err := w.svc.reconcileOne(context.Background(), rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, open := w.chain.escrows[7]; open || done {
		// Not re-sent, or reported done: either way it must not be final.
		if rec.Status != statusPending {
			_, rerr := w.svc.rule(context.Background(), jobID)
			t.Fatalf("the refund failed in its block (code 11) and escrow 7 is still open, but the ruling is recorded %s (done=%v); asking again answers: %v", rec.Status, done, rerr)
		}
		t.Fatalf("the refund failed in its block and wasn't sent again (done=%v, %d sends)", done, len(w.chain.sends))
	}
	if rec.TxHash == failed || len(w.chain.sends) != 2 || w.chain.sends[1].memo != w.chain.sends[0].memo || w.chain.sends[1].release {
		t.Fatalf("not the same ruling sent again: %+v", w.chain.sends)
	}
	if done, err := w.svc.reconcileOne(context.Background(), rec); !done || err != nil || rec.Status != statusSettled {
		t.Fatalf("after the second transaction settled the escrow: done=%v err=%v status=%s", done, err, rec.Status)
	}
	if got := stored(t, w); got["status"] != statusSettled || got["txHash"] != rec.TxHash {
		t.Fatalf("stored %v", got)
	}
}

// A settlement that fails every time is never final while the escrow is
// open, its retries slow down, each is counted where an operator sees it,
// and it ends honestly when someone else settles the escrow.
func TestAudit3_SettlementFailingForeverIsNeverFinal(t *testing.T) {
	log.SetOutput(io.Discard) // a day of failures is a long log
	defer log.SetOutput(os.Stderr)
	w, fc := flakyWorld(t, true)
	fc.failInBlock = 1 << 30
	rec, err := w.svc.rule(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// Many reconcile passes with the clock standing still: the first
	// failure is re-sent at once, the next waits.
	for i := 0; i < 20; i++ {
		done, _ := w.svc.reconcileOne(ctx, rec)
		if done {
			mustNotBeFinal(t, w, rec, "clock still")
			t.Fatal("reported done with the escrow open")
		}
		mustNotBeFinal(t, w, rec, "clock still")
	}
	if n := len(w.chain.sends); n != 2 {
		t.Fatalf("with the clock still, a failing settlement was sent %d times; want 2 (the first, and one immediate retry)", n)
	}
	// A day of passes a minute apart: it keeps trying, never faster than
	// the back-off allows, never final.
	before := len(w.chain.sends)
	for i := 0; i < 24*60; i++ {
		w.now = w.now.Add(time.Minute)
		if done, _ := w.svc.reconcileOne(ctx, rec); done {
			t.Fatal("reported done with the escrow open")
		}
	}
	mustNotBeFinal(t, w, rec, "after a day of failures")
	sent := len(w.chain.sends) - before
	if sent < 24*60/(retryMaxMinutes+1)-5 || sent > 24*60/retryMaxMinutes+12 {
		t.Fatalf("%d retries in a day; want about one per %d minutes once backed off", sent, retryMaxMinutes)
	}
	for _, s := range w.chain.sends {
		if s.memo != w.chain.sends[0].memo || s.release != w.chain.sends[0].release {
			t.Fatalf("a retry changed the ruling: %+v", s)
		}
	}
	got := stored(t, w)
	if n, _ := got["settlementFailures"].(float64); int(n) != len(w.chain.sends) && int(n) != len(w.chain.sends)-1 {
		t.Fatalf("stored settlementFailures %v after %d failed sends", got["settlementFailures"], len(w.chain.sends))
	}
	if note, _ := got["note"].(string); !strings.Contains(note, "code 11") {
		t.Fatalf("the stored note doesn't say why it failed: %q", note)
	}
	// Asking again is refused, but as a ruling still on its way.
	_, err = w.svc.rule(ctx, jobID)
	var r *refusal
	if !errors.As(err, &r) || r.Code != "already_ruled" || !strings.Contains(r.Message, statusPending) {
		t.Fatalf("asking again: %v", err)
	}
	// It survives a restart in that state and still isn't final.
	st, err := openStore(w.svc.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	w.svc.store = st
	rec = st.forJob(jobID)
	w.now = w.now.Add(time.Hour)
	if done, _ := w.svc.reconcileOne(ctx, rec); done || rec.Status != statusPending {
		t.Fatalf("after a restart: done=%v status=%s", done, rec.Status)
	}
	// The buyer releases it: now it's over, and the record says by whom.
	delete(w.chain.escrows, 7)
	w.chain.outcomes[7] = &wallet.EscrowOutcome{ID: 7, Released: true, By: buyer, TxHash: "BUYER"}
	w.now = w.now.Add(time.Hour)
	if done, err := w.svc.reconcileOne(ctx, rec); !done || err != nil || rec.Status != statusSuperseded || !strings.Contains(rec.Note, buyer) {
		t.Fatalf("after the buyer settled it: done=%v err=%v status=%s note=%q", done, err, rec.Status, rec.Note)
	}
}

// The settlement fails in its block because someone else settled the
// escrow first: that one is superseded, as before.
func TestAudit3_FailedBecauseSettledBySomeoneElse(t *testing.T) {
	w, fc := flakyWorld(t, true)
	fc.failInBlock = 1
	rec, err := w.svc.rule(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	delete(w.chain.escrows, 7)
	w.chain.outcomes[7] = &wallet.EscrowOutcome{ID: 7, Released: false, By: seller, TxHash: "SELLER"}
	if done, err := w.svc.reconcileOne(context.Background(), rec); !done || err != nil || rec.Status != statusSuperseded {
		t.Fatalf("done=%v err=%v status=%s", done, err, rec.Status)
	}
	if len(w.chain.sends) != 1 {
		t.Fatal("sent again for an escrow that is gone")
	}
}

// A lookup that errors decides nothing.
func TestAudit3_LookupErrorsDecideNothing(t *testing.T) {
	w, fc := flakyWorld(t, true)
	fc.failInBlock = 1
	rec, err := w.svc.rule(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	fc.txErr = errors.New("rpc error: code = Unavailable")
	if done, err := w.svc.reconcileOne(ctx, rec); done || err == nil {
		t.Fatalf("a failed transaction lookup: done=%v err=%v", done, err)
	}
	mustNotBeFinal(t, w, rec, "the transaction lookup errored")
	fc.txErr = nil
	fc.escrowErr = errors.New("rpc error: code = Unavailable")
	if done, err := w.svc.reconcileOne(ctx, rec); done || err == nil {
		t.Fatalf("a failed escrow lookup after a failed settlement: done=%v err=%v", done, err)
	}
	fc.escrowErr = nil
	mustNotBeFinal(t, w, rec, "the escrow lookup errored")
	if len(w.chain.sends) != 1 {
		t.Fatalf("sent %d times without knowing the escrow's state", len(w.chain.sends))
	}
	// Past the timeout with the escrow lookup failing: still nothing.
	fc.hideTxs = true
	fc.escrowErr = errors.New("rpc error: code = Unavailable")
	w.chain.height = int64(rec.Timeout) + 5
	if done, _ := w.svc.reconcileOne(ctx, rec); done {
		t.Fatal("done on an escrow lookup error")
	}
	fc.escrowErr = nil
	mustNotBeFinal(t, w, rec, "the escrow lookup errored past the timeout")
}

// The arbiter's own transaction settled the escrow, but the node's
// transaction index doesn't show it (it lags, or was pruned): the ruling
// is settled, by the escrow's own outcome, not "superseded by someone
// else".
func TestAudit3_OwnSettlementWithoutTheTxIndex(t *testing.T) {
	w, fc := flakyWorld(t, true)
	rec, err := w.svc.rule(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	if _, open := w.chain.escrows[7]; open {
		t.Fatal("test setup: the settlement didn't land")
	}
	fc.hideTxs = true
	w.chain.height = int64(rec.Timeout) + 1
	if done, err := w.svc.reconcileOne(context.Background(), rec); !done || err != nil || rec.Status != statusSettled {
		t.Fatalf("the escrow's outcome names this ruling's transaction, but: done=%v err=%v status=%s note=%q", done, err, rec.Status, rec.Note)
	}
}

// A broadcast whose answer is lost (the connection dropped after the node
// took the transaction) may still settle the escrow: the ruling whose hash
// is in that transaction's memo must be kept.
func TestAudit3_LostBroadcastAnswerKeepsTheRuling(t *testing.T) {
	w, fc := flakyWorld(t, true)
	fc.broadcastErr = errors.New("rpc error: code = DeadlineExceeded")
	rec, err := w.svc.rule(context.Background(), jobID)
	if _, open := w.chain.escrows[7]; open {
		t.Fatal("test setup: the transaction didn't land")
	}
	kept := w.svc.store.forJob(jobID)
	if kept == nil {
		t.Fatalf("escrow 7 was settled by a transaction naming a ruling, and the arbiter kept no ruling (answered %v)", err)
	}
	if err != nil || rec == nil {
		t.Fatalf("answered %v", err)
	}
	fc.broadcastErr = nil
	if done, err := w.svc.reconcileOne(context.Background(), kept); !done || err != nil || kept.Status != statusSettled {
		t.Fatalf("done=%v err=%v status=%s", done, err, kept.Status)
	}
	if !strings.HasSuffix(w.chain.txs[kept.TxHash].Memo, kept.Hash) {
		t.Fatal("the kept ruling isn't the one on chain")
	}
}

// A restart between storing the ruling and its broadcast: nothing is on
// chain, the record is pending, and it is signed and sent once the old
// timeout has passed.
func TestAudit3_RestartMidBroadcast(t *testing.T) {
	w, _ := flakyWorld(t, true)
	w.chain.include = false
	rec, err := w.svc.rule(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	w.chain.sends = nil // as if the process died before the broadcast
	st, err := openStore(w.svc.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	w.svc.store = st
	rec2 := st.forJob(jobID)
	if rec2 == nil || rec2.Status != statusPending || rec2.TxHash != rec.TxHash {
		t.Fatalf("after the restart: %+v", rec2)
	}
	ctx := context.Background()
	if done, err := w.svc.reconcileOne(ctx, rec2); done || err != nil || len(w.chain.sends) != 0 {
		t.Fatal("touched it before its timeout")
	}
	w.chain.height = int64(rec2.Timeout) + 1
	w.chain.include = true
	if done, err := w.svc.reconcileOne(ctx, rec2); done || err != nil || len(w.chain.sends) != 1 {
		t.Fatalf("done=%v err=%v sends=%d", done, err, len(w.chain.sends))
	}
	if done, err := w.svc.reconcileOne(ctx, rec2); !done || err != nil || rec2.Status != statusSettled {
		t.Fatalf("done=%v err=%v status=%s", done, err, rec2.Status)
	}
}

// Failures show in the metrics.
func TestAudit3_FailedSettlementMetrics(t *testing.T) {
	w, fc := flakyWorld(t, true)
	w.svc.metrics = newArbiterMetrics()
	fc.failInBlock = 2
	rec, err := w.svc.rule(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, _ = w.svc.reconcileOne(ctx, rec) // sees failure 1, re-sends (fails too)
	_, _ = w.svc.reconcileOne(ctx, rec) // sees failure 2, waits
	text := w.svc.metrics.reg.Gather()
	for _, want := range []string{"aether_arbiter_settlement_failures_total 2", "aether_arbiter_unsettled_rulings 1"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	w.now = w.now.Add(time.Hour)
	_, _ = w.svc.reconcileOne(ctx, rec) // re-sends; lands
	if done, _ := w.svc.reconcileOne(ctx, rec); !done || rec.Status != statusSettled {
		t.Fatalf("status %s", rec.Status)
	}
	if text := w.svc.metrics.reg.Gather(); !strings.Contains(text, "aether_arbiter_unsettled_rulings 0") {
		t.Errorf("unsettled gauge not back to 0:\n%s", text)
	}
}
