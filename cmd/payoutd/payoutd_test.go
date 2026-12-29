package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/wallet"
)

func TestMain(m *testing.M) {
	app.SetAddressPrefixes()
	os.Exit(m.Run())
}

func addr32(tag string) string {
	b := make([]byte, 32)
	copy(b, tag)
	return sdk.AccAddress(b).String()
}

func addr20(tag string) string {
	b := make([]byte, 20)
	copy(b, tag)
	return sdk.AccAddress(b).String()
}

// fakeChain is a node and key that remember what was signed and sent.
type fakeChain struct {
	mu        sync.Mutex
	addr      string
	tip       int64
	balance   math.Int
	committed uint64 // the node's sequence (committed transactions)
	signed    []fakeSigned
	sent      []string
	codes     []uint32 // CheckTx codes to answer, in order; 0 after they run out
	bcastErr  error
	included  map[string]*wallet.TransactionDetail
}

type fakeSigned struct {
	outs    []payout
	seq     uint64
	timeout uint64
	memo    string
}

func newFake() *fakeChain {
	return &fakeChain{addr: addr32("payout-account"), tip: 1000, balance: math.NewInt(1_000_000_000), included: map[string]*wallet.TransactionDetail{}}
}

func (f *fakeChain) Address() string { return f.addr }

func (f *fakeChain) Height(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tip, nil
}

func (f *fakeChain) Balance(context.Context) (math.Int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.balance, nil
}

func (f *fakeChain) Account(context.Context) (uint64, uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return 7, f.committed, nil
}

func (f *fakeChain) Sign(_ context.Context, outs []payout, _, seq, timeout uint64, memo string) (signedTx, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signed = append(f.signed, fakeSigned{outs: outs, seq: seq, timeout: timeout, memo: memo})
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d|%d|%v|%s", len(f.signed), seq, outs, memo)))
	return signedTx{Hash: strings.ToUpper(hex.EncodeToString(sum[:])), Fee: math.NewInt(40)}, nil
}

func (f *fakeChain) Broadcast(_ context.Context, tx signedTx) (uint32, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bcastErr != nil {
		return 0, "", f.bcastErr
	}
	f.sent = append(f.sent, tx.Hash)
	if len(f.codes) > 0 {
		c := f.codes[0]
		f.codes = f.codes[1:]
		if c != 0 {
			return c, fmt.Sprintf("refused with %d", c), nil
		}
	}
	return 0, "", nil
}

func (f *fakeChain) Tx(_ context.Context, hash string) (*wallet.TransactionDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.included[hash]; ok {
		return d, nil
	}
	return nil, fmt.Errorf("%w: %s", wallet.ErrTransactionNotFound, hash)
}

// include puts hash in a block at height with code.
func (f *fakeChain) include(hash string, height int64, code uint32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.included[hash] = &wallet.TransactionDetail{Hash: hash, Height: height, Code: code, Timestamp: "2026-12-29T12:00:00Z"}
	f.committed++
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newPayer(t *testing.T, f *fakeChain, l limits) (*payer, *clock) {
	t.Helper()
	led, err := openLedger(filepath.Join(t.TempDir(), "ledger.jsonl"))
	require.NoError(t, err)
	c := &clock{t: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)}
	if l.MaxRecipients == 0 {
		l.MaxRecipients = 200
	}
	if l.DedupeWindow == 0 {
		l.DedupeWindow = 30 * time.Minute
	}
	if l.TimeoutBlocks == 0 {
		l.TimeoutBlocks = 100
	}
	return &payer{chain: f, ledger: led, limits: l, now: c.now}, c
}

func outs(pairs ...any) []payout {
	var o []payout
	for i := 0; i < len(pairs); i += 2 {
		o = append(o, payout{Address: pairs[i].(string), Amount: math.NewInt(int64(pairs[i+1].(int)))})
	}
	return o
}

func code(t *testing.T, err error) int {
	t.Helper()
	var re *rpcError
	require.True(t, errors.As(err, &re), "want an rpcError, got %v", err)
	return re.Code
}

