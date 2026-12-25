package paywall

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa65"
	"github.com/whoyoujoshin/aether/x402"
)

func specSeedKey(t *testing.T) *mldsa65.PrivateKey {
	t.Helper()
	seed, err := hex.DecodeString("000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	require.NoError(t, err)
	k, err := mldsa65.FromSeed(seed)
	require.NoError(t, err)
	return k
}

func TestOfferReceipt_SpecAppendixAVector(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "offer-receipt-vectors.json"))
	require.NoError(t, err)
	var v struct {
		Spec struct {
			JWK     json.RawMessage `json:"jwk"`
			Receipt JWSArtifact     `json:"receipt"`
		} `json:"specAppendixA"`
	}
	require.NoError(t, json.Unmarshal(raw, &v))
	pub, err := mldsa65.ParseJWK(v.Spec.JWK)
	require.NoError(t, err)
	parsed, rec, err := VerifyOfferReceipt(v.Spec.Receipt.Signature, pub)
	require.NoError(t, err)
	require.Equal(t, "ML-DSA-65", parsed.Alg)
	require.Equal(t, "eip155:8453", rec.Network)
	require.Equal(t, int64(1703123456), rec.IssuedAt)

	rep := AssessAnyBytes(context.Background(), mustJSON(t, v.Spec.Receipt), AssessOptions{Pub: pub})
	require.True(t, rep.Valid, rep.Problem)
	require.Equal(t, "x402-offer-receipt", rep.Format)
}

func TestOfferReceipt_SignVerifyOfferAndReceipt(t *testing.T) {
	k := specSeedKey(t)
	cfg := &OfferReceiptConfig{Key: k, Kid: "did:web:api.example.com#key-1"}
	offer, err := SignOffer(cfg, OfferPayload{
		ResourceURL: "https://api.example.com/premium-data", Scheme: "exact",
		Network: "cosmos:aether-1", Asset: "uaeth", PayTo: "aether1pay", Amount: "10000",
		ValidUntil: 1703123516,
	}, 0)
	require.NoError(t, err)
	_, got, err := VerifyOffer(offer.Signature, k.Public())
	require.NoError(t, err)
	require.Equal(t, "10000", got.Amount)
	require.Equal(t, "cosmos:aether-1", got.Network)

	rec, err := SignOfferReceipt(cfg, OfferReceiptPayload{
		Network: "cosmos:aether-1", ResourceURL: "https://api.example.com/premium-data",
		Payer: "aether1buyer", IssuedAt: 1703123456, Transaction: "ABC",
	})
	require.NoError(t, err)
	_, payload, err := VerifyOfferReceipt(rec.Signature, nil)
	require.NoError(t, err)
	require.Equal(t, "ABC", payload.Transaction)
}

func TestOfferReceipt_RejectsWrongAlgTruncatedAndMalleated(t *testing.T) {
	k := specSeedKey(t)
	cfg := &OfferReceiptConfig{Key: k}
	rec, err := SignOfferReceipt(cfg, OfferReceiptPayload{
		Network: "cosmos:aether-1", ResourceURL: "https://example.test/x",
		Payer: "aether1buyer", IssuedAt: 10, Transaction: "TX",
	})
	require.NoError(t, err)

	parts := strings.Split(rec.Signature, ".")
	header := map[string]any{"alg": "ML-DSA-44", "kid": cfg.kid(), "jwk": k.Public().JWK()}
	hb, err := jcs(header)
	require.NoError(t, err)
	wrongAlg := base64.RawURLEncoding.EncodeToString(hb) + "." + parts[1] + "." + parts[2]
	_, _, err = VerifyOfferReceipt(wrongAlg, nil)
	require.ErrorContains(t, err, "ML-DSA-65")

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	require.NoError(t, err)
	truncated := parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(sig[:100])
	_, _, err = VerifyOfferReceipt(truncated, nil)
	require.ErrorContains(t, err, "signature is")

	sig[0] ^= 0xff
	malleated := parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(sig)
	_, _, err = VerifyOfferReceipt(malleated, nil)
	require.ErrorContains(t, err, "bad signature")

	// Payload bytes changed after signing: amount-equivalent field.
	payload := map[string]any{"version": 1, "network": "cosmos:aether-1", "resourceUrl": "https://example.test/x", "payer": "aether1other", "issuedAt": 10, "transaction": "TX"}
	pb, err := jcs(payload)
	require.NoError(t, err)
	swapped := parts[0] + "." + base64.RawURLEncoding.EncodeToString(pb) + "." + parts[2]
	_, _, err = VerifyOfferReceipt(swapped, nil)
	require.ErrorContains(t, err, "bad signature")
}

