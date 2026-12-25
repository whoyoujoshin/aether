package x402gateway

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/paywall/refunds"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

func TestRefundsOffByDefault(t *testing.T) {
	h := newHarness(t)
	resp, err := http.Post(h.srv.URL+"/x402/refund", "application/json", bytes.NewReader([]byte(`{}`)))
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
}

func TestGatewayRefund_PaysA5xxReceipt(t *testing.T) {
	sk, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	pub := sk.PubKey().(*mldsa.PubKey)
	payTo := sdk.AccAddress(pub.Address()).String()
	payer := sdk.AccAddress([]byte("buyer_______________")).String()
	lookup := &refundLookup{txs: map[string]*wallet.TransactionDetail{}}

	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "g.db"), bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	led, err := refunds.OpenLedger(filepath.Join(dir, "refunds.json"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = led.Close() })
	sender := &refunds.MockSender{}
	engine, err := refunds.New(refunds.Config{
		Enabled: true, PayTo: payTo, Network: "aether-1",
		MaxAmount: math.NewInt(50_000), Budget: math.NewInt(100_000),
		Mode: refunds.ModeAuto, Ledger: led, Lookup: lookup.lookup, Sender: sender,
	})
	require.NoError(t, err)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "broke", http.StatusBadGateway)
	}))
	t.Cleanup(up.Close)

	gw := NewServer(Config{
		PublicURL:    "http://gateway.test",
		AllowPrivate: true,
		Pay: PayConfig{
			ChainID: "aether-1",
			Lookup:  lookup.lookup,
			AETH:    refundSettler{},
		},
		Refunds: engine,
		Receipts: &paywall.ReceiptConfig{Sign: func(msg []byte) ([]byte, []byte, error) {
			sig, err := sk.Sign(msg)
			return sig, sk.PubKey().Bytes(), err
		}},
		ReceiptPayTo: payTo,
	}, store)
	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(srv.Close)

	apiKey := signInWith(t, srv, sk)
	body, _ := json.Marshal(EndpointInput{
		Slug: "refundme", Title: "Refund", UpstreamURL: up.URL, PayToAETH: payTo, PriceUAETH: 10_000, Kind: KindHTTP,
	})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/endpoints", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode, string(got))

	paid, err := http.Get(srv.URL + "/g/refundme/")
	require.NoError(t, err)
	var pr paywall.PaymentRequired
	require.NoError(t, json.NewDecoder(paid.Body).Decode(&pr))
	paid.Body.Close()
	require.NotEmpty(t, pr.Accepts)
	inv := pr.Accepts[0].Extra.Invoice
	hash := fmt.Sprintf("%064X", time.Now().UnixNano())
	lookup.txs[hash] = &wallet.TransactionDetail{
		Hash: hash, Memo: paywall.MemoFor(inv),
		Transfers: []wallet.Transfer{{From: payer, To: payTo, Amount: "10000uaeth"}},
	}
	preq, _ := http.NewRequest(http.MethodGet, srv.URL+"/g/refundme/", nil)
	proof, err := paywall.EncodeMemoPayment("aether-1", inv, hash)
	require.NoError(t, err)
	preq.Header.Set(paywall.HeaderPayment, proof)
	paid, err = http.DefaultClient.Do(preq)
	require.NoError(t, err)
	_, _ = io.ReadAll(paid.Body)
	paid.Body.Close()
	require.Equal(t, http.StatusBadGateway, paid.StatusCode)
	header := paid.Header.Get(paywall.HeaderReceipt)
	require.NotEmpty(t, header, "receipts on: the 5xx carries a receipt")

	refundBody, _ := json.Marshal(map[string]string{"receipt": header})
	rresp, err := http.Post(srv.URL+"/x402/refund", "application/json", bytes.NewReader(refundBody))
	require.NoError(t, err)
	defer rresp.Body.Close()
	var out refunds.Result
	require.NoError(t, json.NewDecoder(rresp.Body).Decode(&out))
	require.Equal(t, http.StatusOK, rresp.StatusCode, out.Message)
	require.True(t, out.OK, out.Message)
	require.Equal(t, refunds.StatusPaid, out.Status)
	require.Equal(t, 1, sender.Count())
}

type refundLookup struct {
	txs map[string]*wallet.TransactionDetail
}

func (l *refundLookup) lookup(hash string) (*wallet.TransactionDetail, error) {
	if d := l.txs[hash]; d != nil {
		return d, nil
	}
	return nil, fmt.Errorf("%w: %s", wallet.ErrTransactionNotFound, hash)
}

type refundSettler struct{}

func (refundSettler) Settle(ctx context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) x402.SettleResponse {
	return x402.SettleResponse{Success: false, ErrorReason: "unused"}
}

func signInWith(t *testing.T, srv *httptest.Server, priv *mldsa.PrivKey) string {
	t.Helper()
	pub := priv.PubKey().(*mldsa.PubKey)
	address := sdk.AccAddress(pub.Address()).String()
	post := func(path string, body any) *http.Response {
		b, err := json.Marshal(body)
		require.NoError(t, err)
		resp, err := http.Post(srv.URL+path, "application/json", bytes.NewReader(b))
		require.NoError(t, err)
		return resp
	}
	resp := post("/api/v1/auth/challenge", map[string]string{"address": address})
	var ch struct {
		Nonce   string `json:"nonce"`
		Message string `json:"message"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&ch))
	resp.Body.Close()
	sig, err := priv.Sign([]byte(ch.Message))
	require.NoError(t, err)
	resp = post("/api/v1/auth/verify", map[string]string{
		"address": address, "nonce": ch.Nonce,
		"publicKey": hex.EncodeToString(pub.Bytes()),
		"signature": hex.EncodeToString(sig),
	})
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var out struct {
		APIKey string `json:"apiKey"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	require.NotEmpty(t, out.APIKey)
	return out.APIKey
}
