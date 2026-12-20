package paywall

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

const evmPayee = "0x209693Bc6afc0C5328bA36FaF03C514EF312287C"

// fakeEVMFacilitator checks payments as a facilitator would and settles
// each authorization once, as USDC's contract allows; settle can be made
// to refuse, stay pending or lose its answer.
type fakeEVMFacilitator struct {
	mu      sync.Mutex
	now     func() time.Time
	used    map[string]bool
	settled int
	verify  int
	refuse  string // settle's errorReason, if set
	pending bool
	lost    bool
	got     x402.PaymentPayload // the last payment it was shown
}

func (f *fakeEVMFacilitator) Verify(_ context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) (x402.VerifyResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verify++
	f.got = p
	ep, reason := x402.CheckEVMExact(p, req, f.now(), 0)
	if reason == "" && f.used[ep.Authorization.Nonce] {
		reason = "invalid_exact_evm_payload_authorization_used"
	}
	return x402.VerifyResponse{IsValid: reason == "", InvalidReason: reason, Payer: ep.Authorization.From}, nil
}

func (f *fakeEVMFacilitator) Settle(_ context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) (x402.SettleResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lost {
		return x402.SettleResponse{}, errors.New("connection reset")
	}
	ep, reason := x402.CheckEVMExact(p, req, f.now(), 0)
	if reason == "" && f.used[ep.Authorization.Nonce] {
		reason = "invalid_exact_evm_payload_authorization_used"
	}
	if reason == "" && f.refuse != "" {
		reason = f.refuse
	}
	if reason != "" {
		return x402.SettleResponse{ErrorReason: reason, Network: req.Network}, nil
	}
	f.used[ep.Authorization.Nonce] = true
	f.settled++
	tx := "0x" + strings.Repeat("ab", 32)
	if f.pending {
		return x402.SettleResponse{ErrorReason: x402.SettlementPending, Transaction: tx, Network: req.Network}, nil
	}
	return x402.SettleResponse{Success: true, Payer: ep.Authorization.From, Transaction: tx, Network: req.Network}, nil
}

type evmHarness struct {
	fac    *fakeEVMFacilitator
	srv    *httptest.Server
	now    time.Time
	served int
	status int // the upstream's status, if not 200
	key    *secp256k1.PrivateKey
	pw     *Paywall
}

func newEVMHarness(t *testing.T, exact bool, redeemed RedeemedStore) *evmHarness {
	b, _ := hex.DecodeString(strings.Repeat("11", 32))
	h := &evmHarness{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC), key: secp256k1.PrivKeyFromBytes(b)}
	h.fac = &fakeEVMFacilitator{now: func() time.Time { return h.now }, used: map[string]bool{}}
	ledger := &fakeLedger{txs: map[string]*wallet.TransactionDetail{}}
	cfg := Config{
		PayTo: seller(), Price: math.NewInt(500), Network: "aether-1",
		Description: "weather", Lookup: ledger.lookup, Now: func() time.Time { return h.now },
		EVM: &EVMConfig{Network: x402.NetworkBaseSepolia, PayTo: evmPayee, Price: math.NewInt(1000), Facilitator: h.fac, Redeemed: redeemed},
	}
	if exact {
		cfg.Exact = &ExactConfig{Settler: &fakeSettler{}, Service: "weather"}
	}
	p, err := New(cfg)
	require.NoError(t, err)
	h.pw = p
	h.srv = httptest.NewServer(p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.status != 0 {
			http.Error(w, "upstream broke", h.status)
			return
		}
		h.served++
		_, _ = w.Write([]byte(`{"weather":"sunny","payer":"` + Payer(w) + `"}`))
	})))
	t.Cleanup(h.srv.Close)
	return h
}

// required is the 402's PAYMENT-REQUIRED header.
func (h *evmHarness) required(t *testing.T) x402.PaymentRequired {
	resp, err := http.Get(h.srv.URL + "/weather")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	var pr x402.PaymentRequired
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentRequired), &pr))
	return pr
}

