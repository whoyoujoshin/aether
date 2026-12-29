package x402gateway

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

type countingEVM struct{ settled atomic.Int32 }

func (c *countingEVM) Verify(_ context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) (x402.VerifyResponse, error) {
	ep, reason := x402.CheckEVMExact(p, req, time.Now(), 0)
	return x402.VerifyResponse{IsValid: reason == "", InvalidReason: reason, Payer: ep.Authorization.From}, nil
}

func (c *countingEVM) Settle(_ context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) (x402.SettleResponse, error) {
	c.settled.Add(1)
	return x402.SettleResponse{Success: true, Transaction: "0x" + strings.Repeat("ab", 32), Network: req.Network}, nil
}

// A Base-only endpoint whose upstream starts work on a prefix of the body:
// the buyer promises a longer body than it sends and closes, the proxy
// answers 502, the gateway reads that as "failed, not charged", and the
// authorization is released: work done, nothing settled.
func TestRedteam_GatewayTruncatedBodyGetsWorkWithoutSettlement(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "g.db"), bytes.Repeat([]byte{5}, 32))
	require.NoError(t, err)
	defer store.Close()
	var work atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(io.LimitReader(r.Body, 4096))
		work.Add(1)
		select {
		case <-time.After(time.Second):
		case <-r.Context().Done():
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()
	fac := &countingEVM{}
	gw := NewServer(Config{AllowPrivate: true, Pay: PayConfig{ChainID: "aether-1", BaseNetwork: x402.NetworkBase, EVM: fac}}, store)
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()
	h := &harness{t: t, store: store, srv: srv, up: up}
	h.apiKey, h.payTo = h.signIn()
	const payee = "0x209693Bc6afc0C5328bA36FaF03C514EF312287C"
	require.NoError(t, store.SetPayToBase(mustAccountID(t, store, h.payTo), payee))
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "base", Title: "Base", UpstreamURL: up.URL, PayToAETH: h.payTo,
		PayToBase: payee, PriceUSDC: "0.001", Methods: []string{"POST"},
	})
	resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	req, _ := x402.EVMRequirement(x402.NetworkBase, payee, "1000", 120)
	kb, _ := hex.DecodeString(strings.Repeat("11", 32))
	pay, err := x402.SignEVMExact(secp256k1.PrivKeyFromBytes(kb), req, nil, time.Now())
	require.NoError(t, err)
	header, err := paywall.EncodeHeader(pay)
	require.NoError(t, err)

	u, _ := url.Parse(srv.URL)
	for i := 0; i < 3; i++ {
		conn, err := net.Dial("tcp", u.Host)
		require.NoError(t, err)
		payload := `{"hash":"aa"}`
		_, err = fmt.Fprintf(conn, "POST /g/base/ HTTP/1.1\r\nHost: %s\r\n%s: %s\r\nContent-Type: application/json\r\nContent-Length: 8192\r\n\r\n%s", u.Host, paywall.HeaderPaymentSignature, header, payload+strings.Repeat(" ", 4096-len(payload)))
		require.NoError(t, err)
		time.Sleep(300 * time.Millisecond)
		conn.Close()
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(1200 * time.Millisecond)
	require.EqualValues(t, work.Load(), fac.settled.Load(), "the upstream did its work %d times; %d payments were settled", work.Load(), fac.settled.Load())
}