func TestParseCoins(t *testing.T) {
	for in, want := range map[string]int64{
		"1": 1_000_000, "0.000001": 1, "12.345678": 12_345_678, "1.50000000": 1_500_000, "1e-05": 10, "2E2": 200_000_000, " 3 ": 3_000_000,
	} {
		got, err := parseCoins(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got.Int64(), in)
	}
	for _, in := range []string{"0", "-1", "0.0000001", "1.23456789", "abc", "", "1/2", "1e30", "1e999999999", "0x10", ".5", "Infinity"} {
		_, err := parseCoins(in)
		require.Error(t, err, in)
	}
}

func TestFormatCoins(t *testing.T) {
	require.Equal(t, "0.000001", formatCoins(math.NewInt(1)))
	require.Equal(t, "12.345678", formatCoins(math.NewInt(12_345_678)))
	require.Equal(t, "-1.500000", formatCoins(math.NewInt(-1_500_000)))
	require.Equal(t, "0.000000", formatCoins(math.ZeroInt()))
}

func TestCheckAddress(t *testing.T) {
	require.NoError(t, checkAddress(addr32("miner")))
	require.ErrorContains(t, checkAddress(addr20("keplr")), "20-byte")
	require.ErrorContains(t, checkAddress(strings.ToUpper(addr32("miner"))), "lower case")
	require.ErrorContains(t, checkAddress("cosmos1qypqxpq9qcrsszg2pvxq6rs0zqg3yyc5lzv7xu"), "not an Aether one")
	require.Error(t, checkAddress("aether1nope"))
}

func TestSend_OneTransactionForAllRecipients(t *testing.T) {
	f := newFake()
	p, _ := newPayer(t, f, limits{})
	a, b := addr32("miner-a"), addr32("miner-b")
	txid, err := p.send(context.Background(), outs(a, 1_500_000, b, 250), "pool payout 42")
	require.NoError(t, err)
	require.Len(t, f.signed, 1)
	require.Equal(t, []string{txid}, f.sent)
	s := f.signed[0]
	require.Len(t, s.outs, 2)
	require.Equal(t, uint64(1100), s.timeout, "tip + timeout blocks")
	require.Equal(t, "pool payout 42", s.memo)
	e := p.ledger.byTx(txid)
	require.NotNil(t, e)
	require.Equal(t, "1500250", e.Total)
	require.Equal(t, statusSent, e.Status)
}

// A pool that retries a sendmany (its request timed out) must not pay
// twice: the same recipients, amounts and comment get the first txid.
func TestSend_RetryReturnsTheSameTransaction(t *testing.T) {
	f := newFake()
	p, c := newPayer(t, f, limits{})
	a, b := addr32("miner-a"), addr32("miner-b")
	first, err := p.send(context.Background(), outs(a, 100, b, 200), "round 7")
	require.NoError(t, err)
	c.t = c.t.Add(5 * time.Minute)
	again, err := p.send(context.Background(), outs(b, 200, a, 100), "round 7") // other order
	require.NoError(t, err)
	require.Equal(t, first, again)
	require.Len(t, f.sent, 1)

	// Another comment is another payout.
	other, err := p.send(context.Background(), outs(a, 100, b, 200), "round 8")
	require.NoError(t, err)
	require.NotEqual(t, first, other)
	require.Len(t, f.sent, 2)
}

func TestSend_RetryAfterTheWindowPaysAgain(t *testing.T) {
	f := newFake()
	p, c := newPayer(t, f, limits{DedupeWindow: 10 * time.Minute})
	a := addr32("miner-a")
	first, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	// The first is in a block: past the window the same batch is a new
	// payout. (One still waiting is never paid again; see the redteam tests.)
	f.include(first, 1001, 0)
	c.t = c.t.Add(11 * time.Minute)
	second, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	require.NotEqual(t, first, second)
}

