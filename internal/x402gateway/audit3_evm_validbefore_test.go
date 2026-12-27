package x402gateway

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

const audit3BasePayee = "0x209693Bc6afc0C5328bA36FaF03C514EF312287C"

// audit3PendingEVM is a facilitator that verifies an authorization as
// valid for as long as its settlement hasn't confirmed, and answers every
// settle "pending" with a transaction: the window in which only the
// gateway's own record keeps one authorization to one response.
type audit3PendingEVM struct {
	mu     sync.Mutex
	settle int
}

func (f *audit3PendingEVM) Verify(_ context.Context, p x402.PaymentPayload, _ x402.PaymentRequirements) (x402.VerifyResponse, error) {
	var ep x402.EVMExactPayload
	_ = json.Unmarshal(p.Payload, &ep)
	return x402.VerifyResponse{IsValid: true, Payer: ep.Authorization.From}, nil
}

func (f *audit3PendingEVM) Settle(_ context.Context, _ x402.PaymentPayload, req x402.PaymentRequirements) (x402.SettleResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle++
	return x402.SettleResponse{ErrorReason: x402.SettlementPending, Transaction: "0x" + strings.Repeat("ab", 32), Network: req.Network}, nil
}

// audit3BasePayment is a correctly signed EIP-3009 authorization for req
// with this validBefore.
func audit3BasePayment(t *testing.T, req x402.PaymentRequirements, validBefore string, nonce byte) string {
	t.Helper()
	b, _ := hex.DecodeString(strings.Repeat("11", 32))
	key := secp256k1.PrivKeyFromBytes(b)
	asset, ok := x402.EVMUSDC(req.Network)
	require.True(t, ok)
	a := x402.EVMAuthorization{
		From: x402.EVMAddress(key.PubKey()), To: req.PayTo, Value: req.Amount,
		ValidAfter: "0", ValidBefore: validBefore,
		Nonce: "0x" + strings.Repeat(fmt.Sprintf("%02x", nonce), 32),
	}
	sig, err := x402.SignEVMAuthorization(key, asset, a)
	require.NoError(t, err)
	bz, err := json.Marshal(x402.EVMExactPayload{Signature: sig, Authorization: a})
	require.NoError(t, err)
	header, err := paywall.EncodeHeader(x402.PaymentPayload{X402Version: x402.Version, Accepted: req, Payload: bz})
	require.NoError(t, err)
	return header
}

// GW-4: time.Unix(validBefore, 0).Add(time.Hour) wraps for a validBefore
// near the top of int64, so the record that the authorization was served
// is stored already expired, and the gateway's store prunes it on the
// next redeem: the same authorization is served again and again while its
// settlement is pending. Both of the gateway's Base paths: an endpoint
// priced only in USDC (pay.go) and one priced in both (paywall/evm.go).
func TestAudit3_FarFutureValidBeforeIsNotForgotten(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "g.db"), bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	var mu sync.Mutex
	served := map[string]int{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		served[r.URL.Path]++
		mu.Unlock()
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(up.Close)
	fac := &audit3PendingEVM{}
	gw := NewServer(Config{
		AllowPrivate: true,
		Pay:          PayConfig{ChainID: "aether-1", BaseNetwork: x402.NetworkBase, AETH: okSettler{}, EVM: fac, Lookup: sandboxLookup},
	}, store)
	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(srv.Close)
	h := &harness{t: t, store: store, gw: gw, srv: srv, up: up}
	h.apiKey, h.payTo = h.signIn()
	require.NoError(t, store.SetPayToBase(mustAccountID(t, store, h.payTo), audit3BasePayee))
	for slug, aeth := range map[string]int64{"base": 0, "mixed": 25} {
		resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
			Slug: slug, Title: slug, UpstreamURL: up.URL + "/" + slug, PayToAETH: h.payTo, PriceUAETH: aeth,
			PayToBase: audit3BasePayee, PriceUSDC: "0.001", Methods: []string{"GET"},
		})
		resp.Body.Close()
		require.Equal(t, http.StatusCreated, resp.StatusCode)
	}
	req, err := x402.EVMRequirement(x402.NetworkBase, audit3BasePayee, "1000", 120)
	require.NoError(t, err)

	nonce := byte(0)
	for _, validBefore := range []string{
		"9223372036854775807", // 2^63-1
		"9223372036854775806",
		"9223372036854772208", // 2^63-3600
		"9223372036854772207", // 2^63-3601: + an hour is exactly the top
		"9223372036854772206",
		"9223371974719179007", // 2^63-1 less the seconds from year 1 to 1970: where time.Unix itself wraps
		"9223371974719179008",
		"9223371974719175407", // an hour under that: time.Unix holds it, Add(time.Hour) doesn't
		"4611686018427387904", // 2^62
		"253402300800",        // the year 10000
		"4102444800",          // 2100: the ordinary far future
	} {
		for _, slug := range []string{"base", "mixed"} {
			nonce++
			t.Run(slug+" validBefore "+validBefore, func(t *testing.T) {
				gw.facLimit = newLimiter()
				header := audit3BasePayment(t, req, validBefore, nonce)
				statuses := []int{}
				before := func() int {
					mu.Lock()
					defer mu.Unlock()
					return served["/"+slug]
				}()
				for i := 0; i < 3; i++ {
					r, _ := http.NewRequest(http.MethodGet, srv.URL+"/g/"+slug, nil)
					r.Header.Set(paywall.HeaderPaymentSignature, header)
					resp, err := http.DefaultClient.Do(r)
					require.NoError(t, err)
					resp.Body.Close()
					statuses = append(statuses, resp.StatusCode)
				}
				mu.Lock()
				got := served["/"+slug] - before
				mu.Unlock()
				require.Equal(t, 1, got, "one authorization with validBefore %s bought %d responses (answers %v)", validBefore, got, statuses)
				require.Equal(t, []int{http.StatusOK, http.StatusPaymentRequired, http.StatusPaymentRequired}, statuses)
			})
		}
	}
}
