package paywall

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// svc3Chain is a node for the real x402.Facilitator and for the paywalls'
// Lookup: a broadcast transaction is in a block at once.
type svc3Chain struct {
	mu     sync.Mutex
	seq    uint64
	blocks map[string]*wallet.TransactionDetail
	next   *wallet.TransactionDetail // what the next broadcast lands as
}

func (c *svc3Chain) Account(context.Context, string) (uint64, uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return 7, c.seq, nil
}
func (c *svc3Chain) LatestHeight(context.Context) (int64, error)      { return 100, nil }
func (c *svc3Chain) Simulate(context.Context, []byte) (uint64, error) { return 100_000, nil }
func (c *svc3Chain) Broadcast(_ context.Context, b []byte) (string, uint32, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := x402.TxHash(b)
	if _, ok := c.blocks[h]; !ok {
		d := *c.next
		d.Hash = h
		c.blocks[h] = &d
		c.seq++
	}
	return h, 0, "", nil
}
func (c *svc3Chain) TxResult(_ context.Context, hash string) (bool, uint32, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.blocks[hash]
	return ok, 0, "", nil
}
func (c *svc3Chain) lookup(hash string) (*wallet.TransactionDetail, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d := c.blocks[hash]; d != nil {
		return d, nil
	}
	return nil, wallet.ErrTransactionNotFound
}

// One signed send, carrying paywall B's invoice memo, is settled by
// paywall A under the exact scheme (which never looks at the memo) and
// then presented to paywall B under the memo scheme (which never asks
// whether the transaction was an exact settlement): two paywalls with one
// payee and price (Tokyo's verify, pulse and miners) each serve it. The
// same works at a single paywall (exact, then memo with its own invoice).
func TestSVC3_OneSendServedByExactAndByMemo(t *testing.T) {
	const chainID = "aether-1"
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	chain := &svc3Chain{seq: 3, blocks: map[string]*wallet.TransactionDetail{}}
	claims := x402.NewMemoryClaims() // shared by A and B, as --settlement-claims is on one host
	served := map[string]int{}
	start := func(name string) *httptest.Server {
		fac := x402.NewFacilitator(chainID, chain)
		fac.Claims = claims
		fac.PollInterval = 10 * time.Millisecond
		p, err := New(Config{
			PayTo: seller(), Price: math.NewInt(500), Network: chainID,
			Lookup: chain.lookup, Now: func() time.Time { return now },
			Exact: &ExactConfig{Settler: fac, Service: name},
		})
		require.NoError(t, err)
		srv := httptest.NewServer(p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			served[name]++
			_, _ = w.Write([]byte(name))
		})))
		t.Cleanup(srv.Close)
		return srv
	}
	a, b := start("pulse"), start("miners")

	// B's invoice (the memo scheme's 402 body) and A's exact offer.
	resp, err := http.Get(b.URL + "/")
	require.NoError(t, err)
	var pr PaymentRequired
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&pr))
	resp.Body.Close()
	inv := pr.Accepts[0].Extra
	resp, err = http.Get(a.URL + "/")
	require.NoError(t, err)
	resp.Body.Close()
	var v2 x402.PaymentRequired
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentRequired), &v2))
	offer := v2.Accepts[0]

	// The buyer signs ONE send of the price to the payee, memo = B's invoice memo.
	reg := codectypes.NewInterfaceRegistry()
	mldsa.RegisterInterfaces(reg)
	w, err := wallet.NewWallet("svc3", "memory", t.TempDir(), codec.NewProtoCodec(reg))
	require.NoError(t, err)
	acc, _, err := w.CreateAccount("payer")
	require.NoError(t, err)
	signed, err := w.BuildAndSignMsgsTx("payer",
		[]sdk.Msg{&banktypes.MsgSend{FromAddress: acc.Address, ToAddress: seller(), Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500))}},
		wallet.TxParams{ChainID: chainID, AccountNumber: 7, Sequence: 3, GasLimit: 200_000,
			Fees: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 20)), Memo: inv.Memo})
	require.NoError(t, err)
	hash := x402.TxHash(signed.Bytes)
	chain.next = &wallet.TransactionDetail{Memo: inv.Memo, Timestamp: now.Format(time.RFC3339),
		Transfers: []wallet.Transfer{{From: acc.Address, To: seller(), Amount: "500uaeth"}}}

	// 1. Paywall A, exact: settled through the real facilitator and served.
	pl, _ := json.Marshal(x402.ExactPayload{Transaction: base64.StdEncoding.EncodeToString(signed.Bytes)})
	header, _ := EncodeHeader(x402.PaymentPayload{X402Version: x402.Version, Accepted: offer, Payload: pl})
	req, _ := http.NewRequest("GET", a.URL+"/", nil)
	req.Header.Set(HeaderPaymentSignature, header)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	t.Logf("paywall A answered the exact payment %d", resp.StatusCode)

	// 2. Paywall B, memo scheme: the same transaction, as the invoice's payment.
	memoProof, _ := EncodeMemoPayment(chainID, inv.Invoice, hash)
	req, _ = http.NewRequest("GET", b.URL+"/", nil)
	req.Header.Set(HeaderPayment, memoProof)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()

	require.LessOrEqual(t, served["pulse"]+served["miners"], 1,
		"one 500 uaeth send bought %d responses (pulse %d by exact, miners %d by memo; B answered %d)",
		served["pulse"]+served["miners"], served["pulse"], served["miners"], resp.StatusCode)
}