// The ledger is on disk before the broadcast: a restarted helper still
// knows a send the node may have taken.
func TestSend_RetryAfterARestartReturnsTheSameTransaction(t *testing.T) {
	f := newFake()
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.jsonl")
	led, err := openLedger(path)
	require.NoError(t, err)
	c := &clock{t: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)}
	l := limits{MaxRecipients: 10, DedupeWindow: time.Hour, TimeoutBlocks: 100}
	p := &payer{chain: f, ledger: led, limits: l, now: c.now}
	a := addr32("miner-a")
	first, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)

	led2, err := openLedger(path)
	require.NoError(t, err)
	p2 := &payer{chain: f, ledger: led2, limits: l, now: c.now}
	again, err := p2.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	require.Equal(t, first, again)
	require.Len(t, f.sent, 1)
}

// A broadcast with no answer may still land: the retry gets its txid,
// and once it is past its timeout height without a block, a retry pays.
func TestSend_UnansweredBroadcastThenExpiry(t *testing.T) {
	f := newFake()
	p, _ := newPayer(t, f, limits{})
	a := addr32("miner-a")
	f.bcastErr = errors.New("connection reset")
	_, err := p.send(context.Background(), outs(a, 100), "")
	require.Error(t, err)
	require.Len(t, f.signed, 1)
	lost := f.signed[0]
	f.bcastErr = nil

	txid, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	require.Len(t, f.signed, 1, "the retry doesn't sign a second payment")
	require.Equal(t, uint64(1100), lost.timeout)

	f.tip = 1100 + expiryMargin + 1 // past the timeout, never included
	again, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	require.NotEqual(t, txid, again)
	require.Equal(t, statusExpired, p.ledger.byTx(txid).Status)
}

func TestSend_RefusedSendIsNotReturnedOnRetry(t *testing.T) {
	f := newFake()
	p, _ := newPayer(t, f, limits{})
	a := addr32("miner-a")
	f.codes = []uint32{13} // insufficient fee
	_, err := p.send(context.Background(), outs(a, 100), "")
	require.Equal(t, rpcWalletError, code(t, err))
	txid, err := p.send(context.Background(), outs(a, 100), "")
	require.NoError(t, err)
	require.Len(t, f.signed, 2)
	require.Equal(t, statusSent, p.ledger.byTx(txid).Status)
}

// Two sends before a block: the second goes at the next sequence, not
// the node's committed one; a sequence mismatch is retried once.
func TestSend_Sequences(t *testing.T) {
	f := newFake()
	p, _ := newPayer(t, f, limits{})
	_, err := p.send(context.Background(), outs(addr32("a"), 1), "")
	require.NoError(t, err)
	_, err = p.send(context.Background(), outs(addr32("b"), 1), "")
	require.NoError(t, err)
	require.Equal(t, uint64(0), f.signed[0].seq)
	require.Equal(t, uint64(1), f.signed[1].seq)

	f.codes = []uint32{32}
	_, err = p.send(context.Background(), outs(addr32("c"), 1), "")
	require.NoError(t, err)
	require.Len(t, f.signed, 4, "one refused by sequence, then signed again")
}

func TestSend_Caps(t *testing.T) {
	f := newFake()
	p, c := newPayer(t, f, limits{MaxPerSend: math.NewInt(1_000), MaxPerDay: math.NewInt(1_500), MaxRecipients: 2})
	a, b, d := addr32("a"), addr32("b"), addr32("d")

	_, err := p.send(context.Background(), outs(a, 1_001), "")
	require.Equal(t, rpcWalletError, code(t, err))
	_, err = p.send(context.Background(), outs(a, 1, b, 1, d, 1), "")
	require.Equal(t, rpcInvalidParameter, code(t, err))

	_, err = p.send(context.Background(), outs(a, 1_000), "")
	require.NoError(t, err)
	_, err = p.send(context.Background(), outs(b, 600), "")
	require.ErrorContains(t, err, "a day")
	_, err = p.send(context.Background(), outs(b, 500), "")
	require.NoError(t, err)

	c.t = c.t.Add(24 * time.Hour) // a new UTC day
	_, err = p.send(context.Background(), outs(b, 600), "")
	require.NoError(t, err)

	f.balance = math.NewInt(10)
	_, err = p.send(context.Background(), outs(d, 11), "")
	require.Equal(t, rpcInsufficientFunds, code(t, err))
}

