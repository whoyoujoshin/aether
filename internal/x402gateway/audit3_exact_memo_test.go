package x402gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// audit3Chain is the node behind the real x402.Facilitator and the
// gateway's Lookup: a broadcast transaction is in a block at once, with
// the memo and transfer its own bytes carry.
type audit3Chain struct {
	mu     sync.Mutex
	seq    uint64
	blocks map[string]*wallet.TransactionDetail
	next   *wallet.TransactionDetail
}

func (c *audit3Chain) Account(context.Context, string) (uint64, uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return 7, c.seq, nil
}
func (c *audit3Chain) LatestHeight(context.Context) (int64, error)      { return 100, nil }
func (c *audit3Chain) Simulate(context.Context, []byte) (uint64, error) { return 100_000, nil }
func (c *audit3Chain) Broadcast(_ context.Context, b []byte) (string, uint32, string, error) {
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
func (c *audit3Chain) TxResult(_ context.Context, hash string) (bool, uint32, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.blocks[hash]
	return ok, 0, "", nil
}

// lookup answers as a node's GetTx does: the hash is hex, in either case.
func (c *audit3Chain) lookup(hash string) (*wallet.TransactionDetail, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d := c.blocks[strings.ToUpper(hash)]; d != nil {
		return d, nil
	}
	return nil, wallet.ErrTransactionNotFound
}

// land puts a transaction the buyer broadcast themselves in a block.
func (c *audit3Chain) land(txBytes []byte, d wallet.TransactionDetail) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := x402.TxHash(txBytes)
	d.Hash = h
	c.blocks[h] = &d
	c.seq++
	return h
}

// audit3Gateway is a gateway that settles for real: the exact scheme
// through x402.Facilitator, the memo scheme through the chain's Lookup.
type audit3Gateway struct {
	*harness
	chain *audit3Chain
	mu    sync.Mutex
	hits  map[string]int // upstream path → times served
	fail  map[string]int // upstream path → answer this status
	payer wallet.Account
	w     *wallet.Wallet
}

const audit3ChainID = "aether-1"

func newAudit3Gateway(t *testing.T) *audit3Gateway {
	t.Helper()
	g := &audit3Gateway{chain: &audit3Chain{seq: 3, blocks: map[string]*wallet.TransactionDetail{}}, hits: map[string]int{}, fail: map[string]int{}}
	store, err := OpenStore(filepath.Join(t.TempDir(), "g.db"), bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		status := g.fail[r.URL.Path]
		if status == 0 {
			g.hits[r.URL.Path]++
		}
		g.mu.Unlock()
		if status != 0 {
			http.Error(w, "upstream failed", status)
			return
		}
		_, _ = w.Write([]byte("served " + r.URL.Path))
	}))
	t.Cleanup(up.Close)
	fac := x402.NewFacilitator(audit3ChainID, g.chain)
	fac.PollInterval = 10 * time.Millisecond
	gw := NewServer(Config{
		PublicURL:    "http://gateway.test",
		AllowPrivate: true,
		Pay:          PayConfig{ChainID: audit3ChainID, AETH: fac, Lookup: g.chain.lookup, BaseNetwork: x402.NetworkBase},
	}, store)
	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(srv.Close)
	g.harness = &harness{t: t, store: store, gw: gw, srv: srv, up: up}
	g.apiKey, g.payTo = g.signIn()

	reg := codectypes.NewInterfaceRegistry()
	mldsa.RegisterInterfaces(reg)
	g.w, err = wallet.NewWallet("audit3", "memory", t.TempDir(), codec.NewProtoCodec(reg))
	require.NoError(t, err)
	acc, _, err := g.w.CreateAccount("payer")
	require.NoError(t, err)
	g.payer = acc
	return g
}

func (g *audit3Gateway) endpoint(slug string, price int64) {
	g.t.Helper()
	resp := g.do(http.MethodPost, "/api/v1/endpoints", g.apiKey, EndpointInput{
		Slug: slug, Title: slug, Kind: KindHTTP, UpstreamURL: g.up.URL + "/" + slug,
		Methods: []string{"GET"}, PayToAETH: g.payTo, PriceUAETH: price,
	})
	resp.Body.Close()
	require.Equal(g.t, http.StatusCreated, resp.StatusCode)
}

func (g *audit3Gateway) served(slug string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hits["/"+slug]
}