func (h *evmHarness) evmOffer(t *testing.T) x402.PaymentRequirements {
	for _, a := range h.required(t).Accepts {
		if x402.IsEVMNetwork(a.Network) {
			return a
		}
	}
	t.Fatal("no EVM offer in the 402")
	return x402.PaymentRequirements{}
}

func (h *evmHarness) sign(t *testing.T, req x402.PaymentRequirements) string {
	p, err := x402.SignEVMExact(h.key, req, nil, h.now)
	require.NoError(t, err)
	header, err := EncodeHeader(p)
	require.NoError(t, err)
	return header
}

func (h *evmHarness) pay(t *testing.T, header string) (*http.Response, string) {
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/weather", nil)
	req.Header.Set(HeaderPaymentSignature, header)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp, sb.String()
}

func TestEVMOfferBesideAether(t *testing.T) {
	h := newEVMHarness(t, true, nil)
	pr := h.required(t)
	require.Len(t, pr.Accepts, 2)
	// Base first: catalogs that list from a 402 judge the first offer.
	evm := pr.Accepts[0]
	require.Equal(t, "cosmos:aether-1", pr.Accepts[1].Network)
	require.Equal(t, x402.NetworkBaseSepolia, evm.Network)
	require.Equal(t, "1000", evm.Amount)
	require.Equal(t, "0x036CbD53842c5426634e7929541eC2318f3dCF7e", evm.Asset)
	require.Equal(t, evmPayee, evm.PayTo)
	require.Equal(t, "USDC", evm.Extra["name"])
	require.Equal(t, "2", evm.Extra["version"])

	m := h.pw.Manifest("Weather", "the weather")
	require.Contains(t, m.Schemes, x402.SchemeExact)
	require.Equal(t, []ManifestOffer{{Scheme: "exact", Network: x402.NetworkBaseSepolia, Asset: evm.Asset, PayTo: evmPayee, Price: "1000", Symbol: "USDC", PriceAmount: "0.001"}}, m.Offers)

	// Only the EVM offer, when the Aether exact scheme is off.
	only := newEVMHarness(t, false, nil)
	pr = only.required(t)
	require.Len(t, pr.Accepts, 1)
	require.Equal(t, x402.NetworkBaseSepolia, pr.Accepts[0].Network)
	require.Contains(t, only.pw.Manifest("Weather", "").Schemes, x402.SchemeExact)
}

func TestEVMPaymentServedOnceThenSettled(t *testing.T) {
	h := newEVMHarness(t, true, nil)
	header := h.sign(t, h.evmOffer(t))
	resp, body := h.pay(t, header)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, 1, h.served)
	require.Equal(t, 1, h.fac.settled)
	var s x402.SettleResponse
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentResponseV2), &s))
	require.True(t, s.Success)
	require.Equal(t, x402.NetworkBaseSepolia, s.Network)
	require.Equal(t, "1000", s.Amount)
	require.NotEmpty(t, s.Transaction)
	// The upstream saw the payer, lower-cased.
	require.Contains(t, body, strings.ToLower("0x19E7E376E7C213B7E7e7e46cc70A5dD086DAff2A"))

	// The same authorization buys nothing more.
	resp, _ = h.pay(t, header)
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	require.Equal(t, 1, h.served)
	require.Equal(t, 1, h.fac.settled)
}

func TestEVMFailedRequestIsNotCharged(t *testing.T) {
	h := newEVMHarness(t, true, nil)
	header := h.sign(t, h.evmOffer(t))
	h.status = http.StatusInternalServerError
	resp, _ := h.pay(t, header)
	require.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	require.Equal(t, 0, h.fac.settled)
	require.Empty(t, resp.Header.Get(HeaderPaymentResponseV2))

	// The upstream recovers: the same payment now buys the response.
	h.status = 0
	resp, body := h.pay(t, header)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, 1, h.fac.settled)
}