func TestSend_RefusesBadRecipients(t *testing.T) {
	f := newFake()
	p, _ := newPayer(t, f, limits{})
	_, err := p.send(context.Background(), outs(addr20("keplr"), 1), "")
	require.Equal(t, rpcInvalidAddress, code(t, err))
	_, err = p.send(context.Background(), outs(f.addr, 1), "")
	require.Equal(t, rpcInvalidParameter, code(t, err))
	_, err = p.send(context.Background(), []payout{{Address: addr32("a"), Amount: math.NewInt(1)}, {Address: addr32("a"), Amount: math.NewInt(2)}}, "")
	require.ErrorContains(t, err, "duplicated")
	_, err = p.send(context.Background(), outs(addr32("a"), 1), strings.Repeat("x", 201))
	require.Equal(t, rpcInvalidParameter, code(t, err))
	require.Empty(t, f.signed)
}

func TestMultiSend(t *testing.T) {
	from, a, b := addr32("payout"), addr32("a"), addr32("b")
	msg := multiSend(from, outs(a, 5, b, 7))
	require.Len(t, msg.Inputs, 1)
	require.Equal(t, from, msg.Inputs[0].Address)
	require.Equal(t, "12uaeth", msg.Inputs[0].Coins.String())
	require.Len(t, msg.Outputs, 2)
	require.Equal(t, b, msg.Outputs[1].Address)
	require.Equal(t, "7uaeth", msg.Outputs[1].Coins.String())
}

func TestLedger_TornLastLineIsIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	led, err := openLedger(path)
	require.NoError(t, err)
	require.NoError(t, led.put(&entry{Key: "k", TxID: "AA", Total: "5", At: time.Now(), Status: statusSent}))
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, _ = fh.WriteString(`{"key":"k2","txid":"B`)
	fh.Close()
	led2, err := openLedger(path)
	require.NoError(t, err)
	require.NotNil(t, led2.byTx("AA"))
	require.Nil(t, led2.byTx("B"))
}

// --- the JSON-RPC over HTTP ---

