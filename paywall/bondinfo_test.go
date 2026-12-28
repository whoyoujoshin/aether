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
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// bondPaywall is a paywall offering aether-memo, exact on Aether and USDC
// on Base, stating info (nil: --bond-info off).
func bondPaywall(t *testing.T, info func() *BondInfo) (*Paywall, *fakeSettler, *httptest.Server) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ledger := &fakeLedger{txs: map[string]*wallet.TransactionDetail{}}
	settler := &fakeSettler{}
	p, err := New(Config{
		PayTo: seller(), Price: math.NewInt(500), Network: "aether-1", Description: "weather",
		Secret: []byte("fixed-secret-so-invoices-compare"), Lookup: ledger.lookup, Now: func() time.Time { return now },
		Exact:    &ExactConfig{Settler: settler, Service: "weather"},
		EVM:      &EVMConfig{Network: x402.NetworkBase, PayTo: evmPayee, Price: math.NewInt(1000), Facilitator: &fakeEVMFacilitator{now: func() time.Time { return now }, used: map[string]bool{}}},
		BondInfo: info,
	})
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.Handle(ManifestPath, p.ManifestHandler("Weather", "weather"))
	mux.Handle("/", p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("sunny")) })))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return p, settler, srv
}

func get402(t *testing.T, srv *httptest.Server) (body []byte, header x402.PaymentRequired, rawHeader string) {
	resp, err := http.Get(srv.URL + "/weather")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	body, _ = io.ReadAll(resp.Body)
	rawHeader = resp.Header.Get(HeaderPaymentRequired)
	require.NoError(t, DecodeHeader(rawHeader, &header))
	return body, header, rawHeader
}

func offerOn(t *testing.T, pr x402.PaymentRequired, evm bool) x402.PaymentRequirements {
	for _, a := range pr.Accepts {
		if x402.IsEVMNetwork(a.Network) == evm {
			return a
		}
	}
	t.Fatal("no such offer")
	return x402.PaymentRequirements{}
}

func TestBondInfo_InTheAetherOffersAndTheManifest(t *testing.T) {
	bonded := BondInfoOf(jobs.SellerBonds{
		Status: jobs.SellerBonded, Bonded: "25 AETH", Uaeth: "25000000", Covered: "20 AETH", CoveredUaeth: "20000000",
		Arbiters: []string{"aether1arb"}, Bonds: 2, LockedThrough: 1_800_000_000, Takes: 1, Taken: "2 AETH", TakenUaeth: "2000000",
	}, 1_798_459_200)
	_, _, srv := bondPaywall(t, func() *BondInfo { return bonded })
	body, pr, _ := get402(t, srv)

	const want = `{"status":"bonded","held":"25000000","denom":"uaeth","covered":"20000000","arbiters":["aether1arb"],"lockedThrough":1800000000,"takes":1,"taken":"2000000","asOf":1798459200}`

	// The v1 body's aether-memo offer.
	var v1 struct {
		Accepts []struct {
			Scheme string
			Extra  struct{ Aether json.RawMessage }
		}
	}
	require.NoError(t, json.Unmarshal(body, &v1))
	require.Equal(t, Scheme, v1.Accepts[0].Scheme)
	var a AetherExtra
	require.NoError(t, json.Unmarshal(v1.Accepts[0].Extra.Aether, &a))
	got, _ := json.Marshal(a.Bond)
	require.JSONEq(t, want, string(got))

	// The v2 header's exact offer on Aether.
	exact := offerOn(t, pr, false)
	got, _ = json.Marshal(exact.Extra[AetherExtraKey].(map[string]any)["bond"])
	require.JSONEq(t, want, string(got))
	require.Equal(t, "AETH", exact.Extra["symbol"], "the offer's other extra fields stay")

	// The manifest.
	resp, err := http.Get(srv.URL + ManifestPath)
	require.NoError(t, err)
	defer resp.Body.Close()
	var m Manifest
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&m))
	got, _ = json.Marshal(m.Bond)
	require.JSONEq(t, want, string(got))
}