func (g *audit3Gateway) upstreamFails(slug string, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fail["/"+slug] = status
}

// challenge is an endpoint's 402: its memo-scheme invoice and its exact offer.
func (g *audit3Gateway) challenge(slug string) (paywall.Extra, x402.PaymentRequirements) {
	g.t.Helper()
	resp, err := http.Get(g.srv.URL + "/g/" + slug)
	require.NoError(g.t, err)
	defer resp.Body.Close()
	require.Equal(g.t, http.StatusPaymentRequired, resp.StatusCode)
	var pr paywall.PaymentRequired
	require.NoError(g.t, json.NewDecoder(resp.Body).Decode(&pr))
	var v2 x402.PaymentRequired
	require.NoError(g.t, paywall.DecodeHeader(resp.Header.Get(paywall.HeaderPaymentRequired), &v2))
	for _, a := range v2.Accepts {
		if a.Scheme == x402.SchemeExact && !x402.IsEVMNetwork(a.Network) {
			return pr.Accepts[0].Extra, a
		}
	}
	g.t.Fatal("no exact offer on Aether")
	return paywall.Extra{}, x402.PaymentRequirements{}
}

// sign is ONE real ML-DSA-signed MsgSend of amount to the seller, with memo.
func (g *audit3Gateway) sign(amount int64, memo string) (txBytes []byte, hash string) {
	g.t.Helper()
	g.chain.mu.Lock()
	seq := g.chain.seq
	g.chain.mu.Unlock()
	signed, err := g.w.BuildAndSignMsgsTx("payer",
		[]sdk.Msg{&banktypes.MsgSend{FromAddress: g.payer.Address, ToAddress: g.payTo, Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", amount))}},
		wallet.TxParams{ChainID: audit3ChainID, AccountNumber: 7, Sequence: seq, GasLimit: 200_000,
			Fees: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 20)), Memo: memo})
	require.NoError(g.t, err)
	g.chain.mu.Lock()
	g.chain.next = &wallet.TransactionDetail{Memo: memo, Timestamp: time.Now().UTC().Format(time.RFC3339),
		Transfers: []wallet.Transfer{{From: g.payer.Address, To: g.payTo, Amount: sdk.NewInt64Coin("uaeth", amount).String()}}}
	g.chain.mu.Unlock()
	return signed.Bytes, x402.TxHash(signed.Bytes)
}

func (g *audit3Gateway) payExact(slug string, offer x402.PaymentRequirements, txBytes []byte) int {
	g.t.Helper()
	pl, _ := json.Marshal(x402.ExactPayload{Transaction: base64.StdEncoding.EncodeToString(txBytes)})
	header, err := paywall.EncodeHeader(x402.PaymentPayload{X402Version: x402.Version, Accepted: offer, Payload: pl})
	require.NoError(g.t, err)
	req, _ := http.NewRequest(http.MethodGet, g.srv.URL+"/g/"+slug, nil)
	req.Header.Set(paywall.HeaderPaymentSignature, header)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(g.t, err)
	resp.Body.Close()
	return resp.StatusCode
}

func (g *audit3Gateway) payMemo(slug, invoice, hash string) int {
	g.t.Helper()
	proof, err := paywall.EncodeMemoPayment(audit3ChainID, invoice, hash)
	require.NoError(g.t, err)
	req, _ := http.NewRequest(http.MethodGet, g.srv.URL+"/g/"+slug, nil)
	req.Header.Set(paywall.HeaderPayment, proof)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(g.t, err)
	resp.Body.Close()
	return resp.StatusCode
}

// GW-1, one endpoint: one signed 25 uaeth send carrying the endpoint's
// own invoice memo is settled as an exact payment (the real facilitator
// doesn't look at the memo) and then presented under aether-memo.
func TestAudit3_OneSendServedAsExactAndAsMemo(t *testing.T) {
	g := newAudit3Gateway(t)
	g.endpoint("echo", 25)
	inv, offer := g.challenge("echo")
	tx, hash := g.sign(25, inv.Memo)

	exact := g.payExact("echo", offer, tx)
	if g.served("echo") == 0 {
		// The exact scheme refused the memo-carrying send: the buyer
		// broadcasts it themselves, as a memo-scheme payment is.
		g.chain.land(tx, *g.chain.next)
	}
	memo := g.payMemo("echo", inv.Invoice, hash)
	memoLower := g.payMemo("echo", inv.Invoice, strings.ToLower(hash))

	require.LessOrEqual(t, g.served("echo"), 1,
		"one 25 uaeth send bought %d responses (exact answered %d, memo %d, memo with a lower-case hash %d)",
		g.served("echo"), exact, memo, memoLower)
	require.Equal(t, 1, g.served("echo"), "the send must still buy one response")
}