func rpcCall(t *testing.T, srv http.Handler, auth bool, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	if auth {
		req.SetBasicAuth("pool", "correct-horse-battery")
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func newServer(t *testing.T, f *fakeChain) (*rpcServer, *payer) {
	p, _ := newPayer(t, f, limits{})
	return &rpcServer{payer: p, chainID: "aether-1", user: "pool", pass: "correct-horse-battery", timeout: time.Minute}, p
}

func TestRPC_NeedsAuth(t *testing.T) {
	srv, _ := newServer(t, newFake())
	code, _ := rpcCall(t, srv, false, `{"method":"getbalance","params":[],"id":1}`)
	require.Equal(t, http.StatusUnauthorized, code)
}

func TestRPC_SendManyAndGetTransaction(t *testing.T) {
	f := newFake()
	srv, _ := newServer(t, f)
	a, b := addr32("miner-a"), addr32("miner-b")
	body := fmt.Sprintf(`{"jsonrpc":"1.0","id":"payout","method":"sendmany","params":["",{"%s":1.25,"%s":"0.000300"},1,"block 99"]}`, a, b)
	status, out := rpcCall(t, srv, true, body)
	require.Equal(t, http.StatusOK, status, out)
	require.Nil(t, out["error"])
	txid := out["result"].(string)
	require.Len(t, f.signed, 1)
	require.Equal(t, int64(1_250_000), f.signed[0].outs[0].Amount.Int64()+f.signed[0].outs[1].Amount.Int64()-300)
	require.Equal(t, "payout", out["id"])

	_, out = rpcCall(t, srv, true, fmt.Sprintf(`{"method":"gettransaction","params":["%s"],"id":2}`, strings.ToLower(txid)))
	res := out["result"].(map[string]any)
	require.EqualValues(t, 0, res["confirmations"])
	require.EqualValues(t, -1.2503, res["amount"])
	require.EqualValues(t, -0.00004, res["fee"])
	require.Len(t, res["details"], 2)

	f.include(txid, 1000, 0)
	f.tip = 1005
	_, out = rpcCall(t, srv, true, fmt.Sprintf(`{"method":"gettransaction","params":["%s"],"id":3}`, txid))
	res = out["result"].(map[string]any)
	require.EqualValues(t, 6, res["confirmations"])
	require.EqualValues(t, 1000, res["blockheight"])
	require.Equal(t, statusConfirmed, res["aether_status"])
}

func TestRPC_ExactAmountsInAnswers(t *testing.T) {
	f := newFake()
	f.balance = math.NewInt(12_345_678)
	srv, _ := newServer(t, f)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"method":"getbalance","params":[],"id":1}`))
	req.SetBasicAuth("pool", "correct-horse-battery")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	require.Contains(t, rec.Body.String(), `"result":12.345678`)
}

func TestRPC_Errors(t *testing.T) {
	f := newFake()
	srv, _ := newServer(t, f)
	status, out := rpcCall(t, srv, true, `{"method":"dumpprivkey","params":["x"],"id":1}`)
	require.Equal(t, http.StatusNotFound, status)
	require.EqualValues(t, rpcMethodNotFound, out["error"].(map[string]any)["code"])

	status, out = rpcCall(t, srv, true, fmt.Sprintf(`{"method":"sendtoaddress","params":["%s",1],"id":1}`, addr20("keplr")))
	require.Equal(t, http.StatusInternalServerError, status)
	require.EqualValues(t, rpcInvalidAddress, out["error"].(map[string]any)["code"])

	_, out = rpcCall(t, srv, true, fmt.Sprintf(`{"method":"sendmany","params":["",{"%s":1},1,"",["%s"]],"id":1}`, addr32("a"), addr32("a")))
	require.Contains(t, out["error"].(map[string]any)["message"], "subtractfeefrom")

	_, out = rpcCall(t, srv, true, fmt.Sprintf(`{"method":"sendtoaddress","params":["%s",0.0000001],"id":1}`, addr32("a")))
	require.EqualValues(t, rpcTypeError, out["error"].(map[string]any)["code"])

	_, out = rpcCall(t, srv, true, `{"method":"gettransaction","params":["`+strings.Repeat("ab", 32)+`"],"id":1}`)
	require.EqualValues(t, rpcInvalidAddress, out["error"].(map[string]any)["code"])

	_, out = rpcCall(t, srv, true, `not json`)
	require.EqualValues(t, rpcParseError, out["error"].(map[string]any)["code"])
	require.Empty(t, f.signed)
}

func TestRPC_ValidateAddressAndBatch(t *testing.T) {
	f := newFake()
	srv, _ := newServer(t, f)
	body := fmt.Sprintf(`[{"method":"validateaddress","params":["%s"],"id":1},{"method":"validateaddress","params":["%s"],"id":2},{"method":"getblockcount","id":3}]`, addr32("a"), addr20("k"))
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.SetBasicAuth("pool", "correct-horse-battery")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var out []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Len(t, out, 3)
	require.Equal(t, true, out[0]["result"].(map[string]any)["isvalid"])
	require.Equal(t, false, out[1]["result"].(map[string]any)["isvalid"])
	require.EqualValues(t, 1000, out[2]["result"])
}

func TestCheckListenAndAuthFile(t *testing.T) {
	require.NoError(t, checkListen("127.0.0.1:8337", false))
	require.NoError(t, checkListen("localhost:8337", false))
	require.NoError(t, checkListen("[::1]:8337", false))
	require.Error(t, checkListen("0.0.0.0:8337", false))
	require.NoError(t, checkListen("0.0.0.0:8337", true))

	dir := t.TempDir()
	p := filepath.Join(dir, "auth")
	require.NoError(t, os.WriteFile(p, []byte("pool:correct-horse-battery\n"), 0o600))
	u, pw, err := readAuth(p)
	require.NoError(t, err)
	require.Equal(t, "pool", u)
	require.Equal(t, "correct-horse-battery", pw)
	require.NoError(t, os.Chmod(p, 0o644))
	_, _, err = readAuth(p)
	require.ErrorContains(t, err, "readable by others")
	require.NoError(t, os.WriteFile(p, []byte("pool:short"), 0o600))
	_, _, err = readAuth(p)
	require.Error(t, err)
}

var _ = bytes.NewReader