// "no bond" is stated, not left out; an unknown reading states nothing.
func TestBondInfo_NoBondIsStatedUnknownIsNot(t *testing.T) {
	none := BondInfoOf(jobs.SellerBondsOf(nil, nil), 1_798_459_200)
	_, _, srv := bondPaywall(t, func() *BondInfo { return none })
	_, pr, _ := get402(t, srv)
	got, _ := json.Marshal(offerOn(t, pr, false).Extra[AetherExtraKey])
	require.JSONEq(t, `{"bond":{"status":"no bond","held":"0","denom":"uaeth","arbiters":[],"takes":0,"asOf":1798459200}}`, string(got))

	require.Nil(t, BondInfoOf(jobs.SellerBondsUnknown(), 1))
	_, _, unknown := bondPaywall(t, func() *BondInfo { return nil })
	body, pr, _ := get402(t, unknown)
	require.NotContains(t, offerOn(t, pr, false).Extra, AetherExtraKey)
	require.NotContains(t, string(body), `"aether"`)
}

// Stating bonds changes nothing else: the Base offer is byte for byte what
// it was (Coinbase's validator judges it), and with the flag off the 402
// and the manifest are byte for byte what they were.
func TestBondInfo_LeavesTheBaseOfferAndTheDefaultAlone(t *testing.T) {
	info := BondInfoOf(jobs.SellerBonds{Status: jobs.SellerBonded, Uaeth: "25000000", CoveredUaeth: "25000000", Arbiters: []string{"aether1arb"}, LockedThrough: 1_800_000_000}, 1_798_459_200)
	_, _, with := bondPaywall(t, func() *BondInfo { return info })
	_, _, without := bondPaywall(t, nil)
	_, prWith, _ := get402(t, with)
	_, prWithout, _ := get402(t, without)

	baseWith, _ := json.Marshal(offerOn(t, prWith, true))
	baseWithout, _ := json.Marshal(offerOn(t, prWithout, true))
	require.Equal(t, string(baseWithout), string(baseWith))
	require.NotContains(t, string(baseWith), AetherExtraKey)
	require.True(t, x402.IsEVMNetwork(prWith.Accepts[0].Network), "the Base offer is still first")
	require.Equal(t, len(prWithout.Accepts), len(prWith.Accepts))

	// Off: no "aether" anywhere, and the exact offer is its settle-side
	// requirement exactly.
	bodyOff, _, rawOff := get402(t, without)
	require.NotContains(t, string(bodyOff), `"aether"`)
	decoded, _ := base64.StdEncoding.DecodeString(rawOff)
	require.NotContains(t, string(decoded), `"aether"`)
	resp, err := http.Get(without.URL + ManifestPath)
	require.NoError(t, err)
	defer resp.Body.Close()
	mbz, _ := io.ReadAll(resp.Body)
	require.NotContains(t, string(mbz), `"bond"`)
}

// A payment is settled against the requirement without the bond info, so
// a refresh between the 402 and the payment changes no settlement, and a
// client that echoes the offer (extra.aether and all) is still served.
func TestBondInfo_IsNotPartOfWhatAPaymentSettlesAgainst(t *testing.T) {
	info := BondInfoOf(jobs.SellerBonds{Status: jobs.SellerBonded, Uaeth: "25000000", CoveredUaeth: "25000000", Arbiters: []string{"aether1arb"}, LockedThrough: 1_800_000_000}, 1_798_459_200)
	_, settler, srv := bondPaywall(t, func() *BondInfo { return info })
	_, pr, _ := get402(t, srv)
	offer := offerOn(t, pr, false)
	require.Contains(t, offer.Extra, AetherExtraKey)

	pl, _ := json.Marshal(x402.ExactPayload{Transaction: base64.StdEncoding.EncodeToString([]byte("tx-bytes"))})
	sig, _ := EncodeHeader(x402.PaymentPayload{X402Version: 2, Accepted: offer, Payload: pl})
	hash := x402.TxHash([]byte("tx-bytes"))
	settler.set(x402.SettleResponse{Success: true, Payer: "aether1buyer", Transaction: hash, Network: offer.Network})

	// The bond changes before the buyer pays.
	info = BondInfoOf(jobs.SellerBondsOf(nil, nil), 1_798_459_500)
	req, _ := http.NewRequest("GET", srv.URL+"/weather", nil)
	req.Header.Set(HeaderPaymentSignature, sig)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, 1, settler.calls)
	require.NotContains(t, settler.got.Extra, AetherExtraKey, "settled against the requirement itself")
	require.Equal(t, ExactSettlementID("weather", hash), settler.got.Extra[x402.SettlementIDKey])
}