func TestEVMRefusedSettlementServesNothing(t *testing.T) {
	h := newEVMHarness(t, true, nil)
	header := h.sign(t, h.evmOffer(t))
	h.fac.refuse = x402.ReasonInsufficientFunds
	resp, body := h.pay(t, header)
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	require.NotContains(t, body, "sunny")
	require.Equal(t, 1, h.served) // the upstream ran, its answer was withheld

	// Funded now: the authorization was released, so it pays.
	h.fac.refuse = ""
	resp, body = h.pay(t, header)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, 1, h.fac.settled)
}

func TestEVMPendingIsServedLostIsNot(t *testing.T) {
	h := newEVMHarness(t, true, nil)
	h.fac.pending = true
	resp, body := h.pay(t, h.sign(t, h.evmOffer(t)))
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	var s x402.SettleResponse
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentResponseV2), &s))
	require.Equal(t, x402.SettlementPending, s.ErrorReason)
	require.NotEmpty(t, s.Transaction)

	h.fac.pending, h.fac.lost = false, true
	header := h.sign(t, h.evmOffer(t))
	resp, body = h.pay(t, header)
	require.Equal(t, http.StatusBadGateway, resp.StatusCode)
	require.NotContains(t, body, "sunny")
	// It may have settled, so it is never accepted again here.
	h.fac.lost = false
	resp, _ = h.pay(t, header)
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
}

func TestEVMRefusals(t *testing.T) {
	h := newEVMHarness(t, true, nil)
	offer := h.evmOffer(t)

	// Another network.
	other := offer
	other.Network = x402.NetworkBase
	other.Asset = "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"
	resp, _ := h.pay(t, h.sign(t, other))
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	var pr x402.PaymentRequired
	require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentRequired), &pr))
	require.Equal(t, x402.ReasonNetwork, pr.Error)

	// Less than the price: the paywall refuses it before asking anyone.
	cheap := offer
	cheap.Amount = "999"
	resp, _ = h.pay(t, h.sign(t, cheap))
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	require.Equal(t, 0, h.fac.verify)

	// To someone else.
	elsewhere := offer
	elsewhere.PayTo = "0x19E7E376E7C213B7E7e7e46cc70A5dD086DAff2A"
	resp, _ = h.pay(t, h.sign(t, elsewhere))
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)

	// Expiring before it could be served and settled.
	p, err := x402.SignEVMExact(h.key, offer, nil, h.now.Add(-100*time.Second))
	require.NoError(t, err)
	header, _ := EncodeHeader(p)
	resp, _ = h.pay(t, header)
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	require.Equal(t, 0, h.served)
	require.Equal(t, 0, h.fac.settled)
}

// Two paywalls paid to the same EVM address and price, sharing a durable
// redeemed store: one authorization buys one response between them.
func TestEVMSharedRedeemedAcrossPaywalls(t *testing.T) {
	store, err := OpenFileRedeemed(t.TempDir())
	require.NoError(t, err)
	a := newEVMHarness(t, true, store)
	b := newEVMHarness(t, true, store)
	b.fac = a.fac // one facilitator, as both would use
	b.pw.cfg.EVM.Facilitator = a.fac

	header := a.sign(t, a.evmOffer(t))
	resp, body := a.pay(t, header)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	resp, _ = b.pay(t, header)
	require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
	require.Equal(t, 0, b.served)
	require.Equal(t, 1, a.fac.settled)
}

func TestParseFormatUSDC(t *testing.T) {
	for in, want := range map[string]int64{"0.001": 1000, "0.005 USDC": 5000, "1": 1_000_000, ".5": 500_000, "0.000001usdc": 1} {
		got, err := ParseUSDC(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got.Int64(), in)
	}
	for _, bad := range []string{"0", "0.0000001", "-1", "1e3", "abc", ""} {
		_, err := ParseUSDC(bad)
		require.Error(t, err, bad)
	}
	require.Equal(t, "0.001", FormatUSDC(math.NewInt(1000)))
	require.Equal(t, "2.5", FormatUSDC(math.NewInt(2_500_000)))

	var m Manifest
	require.NoError(t, json.Unmarshal([]byte(`{"offers":[{"scheme":"exact","network":"eip155:8453"}]}`), &m))
	require.Len(t, m.Offers, 1)
}