// GW-1, two endpoints of one gateway: the expensive endpoint is paid as
// exact with a send carrying the cheap endpoint's invoice memo, and the
// same send is then the cheap endpoint's memo payment.
func TestAudit3_OneSendServedAcrossTwoEndpoints(t *testing.T) {
	g := newAudit3Gateway(t)
	g.endpoint("cheap", 25)
	g.endpoint("dear", 1000)
	inv, _ := g.challenge("cheap")
	_, offer := g.challenge("dear")
	tx, hash := g.sign(1000, inv.Memo)

	exact := g.payExact("dear", offer, tx)
	if g.served("dear") == 0 {
		g.chain.land(tx, *g.chain.next)
	}
	memo := g.payMemo("cheap", inv.Invoice, hash)

	total := g.served("dear") + g.served("cheap")
	require.LessOrEqual(t, total, 1,
		"one 1000 uaeth send bought %d responses (dear %d by exact, answered %d; cheap %d by memo, answered %d)",
		total, g.served("dear"), exact, g.served("cheap"), memo)
	require.Equal(t, 1, total, "the send must still buy one response")
}

// audit3Settler settles whatever it is shown: the facilitator's claims
// are the only other thing between one signed payment and two endpoints,
// and the gateway's own record must not depend on them.
type audit3Settler struct{}

func (audit3Settler) Settle(_ context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) x402.SettleResponse {
	var ep x402.ExactPayload
	_ = json.Unmarshal(p.Payload, &ep)
	bz, _ := base64.StdEncoding.DecodeString(ep.Transaction)
	return x402.SettleResponse{Success: true, Payer: "aether1payer", Transaction: x402.TxHash(bz), Network: req.Network, Amount: req.Amount}
}

// One exact payment shown to two endpoints with one payee and price: the
// endpoints' own keys (exact:<slug>:<hash>) differ, so only the record
// shared by all endpoints of the gateway makes it buy one response.
func TestAudit3_OneExactPaymentServedOnceAcrossEndpoints(t *testing.T) {
	g := newAudit3Gateway(t)
	g.gw.pay.AETH = audit3Settler{}
	g.endpoint("one", 25)
	g.endpoint("two", 25)
	_, offer := g.challenge("one")
	tx, _ := g.sign(25, "")

	first := g.payExact("one", offer, tx)
	second := g.payExact("two", offer, tx)
	total := g.served("one") + g.served("two")
	require.Equal(t, http.StatusOK, first)
	require.Equal(t, 1, total, "one 25 uaeth payment bought %d responses (one answered %d, two answered %d)", total, first, second)
	require.Equal(t, http.StatusPaymentRequired, second)
}

// An upstream failure gives the payment back at the gateway too: the
// retry is served, once.
func TestAudit3_GatewayUnservedExactPaymentCanBeRetried(t *testing.T) {
	g := newAudit3Gateway(t)
	g.endpoint("echo", 25)
	_, offer := g.challenge("echo")
	tx, _ := g.sign(25, "")

	g.upstreamFails("echo", http.StatusInternalServerError)
	require.Equal(t, http.StatusInternalServerError, g.payExact("echo", offer, tx))
	g.upstreamFails("echo", 0)
	require.Equal(t, http.StatusOK, g.payExact("echo", offer, tx))
	require.Equal(t, http.StatusPaymentRequired, g.payExact("echo", offer, tx))
	require.Equal(t, 1, g.served("echo"))
}

// The gateway's store never forgets a served transaction, whatever until
// it was given: a prune must not let the same send be served again.
func TestAudit3_GatewayStoreKeepsServedTxRecords(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "g.db"), bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	past := time.Now().Add(-time.Hour)
	require.True(t, store.Redeem("served-tx:ABCD", past))
	require.True(t, store.Redeem("evm:other", time.Now().Add(time.Hour))) // prunes on the way
	require.NoError(t, store.Prune(time.Now().Add(365*24*time.Hour), time.Hour))
	require.False(t, store.Redeem("served-tx:ABCD", past), "a served transaction's record was pruned")
}
