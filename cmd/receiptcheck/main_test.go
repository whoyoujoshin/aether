package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

func TestReceiptcheck_FailedSuccessAndTampered(t *testing.T) {
	failed := signedReceipt(t, http.StatusBadGateway)
	ok := signedReceipt(t, http.StatusOK)

	dir := t.TempDir()
	failedPath := filepath.Join(dir, "failed.json")
	okPath := filepath.Join(dir, "ok.json")
	tamperedPath := filepath.Join(dir, "tampered.json")
	writeJSON(t, failedPath, failed)
	writeJSON(t, okPath, ok)
	tampered := *failed
	tampered.Status = http.StatusOK
	writeJSON(t, tamperedPath, &tampered)

	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run([]string{"--json", failedPath}, nil, &stdout, &stderr), stderr.String())
	var failedRep paywall.ReceiptReport
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &failedRep))
	require.True(t, failedRep.Valid)
	require.True(t, failedRep.FailedPaidCall)
	require.Equal(t, http.StatusBadGateway, failedRep.Status)
	require.Equal(t, failed.Payment, failedRep.Payment)

	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 0, run([]string{okPath}, nil, &stdout, &stderr), stderr.String())
	require.Contains(t, stdout.String(), "valid: yes")
	require.Contains(t, stdout.String(), "failedPaidCall: false")
	require.Contains(t, stdout.String(), "status: 200")

	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 1, run([]string{"--json", tamperedPath}, nil, &stdout, &stderr), stderr.String())
	var bad paywall.ReceiptReport
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &bad))
	require.False(t, bad.Valid)
	require.False(t, bad.FailedPaidCall)
	require.Contains(t, bad.Problem, "bad signature")
}

func TestReceiptcheck_X402OfferReceipt(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "paywall", "testdata", "offer-receipt-vectors.json"))
	require.NoError(t, err)
	var v struct {
		Spec struct {
			JWK     json.RawMessage     `json:"jwk"`
			Receipt paywall.JWSArtifact `json:"receipt"`
		} `json:"specAppendixA"`
	}
	require.NoError(t, json.Unmarshal(raw, &v))
	dir := t.TempDir()
	path := filepath.Join(dir, "offer-receipt.json")
	jwkPath := filepath.Join(dir, "pub.jwk")
	writeJSON(t, path, v.Spec.Receipt)
	require.NoError(t, os.WriteFile(jwkPath, v.Spec.JWK, 0o644))

	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run([]string{"--json", "--pubkey", jwkPath, path}, nil, &stdout, &stderr), stderr.String())
	var rep paywall.ArtifactReport
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &rep))
	require.True(t, rep.Valid)
	require.Equal(t, "x402-offer-receipt", rep.Format)
	require.Equal(t, "ML-DSA-65", rep.Alg)
	require.Equal(t, "receipt", rep.Kind)
	require.Equal(t, "eip155:8453", rep.Network)

	tampered := v.Spec.Receipt
	parts := strings.Split(tampered.Signature, ".")
	require.Len(t, parts, 3)
	tampered.Signature = parts[0] + "." + parts[1] + "." + parts[2][:len(parts[2])-4] + "AAAA"
	badPath := filepath.Join(dir, "bad.json")
	writeJSON(t, badPath, tampered)
	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 1, run([]string{"--json", "--pubkey", jwkPath, badPath}, nil, &stdout, &stderr), stderr.String())
}

func TestReceiptcheck_HeaderFromStdin(t *testing.T) {
	r := signedReceipt(t, http.StatusBadGateway)
	header, err := paywall.EncodeHeader(r)
	require.NoError(t, err)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run([]string{"-"}, strings.NewReader(header), &stdout, &stderr), stderr.String())
	require.Contains(t, stdout.String(), "failedPaidCall: true")
}

func TestReceiptcheck_DisputeBundleRoundtrip(t *testing.T) {
	failed := signedReceipt(t, http.StatusBadGateway)
	ok := signedReceipt(t, http.StatusOK)
	dir := t.TempDir()
	failedPath := filepath.Join(dir, "failed.json")
	okPath := filepath.Join(dir, "ok.json")
	denialPath := filepath.Join(dir, "denial.json")
	writeJSON(t, failedPath, failed)
	writeJSON(t, okPath, ok)
	require.NoError(t, os.WriteFile(denialPath, []byte(`{"ok":false,"code":"budget_exhausted","message":"exhausted"}`), 0o644))

	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run([]string{"dispute-bundle", "--denial", denialPath, failedPath}, nil, &stdout, &stderr), stderr.String())
	bundlePath := filepath.Join(dir, "bundle.json")
	require.NoError(t, os.WriteFile(bundlePath, stdout.Bytes(), 0o644))

	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 0, run([]string{"verify-bundle", bundlePath}, nil, &stdout, &stderr), stderr.String())
	require.Contains(t, stdout.String(), "aether-x402-dispute/v1")
	require.Contains(t, stdout.String(), "budget_exhausted")

	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 1, run([]string{"dispute-bundle", okPath}, nil, &stdout, &stderr))
}

func signedReceipt(t *testing.T, status int) *paywall.Receipt {
	t.Helper()
	sk, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	payTo := sdk.AccAddress(sk.PubKey().Address()).String()
	payer := sdk.AccAddress([]byte("buyer_______________")).String()

	led := &memLookup{txs: map[string]*wallet.TransactionDetail{}}
	p, err := paywall.New(paywall.Config{
		PayTo: payTo, Price: math.NewInt(10_000), Network: "aether-1",
		Lookup: led.lookup, Now: time.Now,
		Receipts: &paywall.ReceiptConfig{Sign: func(msg []byte) ([]byte, []byte, error) {
			sig, err := sk.Sign(msg)
			return sig, sk.PubKey().Bytes(), err
		}},
	})
	require.NoError(t, err)
	srv := httptest.NewServer(p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if status != http.StatusOK {
			w.WriteHeader(status)
		}
		fmt.Fprint(w, "body")
	})))
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/weather")
	require.NoError(t, err)
	var pr paywall.PaymentRequired
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&pr))
	resp.Body.Close()
	inv := pr.Accepts[0].Extra.Invoice
	hash := fmt.Sprintf("TX%d", time.Now().UnixNano())
	led.txs[hash] = &wallet.TransactionDetail{
		Hash: hash, Memo: paywall.MemoFor(inv),
		Transfers: []wallet.Transfer{{From: payer, To: payTo, Amount: "10000uaeth"}},
	}
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/weather", nil)
	require.NoError(t, err)
	proof, err := paywall.EncodeMemoPayment("aether-1", inv, hash)
	require.NoError(t, err)
	req.Header.Set(paywall.HeaderPayment, proof)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	require.Equal(t, status, resp.StatusCode)
	rec, err := paywall.DecodeReceipt(resp.Header.Get(paywall.HeaderReceipt))
	require.NoError(t, err)
	return rec
}

type memLookup struct {
	txs map[string]*wallet.TransactionDetail
}

func (l *memLookup) lookup(hash string) (*wallet.TransactionDetail, error) {
	if d := l.txs[hash]; d != nil {
		return d, nil
	}
	return nil, fmt.Errorf("%w: %s", wallet.ErrTransactionNotFound, hash)
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	bz, err := json.Marshal(v)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, bz, 0o644))
}
