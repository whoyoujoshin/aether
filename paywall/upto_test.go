package paywall

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

func TestUptoOffByDefaultExactUnchanged(t *testing.T) {
	h := newExactHarness(t, true)
	resp := h.get(t, "")
	require.Equal(t, 402, resp.StatusCode)
	pr := paymentRequiredV2(t, resp)
	require.Len(t, pr.Accepts, 1)
	require.Equal(t, "exact", pr.Accepts[0].Scheme)
}

func TestUptoPaywallServesMeteredCalls(t *testing.T) {
	payTo := seller()
	grantee := sdk.AccAddress("collector___________").String()
	store, err := x402.OpenFileUptoStore("")
	require.NoError(t, err)
	now := time.Date(2026, 12, 25, 1, 0, 0, 0, time.UTC)
	exp := now.Add(24 * time.Hour)
	grants := func(string, string) (*wallet.SendGrant, error) {
		return &wallet.SendGrant{SpendLimit: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 100_000)), AllowList: []string{payTo}, Expiration: &exp}, nil
	}
	eng := NewUptoEngine("aether-testnet-1", payTo, "uaeth", grantee, math.NewInt(10_000), math.NewInt(100_000), store, grants, nil, nil, func() time.Time { return now }, time.Minute)
	p, err := New(Config{
		PayTo: payTo, Price: math.NewInt(10_000), Network: "aether-testnet-1",
		Lookup: func(string) (*wallet.TransactionDetail, error) { return nil, wallet.ErrTransactionNotFound },
		Now:    func() time.Time { return now },
		Exact:  &ExactConfig{Settler: &fakeSettler{}, Service: "weather"},
		Upto:   &UptoConfig{Engine: eng},
	})
	require.NoError(t, err)
	served := 0
	srv := httptest.NewServer(p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served++
		_, _ = w.Write([]byte("ok"))
	})))
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/meter")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, 402, resp.StatusCode)
	var pr x402.PaymentRequired
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentRequired), &pr))
	require.Equal(t, "exact", pr.Accepts[0].Scheme)
	require.Equal(t, "upto", pr.Accepts[1].Scheme)
	require.Equal(t, "100000", pr.Accepts[1].Extra["maxAmount"])

	sk, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	addr := sdk.AccAddress(sk.PubKey().Address()).String()
	host := srv.Listener.Addr().String()

	sign := func(nonce uint64, requestID string) string {
		pay := x402.UptoPayload{
			Account: addr, PubKey: base64.StdEncoding.EncodeToString(sk.PubKey().Bytes()),
			Amount: "10000", MaxAmount: "100000", Nonce: nonce,
			ValidAfter: now.Add(-time.Second).Unix(), Deadline: now.Add(60 * time.Second).Unix(),
			RequestID: requestID,
		}
		msg := x402.UptoSigningMessage(x402.UptoFields{
			Network: "cosmos:aether-testnet-1", PayTo: payTo, Asset: "uaeth",
			Amount: pay.Amount, MaxAmount: pay.MaxAmount, Nonce: nonce,
			ValidAfter: pay.ValidAfter, Deadline: pay.Deadline, RequestID: requestID,
			Host: host, Method: "GET", Path: "/meter",
		})
		sig, err := sk.Sign(msg)
		require.NoError(t, err)
		pay.Signature = base64.StdEncoding.EncodeToString(sig)
		raw, _ := json.Marshal(pay)
		hdr, err := EncodeHeader(x402.PaymentPayload{X402Version: 2, Accepted: pr.Accepts[1], Payload: raw})
		require.NoError(t, err)
		return hdr
	}

	for i := uint64(1); i <= 3; i++ {
		req, _ := http.NewRequest("GET", srv.URL+"/meter", nil)
		req.Header.Set(HeaderPaymentSignature, sign(i, "r"+string(rune('0'+i))))
		start := time.Now()
		got, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, _ := io.ReadAll(got.Body)
		got.Body.Close()
		require.Equal(t, 200, got.StatusCode, string(body))
		require.Less(t, time.Since(start), time.Second)
		var s x402.SettleResponse
		require.NoError(t, DecodeHeader(got.Header.Get(HeaderPaymentResponseV2), &s))
		require.True(t, s.Success)
		require.Equal(t, addr, s.Payer)
	}
	require.Equal(t, 3, served)

	// Replay of nonce 1 is refused.
	req, _ := http.NewRequest("GET", srv.URL+"/meter", nil)
	req.Header.Set(HeaderPaymentSignature, sign(1, "again"))
	got, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	got.Body.Close()
	require.Equal(t, 402, got.StatusCode)
	require.Equal(t, 3, served)
}
