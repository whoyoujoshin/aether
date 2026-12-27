package paywall

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x402"
)

// a3PendingEVM verifies an authorization as valid while its settlement
// hasn't confirmed, and answers every settle "pending".
type a3PendingEVM struct{}

func (a3PendingEVM) Verify(_ context.Context, p x402.PaymentPayload, _ x402.PaymentRequirements) (x402.VerifyResponse, error) {
	var ep x402.EVMExactPayload
	_ = json.Unmarshal(p.Payload, &ep)
	return x402.VerifyResponse{IsValid: true, Payer: ep.Authorization.From}, nil
}

func (a3PendingEVM) Settle(_ context.Context, _ x402.PaymentPayload, req x402.PaymentRequirements) (x402.SettleResponse, error) {
	return x402.SettleResponse{ErrorReason: x402.SettlementPending, Transaction: "0x" + strings.Repeat("ab", 32), Network: req.Network}, nil
}

// GW-4 in the paywall as cmd/paywall runs it without --settlement-claims:
// served authorizations are remembered in the in-memory store, which
// prunes what is past its until at most once a minute. A validBefore near
// the top of int64 made that until wrap into the past.
func TestAudit3_FarFutureValidBeforeIsNotForgottenByThePaywall(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	clock := now
	store := NewMemoryStore()
	store.now = func() time.Time { return clock }
	served := 0
	p, err := New(Config{
		PayTo: seller(), Price: math.NewInt(500), Network: "aether-1",
		Lookup: a3Ledger().lookup, Now: func() time.Time { return now }, Store: store,
		EVM: &EVMConfig{Network: x402.NetworkBaseSepolia, PayTo: evmPayee, Price: math.NewInt(1000), Facilitator: a3PendingEVM{}},
	})
	require.NoError(t, err)
	srv := httptest.NewServer(p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served++
		_, _ = w.Write([]byte("ok"))
	})))
	t.Cleanup(srv.Close)
	req := p.evmRequirement()
	b, _ := hex.DecodeString(strings.Repeat("11", 32))
	key := secp256k1.PrivKeyFromBytes(b)
	asset, _ := x402.EVMUSDC(req.Network)

	for i, validBefore := range []string{
		"9223372036854775807", "9223372036854772208", "9223372036854772207",
		"9223371974719179007", "9223371974719179008", "9223371974719175407",
		"4611686018427387904", "253402300800",
	} {
		t.Run("validBefore "+validBefore, func(t *testing.T) {
			a := x402.EVMAuthorization{
				From: x402.EVMAddress(key.PubKey()), To: req.PayTo, Value: req.Amount,
				ValidAfter: "0", ValidBefore: validBefore, Nonce: "0x" + strings.Repeat(fmt.Sprintf("%02x", i+1), 32),
			}
			sig, err := x402.SignEVMAuthorization(key, asset, a)
			require.NoError(t, err)
			bz, _ := json.Marshal(x402.EVMExactPayload{Signature: sig, Authorization: a})
			header, _ := EncodeHeader(x402.PaymentPayload{X402Version: x402.Version, Accepted: req, Payload: bz})
			start, statuses := served, []int{}
			for n := 0; n < 3; n++ {
				r, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
				r.Header.Set(HeaderPaymentSignature, header)
				resp, err := http.DefaultClient.Do(r)
				require.NoError(t, err)
				resp.Body.Close()
				statuses = append(statuses, resp.StatusCode)
				clock = clock.Add(2 * time.Minute) // the store's next redeem prunes
			}
			require.Equal(t, 1, served-start, "one authorization with validBefore %s bought %d responses (answers %v)", validBefore, served-start, statuses)
		})
	}
}
