package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A send still waiting in the mempool (no blocks, or slow ones, so its
// timeout height isn't reached) must not be paid a second time just
// because the dedupe window ran out: both transactions would land.
func TestRedteam_PendingSendOutlivesTheDedupeWindow(t *testing.T) {
	f := newFake()
	p, c := newPayer(t, f, limits{DedupeWindow: 30 * time.Minute, TimeoutBlocks: 100})
	a := addr32("miner-a")
	first, err := p.send(context.Background(), outs(a, 100), "round 7")
	require.NoError(t, err)

	// The chain halts (or crawls): 31 minutes pass, the tip hasn't moved
	// past the send's timeout height, and the pool retries.
	c.t = c.t.Add(31 * time.Minute)
	again, err := p.send(context.Background(), outs(a, 100), "round 7")
	require.NoError(t, err)
	require.Equal(t, first, again, "the first send can still land; a second one pays twice")
	require.Len(t, f.sent, 1, "one broadcast")

	// Once the first is known dead, the retry pays.
	f.tip = 1100 + expiryMargin + 1
	third, err := p.send(context.Background(), outs(a, 100), "round 7")
	require.NoError(t, err)
	require.NotEqual(t, first, third)
	require.Len(t, f.sent, 2)
}

// The same, across a restart: the pending send is in the ledger file.
func TestRedteam_PendingSendOutlivesTheWindowAcrossRestart(t *testing.T) {
	f := newFake()
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	led, err := openLedger(path)
	require.NoError(t, err)
	c := &clock{t: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)}
	l := limits{MaxRecipients: 10, DedupeWindow: 30 * time.Minute, TimeoutBlocks: 100}
	p := &payer{chain: f, ledger: led, limits: l, now: c.now}
	a := addr32("miner-a")
	first, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)

	c.t = c.t.Add(2 * time.Hour)
	led2, err := openLedger(path)
	require.NoError(t, err)
	p2 := &payer{chain: f, ledger: led2, limits: l, now: c.now}
	again, err := p2.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	require.Equal(t, first, again)
	require.Len(t, f.sent, 1)
}

// A confirmed send older than the window is a new payout (the documented
// behaviour stays).
func TestRedteam_ConfirmedSendAfterTheWindowPaysAgain(t *testing.T) {
	f := newFake()
	p, c := newPayer(t, f, limits{DedupeWindow: 10 * time.Minute})
	a := addr32("miner-a")
	first, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	f.include(first, 1001, 0)
	c.t = c.t.Add(11 * time.Minute)
	second, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	require.NotEqual(t, first, second)
}

// CheckTx code 19 is "tx already in mempool cache": the node has this
// very transaction, so it may land. It isn't a refusal, and the entry
// must not be marked dead (a dead entry lets the retry pay again and
// drops the send from the daily cap).
func TestRedteam_AlreadyInMempoolIsNotARefusal(t *testing.T) {
	f := newFake()
	p, _ := newPayer(t, f, limits{})
	a := addr32("miner-a")
	f.codes = []uint32{19}
	txid, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err, "the node holds the transaction: answer with its txid")
	e := p.ledger.byTx(txid)
	require.NotNil(t, e)
	require.Equal(t, statusSent, e.Status)

	again, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	require.Equal(t, txid, again)
	require.Len(t, f.signed, 1, "the retry doesn't sign a second payment")
}

// A transaction included at its timeout height may not be in the node's
// tx index yet when the tip is one block past it (CometBFT indexes after
// the commit): "not found" there doesn't prove it is dead.
func TestRedteam_NotFoundJustPastTheTimeoutIsNotExpired(t *testing.T) {
	f := newFake()
	p, _ := newPayer(t, f, limits{})
	a := addr32("miner-a")
	txid, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	f.tip = 1101 // timeout height 1100 was just committed; index may lag
	again, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	require.Equal(t, txid, again, "one block past the timeout isn't proof the send is dead")
	require.Len(t, f.sent, 1)
	st, err := p.lookup(context.Background(), txid)
	require.NoError(t, err)
	require.Equal(t, int64(0), st.Confirmations, "gettransaction mustn't say -1 yet: the pool would pay again")
}