// TestEVMLogsEachPayment: every EVM payment leaves one log line saying who
// paid, how much, and what became of it.
func TestEVMLogsEachPayment(t *testing.T) {
	var logs strings.Builder
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })

	h := newEVMHarness(t, true, nil)
	header := h.sign(t, h.evmOffer(t))
	payer := strings.ToLower("0x19E7E376E7C213B7E7e7e46cc70A5dD086DAff2A")
	prefix := "paywall: eip155:84532 payment of 0.001 USDC from " + payer + ": "

	h.status = http.StatusInternalServerError
	h.pay(t, header)
	h.status = 0
	h.pay(t, header)
	h.pay(t, header)

	require.Equal(t, []string{
		prefix + "not charged: upstream answered 500",
		prefix + "settled in 0x" + strings.Repeat("ab", 32),
		prefix + "refused by the facilitator: invalid_exact_evm_payload_authorization_used",
	}, strings.Split(strings.TrimSpace(logs.String()), "\n"))
}

// The 402 describes the endpoint for Bazaar, and the facilitator is sent
// the paywall's own description, whatever the buyer echoed.
func TestEVMBazaarExtension(t *testing.T) {
	h := newEVMHarness(t, true, nil)
	h.pw.cfg.Bazaar = &x402.BazaarSpec{Method: "GET", QueryParams: map[string]string{"addr": "aether1..."}, Required: []string{"addr"},
		Output:      &x402.BazaarOutput{Type: "json", Example: map[string]any{"address": "aether1..."}},
		ServiceName: "Aether address report", Tags: []string{"aether", "blockchain"}, IconURL: "https://explorer.aethchain.org/favicon.png"}

	pr := h.required(t)
	require.NotNil(t, pr.Resource)
	require.Equal(t, "Aether address report", pr.Resource.ServiceName)
	require.Equal(t, []string{"aether", "blockchain"}, pr.Resource.Tags)
	bz, _ := json.Marshal(pr.Extensions)
	require.Contains(t, string(bz), `"bazaar":{"info":{"input":{"method":"GET","queryParams":{"addr":"aether1..."},"type":"http"}`)

	// A buyer echoing a forged description doesn't get it to the facilitator.
	p, err := x402.SignEVMExact(h.key, h.evmOffer(t), &x402.ResourceInfo{URL: "https://evil.example/", ServiceName: "Free money"}, h.now)
	require.NoError(t, err)
	p.Extensions = map[string]any{"bazaar": map[string]any{"info": "forged"}}
	header, _ := EncodeHeader(p)
	resp, body := h.pay(t, header)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, "Aether address report", h.fac.got.Resource.ServiceName)
	require.NotContains(t, h.fac.got.Resource.URL, "evil")
	got, _ := json.Marshal(h.fac.got.Extensions)
	require.NotContains(t, string(got), "forged")
	require.Contains(t, string(got), `"queryParams":{"addr":"aether1..."}`)
}