func TestOfferReceipt_PaywallIssuesAlongsideMLDSA44(t *testing.T) {
	k := specSeedKey(t)
	h := newReceiptHarness(t, payeeSigns)
	// Rebuild with both receipt formats.
	h.srv.Close()
	led, err := NewFileLedger("")
	require.NoError(t, err)
	p, err := New(Config{
		PayTo: h.payee.address, Price: math.NewInt(10_000), Network: "aether-testnet-1",
		Lookup: h.ledger.lookup, Now: func() time.Time { return h.now },
		Prepaid:       &PrepaidConfig{Ledger: led, Service: "weather", MinDeposit: math.NewInt(30_000)},
		Receipts:      payeeSigns(h.payee),
		OfferReceipts: &OfferReceiptConfig{Key: k, Authorize: h.payee.sign},
		PublicURL:     "https://seller.example/svc/weather",
	})
	require.NoError(t, err)
	h.srv = newPaywallServer(t, h, p)

	resp, err := http.Get(h.srv.URL + "/forecast")
	require.NoError(t, err)
	var pr PaymentRequired
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&pr))
	resp.Body.Close()
	require.NotNil(t, pr.Extensions[OfferReceiptExtension])

	resp, body, hash := h.payMemo("/forecast", `{"city":"oslo"}`)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "sunny", body)

	aether, err := DecodeReceipt(resp.Header.Get(HeaderReceipt))
	require.NoError(t, err)
	require.NoError(t, aether.Verify())

	var settled SettlementResponse
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentResponse), &settled))
	require.NotNil(t, settled.Extensions[OfferReceiptExtension])
	raw, _ := json.Marshal(settled)
	rep := AssessAnyBytes(context.Background(), raw, AssessOptions{})
	require.True(t, rep.Valid, rep.Problem)
	require.Equal(t, "receipt", rep.Kind)
	require.Equal(t, hash, rep.Payment)
	require.Equal(t, "cosmos:aether-testnet-1", rep.Network)

	authHeader := resp.Header.Get(HeaderOfferReceiptKey)
	require.NotEmpty(t, authHeader)
	var auth OfferReceiptAuthorization
	require.NoError(t, DecodeHeader(authHeader, &auth))
	rep = AssessAnyBytes(context.Background(), raw, AssessOptions{Authorization: &auth, PayTo: h.payee.address, Now: h.now.Unix()})
	require.True(t, rep.Valid, rep.Problem)
	require.Equal(t, "payee-address", rep.Authorized)
}

func TestOfferReceipt_OffByDefaultAndNoReceiptOn5xx(t *testing.T) {
	h := newReceiptHarness(t, payeeSigns)
	resp, _, _ := h.payMemo("/forecast", "")
	require.Empty(t, resp.Header.Get(HeaderOfferReceiptKey))
	var settled SettlementResponse
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentResponse), &settled))
	require.Nil(t, settled.Extensions)

	k := specSeedKey(t)
	h.srv.Close()
	p, err := New(Config{
		PayTo: h.payee.address, Price: math.NewInt(10_000), Network: "aether-testnet-1",
		Lookup: h.ledger.lookup, Now: func() time.Time { return h.now },
		Receipts: payeeSigns(h.payee), OfferReceipts: &OfferReceiptConfig{Key: k},
	})
	require.NoError(t, err)
	h.srv = newPaywallServer(t, h, p)
	h.status = http.StatusBadGateway
	resp, _, _ = h.payMemo("/forecast", "")
	require.Equal(t, http.StatusBadGateway, resp.StatusCode)
	require.NotEmpty(t, resp.Header.Get(HeaderReceipt), "Aether ML-DSA-44 receipt still covers a 5xx")
	var failed SettlementResponse
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentResponse), &failed))
	require.Nil(t, failed.Extensions, "x402 receipts are issued only on success")
}

func TestOfferReceipt_AetherReceiptIsNotAnOfferReceipt(t *testing.T) {
	h := newReceiptHarness(t, payeeSigns)
	resp, _, _ := h.payMemo("/x", "")
	r, err := DecodeReceipt(resp.Header.Get(HeaderReceipt))
	require.NoError(t, err)
	rep := AssessAnyBytes(context.Background(), mustJSON(t, r), AssessOptions{})
	require.True(t, rep.Valid, rep.Problem)
	require.Equal(t, "aether-mldsa44", rep.Format)

	_, _, err = VerifyOfferReceipt(r.Signature, nil)
	require.Error(t, err)
}

func TestCAIP2Network(t *testing.T) {
	require.Equal(t, "cosmos:aether-1", CAIP2Network("aether-1"))
	require.Equal(t, x402.NetworkBase, CAIP2Network(x402.NetworkBase))
}

func newPaywallServer(t *testing.T, h *receiptHarness, p *Paywall) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.status != 200 {
			w.WriteHeader(h.status)
		}
		fmt.Fprint(w, h.body)
	})))
	t.Cleanup(srv.Close)
	return srv
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	bz, err := json.Marshal(v)
	require.NoError(t, err)
	return bz
}