// A torn line left by a crash or a full disk must not swallow the next
// send's record: after the next restart that send would be forgotten and
// a retry would pay twice.
func TestRedteam_SendAfterATornLineSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	led, err := openLedger(path)
	require.NoError(t, err)
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	require.NoError(t, led.put(&entry{Key: "k", TxID: "AA", Total: "5", At: at, Status: statusSent}))
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, _ = fh.WriteString(`{"key":"k2","txid":"B`)
	fh.Close()

	led2, err := openLedger(path)
	require.NoError(t, err)
	require.NoError(t, led2.put(&entry{Key: "k3", TxID: "CC", Total: "7", At: at, Status: statusSent}))

	led3, err := openLedger(path)
	require.NoError(t, err)
	require.NotNil(t, led3.byTx("AA"))
	require.NotNil(t, led3.byTx("CC"), "the send made after the torn line was lost on restart")
	// And one more send after that mustn't make the file unreadable.
	require.NoError(t, led3.put(&entry{Key: "k4", TxID: "DD", Total: "7", At: at, Status: statusSent}))
	led4, err := openLedger(path)
	require.NoError(t, err)
	require.NotNil(t, led4.byTx("DD"))
}

// A last line that is whole but lacks its newline: the next record must
// start on its own line.
func TestRedteam_LedgerLastLineWithoutNewline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(`{"key":"k","txid":"AA","total":"5","at":"2026-12-29T12:00:00Z","status":"sent"}`), 0o600))
	led, err := openLedger(path)
	require.NoError(t, err)
	require.NotNil(t, led.byTx("AA"))
	require.NoError(t, led.put(&entry{Key: "k3", TxID: "CC", Total: "7", At: time.Now(), Status: statusSent}))
	led2, err := openLedger(path)
	require.NoError(t, err)
	require.NotNil(t, led2.byTx("AA"))
	require.NotNil(t, led2.byTx("CC"))
}

// An address with surrounding whitespace passed the check untrimmed and
// then panicked in the signer (MustAccAddressFromBech32), and dodged the
// duplicate and own-account checks.
func TestRedteam_AddressWithWhitespaceIsRefused(t *testing.T) {
	a := addr32("miner-a")
	require.Error(t, checkAddress(" "+a))
	require.Error(t, checkAddress(a+"\n"))
	f := newFake()
	p, _ := newPayer(t, f, limits{})
	_, err := p.send(context.Background(), outs(a, 100, a+" ", 100), "")
	require.Error(t, err)
	_, err = p.send(context.Background(), outs(" "+f.addr, 100), "")
	require.Error(t, err)
	require.Empty(t, f.signed)
	// multiSend must never see such an address.
	require.NotPanics(t, func() {
		if checkAddress(a+" ") == nil {
			multiSend(f.addr, outs(a+" ", 100))
		}
	})
}

// A browser page on the pool's machine can POST to 127.0.0.1 and the
// browser attaches Basic credentials it has cached for the helper. A
// request a browser marks as coming from a web page is refused.
func TestRedteam_BrowserCrossSiteRequestIsRefused(t *testing.T) {
	f := newFake()
	srv, _ := newServer(t, f)
	a := addr32("miner-a")
	body := `{"method":"sendtoaddress","params":["` + a + `",1],"id":1}`
	for _, h := range [][2]string{{"Origin", "https://evil.example"}, {"Sec-Fetch-Site", "cross-site"}, {"Origin", "null"}} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.SetBasicAuth("pool", "correct-horse-battery")
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set(h[0], h[1])
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		require.Equal(t, http.StatusForbidden, rec.Code, "%s: %s", h[0], h[1])
	}
	require.Empty(t, f.signed, "nothing paid")
}

// A failed ledger write must stop the send before the broadcast.
func TestRedteam_NoBroadcastWithoutLedger(t *testing.T) {
	f := newFake()
	p, _ := newPayer(t, f, limits{})
	p.ledger.path = filepath.Join(t.TempDir(), "missing-dir", "ledger.jsonl")
	_, err := p.send(context.Background(), outs(addr32("miner-a"), 100), "")
	require.Error(t, err)
	require.Empty(t, f.sent)
}

// An unanswered broadcast is reported with the txid and the retry is
// answered from the ledger (sound; kept as a regression check).
func TestRedteam_AmbiguousBroadcastRetryDoesNotResign(t *testing.T) {
	f := newFake()
	p, c := newPayer(t, f, limits{})
	a := addr32("miner-a")
	f.bcastErr = errors.New("context deadline exceeded")
	_, err := p.send(context.Background(), outs(a, 100), "")
	require.Error(t, err)
	f.bcastErr = nil
	c.t = c.t.Add(45 * time.Minute) // past the window, chain stalled
	_, err = p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	require.Len(t, f.signed, 1)
}