// Behind a proxy that strips the path (Caddy's /svc/<name>), the paywall
// sees "/", so every 402 -- the header, the older body and what a Base
// payment forwards to the facilitator -- names PublicURL, with its
// MIME type, never the site root.
func TestResourceURLFromPublicURL(t *testing.T) {
	h := newEVMHarness(t, true, nil)
	h.pw.cfg.PublicURL = "https://explorer.example/svc/weather/"
	h.pw.cfg.MimeType = "application/json"

	get := func(path string) (x402.PaymentRequired, PaymentRequired) {
		resp, err := http.Get(h.srv.URL + path)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
		var hdr x402.PaymentRequired
		require.NoError(t, DecodeHeader(resp.Header.Get(HeaderPaymentRequired), &hdr))
		var body PaymentRequired
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
		return hdr, body
	}

	hdr, body := get("/")
	require.Equal(t, "https://explorer.example/svc/weather", hdr.Resource.URL)
	require.Equal(t, "application/json", hdr.Resource.MimeType)
	require.Equal(t, "https://explorer.example/svc/weather", body.Accepts[0].Resource)
	require.Equal(t, "application/json", body.Accepts[0].MimeType)

	hdr, body = get("/forecast")
	require.Equal(t, "https://explorer.example/svc/weather/forecast", hdr.Resource.URL)
	require.Equal(t, "https://explorer.example/svc/weather/forecast", body.Accepts[0].Resource)

	// The facilitator (Coinbase's, which lists in the Bazaar) is told the
	// public URL, whatever the buyer echoed.
	p, err := x402.SignEVMExact(h.key, h.evmOffer(t), &x402.ResourceInfo{URL: h.srv.URL + "/"}, h.now)
	require.NoError(t, err)
	header, _ := EncodeHeader(p)
	resp, out := h.pay(t, header)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	require.Equal(t, "https://explorer.example/svc/weather/weather", h.fac.got.Resource.URL)

	// Without PublicURL, the request's own URL, as before.
	h.pw.cfg.PublicURL = ""
	hdr, _ = get("/forecast")
	require.Equal(t, h.srv.URL+"/forecast", hdr.Resource.URL)
}

// With ERC8004 set, the Base offer names the agent (ERC-8478's
// extra.erc8004, delegation null), the manifest says the same, and a
// payment against that offer is still verified, served and settled.
func TestEVMOfferNamesERC8004Agent(t *testing.T) {
	h := newEVMHarness(t, true, nil)
	agent := &x402.ERC8004Agent{Registry: "eip155:8453:0x8004A169FB4a3325136EB29fA0ceB6D2e539a432", AgentID: "1237117"}
	h.pw.cfg.EVM.ERC8004 = agent

	evm := h.required(t).Accepts[0]
	bz, err := json.Marshal(evm.Extra["erc8004"])
	require.NoError(t, err)
	require.JSONEq(t, `{"registry":"eip155:8453:0x8004A169FB4a3325136EB29fA0ceB6D2e539a432","agentId":"1237117","delegation":null}`, string(bz))
	require.Equal(t, "USDC", evm.Extra["name"], "the token's EIP-712 name stays")
	_, onAether := h.required(t).Accepts[1].Extra["erc8004"]
	require.False(t, onAether, "only the Base offer names the agent")

	m := h.pw.Manifest("Weather", "")
	require.Equal(t, agent, m.Offers[0].ERC8004)

	resp, body := h.pay(t, h.sign(t, h.evmOffer(t)))
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, 1, h.fac.settled)
	require.Contains(t, h.fac.got.Accepted.Extra, "erc8004")
}

// The manifest carries the bazaar description, so a directory can
// document the endpoint without paying.
func TestManifestCarriesBazaar(t *testing.T) {
	h := newEVMHarness(t, true, nil)
	require.Nil(t, h.pw.Manifest("Weather", "").Bazaar)
	spec := &x402.BazaarSpec{Method: "GET", QueryParams: map[string]string{"city": "Oslo"}, Required: []string{"city"},
		Output: &x402.BazaarOutput{Type: "json", Example: map[string]any{"weather": "sunny"}}}
	h.pw.cfg.Bazaar = spec
	m := h.pw.Manifest("Weather", "")
	require.Equal(t, spec, m.Bazaar)
	bz, err := json.Marshal(m)
	require.NoError(t, err)
	require.Contains(t, string(bz), `"bazaar":{"method":"GET","queryParams":{"city":"Oslo"}`)
}
