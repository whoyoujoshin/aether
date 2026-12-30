package vectors

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x/escrow"
)

// clients/testdata/escrowcalls.json: escrowed calls (x402 scheme
// aether-escrow, docs/ESCROWED-CALLS.md) as package paywall makes and
// checks them, for the TypeScript and Python buyers. Signing is
// deterministic, so every header is byte for byte. Regenerate with go
// test ./clients/vectors -update-vectors.

type ecKey struct {
	Name    string `json:"name"`
	Seed    string `json:"seed"`
	Address string `json:"address"`
}

type ecTerms struct {
	Invoice     string `json:"invoice"`
	Method      string `json:"method"`
	Body        string `json:"body"`
	RequestHash string `json:"requestHash"`
	Terms       string `json:"terms"`
}

type ecOffer struct {
	Name         string                      `json:"name"`
	Requirements paywall.PaymentRequirements `json:"requirements"`
	OK           bool                        `json:"ok"`
	// What a buyer reads from a good offer.
	PayTo            string   `json:"payTo,omitempty"`
	Denom            string   `json:"denom,omitempty"`
	Price            string   `json:"price,omitempty"`
	Arbiters         []string `json:"arbiters,omitempty"`
	WindowSeconds    int64    `json:"windowSeconds,omitempty"`
	MaxSeconds       int64    `json:"maxSeconds,omitempty"`
	ExpiresInSeconds int64    `json:"expiresInSeconds,omitempty"` // how long the buyer's escrow runs
	RefundAtExpiry   bool     `json:"refundAtExpiry,omitempty"`
}

type ecSignedOffer struct {
	Name    string                    `json:"name"`
	Offer   paywall.SignedEscrowOffer `json:"offer"`
	Message string                    `json:"message"` // the text signed
	Encoded string                    `json:"encoded"` // extra.signedOffer
	Valid   bool                      `json:"valid"`   // signed for its payTo
}

type ecPayment struct {
	Network  string `json:"network"`
	Invoice  string `json:"invoice"`
	EscrowID uint64 `json:"escrowId"`
	TxHash   string `json:"txHash"`
	Header   string `json:"header"` // X-PAYMENT
}

type ecSigned struct {
	Key       string `json:"key"`
	Network   string `json:"network"`
	PayTo     string `json:"payTo,omitempty"`   // a read: the seller
	Arbiter   string `json:"arbiter,omitempty"` // a claim: who it is made to
	EscrowID  uint64 `json:"escrowId"`
	Account   string `json:"account"`
	Claim     string `json:"claim,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Timestamp int64  `json:"timestamp"`
	Message   string `json:"message"`
	Header    string `json:"header"`
}

type ecURL struct {
	Service string `json:"service"`
	CallURL string `json:"callUrl"`
	ID      uint64 `json:"id"`
	URL     string `json:"url,omitempty"`
	OK      bool   `json:"ok"`
}

type ecReceipt struct {
	Name    string `json:"name"`
	Receipt string `json:"receipt"` // X-PAYMENT-RECEIPT
	Hash    string `json:"sha256"`  // what the seller notarizes
	// The escrow the buyer made, and the invoice it paid.
	EscrowID uint64 `json:"escrowId"`
	Payer    string `json:"payer"`
	Payee    string `json:"payee"`
	Terms    string `json:"terms"`
	Invoice  string `json:"invoice"`
	OK       bool   `json:"ok"`
}

type escrowCallVectors struct {
	Comment        string          `json:"comment"`
	Scheme         string          `json:"scheme"`
	TermsPrefix    string          `json:"termsPrefix"`
	CallPath       string          `json:"callPath"`
	CallAuthHeader string          `json:"callAuthHeader"`
	Claims         []string        `json:"claims"`
	MaxClaimDetail int             `json:"maxClaimDetail"`
	Keys           []ecKey         `json:"keys"`
	Terms          []ecTerms       `json:"terms"`
	Offers         []ecOffer       `json:"offers"`
	SignedOffers   []ecSignedOffer `json:"signedOffers"`
	Payments       []ecPayment     `json:"payments"`
	Reads          []ecSigned      `json:"reads"`
	ClaimsSigned   []ecSigned      `json:"claimsSigned"`
	URLs           []ecURL         `json:"urls"`
	Receipts       []ecReceipt     `json:"receipts"`
}

func buildEscrowCalls(t *testing.T) escrowCallVectors {
	const network, at = "aether-1", int64(1_800_000_000)
	v := escrowCallVectors{
		Comment: "go test ./clients/vectors -update-vectors regenerates this from package paywall",
		Scheme:  paywall.SchemeEscrow, TermsPrefix: paywall.CallTermsPrefix, CallPath: paywall.CallPathPrefix, CallAuthHeader: paywall.HeaderCallAuth,
		Claims: []string{paywall.ClaimNothing, paywall.ClaimBad}, MaxClaimDetail: paywall.MaxClaimDetail,
	}
	keys := map[string]*mldsa.PrivKey{}
	addr := map[string]string{}
	for i, name := range []string{"seller", "buyer", "arbiter", "stranger"} {
		sk := &mldsa.PrivKey{Key: bytes.Repeat([]byte{byte(0x30 + i)}, mldsa.SeedSize)}
		keys[name], addr[name] = sk, sdk.AccAddress(sk.PubKey().Address()).String()
		v.Keys = append(v.Keys, ecKey{Name: name, Seed: hex.EncodeToString(sk.Key), Address: addr[name]})
	}
	signer := func(name string) paywall.Signer {
		return func(msg []byte) ([]byte, []byte, error) {
			s, err := keys[name].Sign(msg)
			return s, keys[name].PubKey().Bytes(), err
		}
	}

	const invoice = "x402-example-invoice-0001"
	body := `{"address":"aether1example"}`
	for _, c := range []struct{ invoice, method, body string }{
		{invoice, "POST", body}, {invoice, "post", body}, {invoice, "GET", ""}, {"x402-another", "POST", body}, {invoice, "POST", `{"address":"other"}`},
	} {
		h := paywall.HashHex([]byte(c.body))
		v.Terms = append(v.Terms, ecTerms{Invoice: c.invoice, Method: c.method, Body: c.body, RequestHash: h, Terms: paywall.CallTerms(c.invoice, c.method, h)})
	}
	terms := paywall.CallTerms(invoice, http.MethodPost, paywall.HashHex([]byte(body)))

	// Offers, as a 402's accepts carry them.
	good := paywall.PaymentRequirements{
		Scheme: paywall.SchemeEscrow, Network: network, MaxAmountRequired: "20000000", Resource: "https://api.example/report",
		PayTo: addr["seller"], Asset: "uaeth", MaxTimeoutSeconds: 86400,
		Extra: paywall.Extra{Invoice: invoice, Arbiters: []string{addr["arbiter"]}, DisputeWindowSeconds: 3600, MaxEscrowSeconds: 4200,
			OnExpiry: paywall.OnExpiryRelease, CallPath: paywall.CallPathPrefix, CallURL: "https://api.example/x402/call/"},
	}
	offer := func(name string, change func(*paywall.PaymentRequirements)) {
		req := good
		req.Extra.Arbiters = append([]string(nil), good.Extra.Arbiters...)
		if change != nil {
			change(&req)
		}
		o, err := paywall.ReadEscrowOffer(req)
		out := ecOffer{Name: name, Requirements: req, OK: err == nil}
		if err == nil {
			out.PayTo, out.Denom, out.Price, out.Arbiters = o.PayTo, o.Denom, o.Price.String(), o.Arbiters
			out.WindowSeconds, out.MaxSeconds, out.RefundAtExpiry = int64(o.Window/time.Second), int64(o.Max/time.Second), o.RefundAtExpiry
			out.ExpiresInSeconds = int64((o.Window + o.EscrowMargin()).Round(time.Second) / time.Second)
		}
		v.Offers = append(v.Offers, out)
	}
	offer("good", nil)
	offer("two arbiters", func(r *paywall.PaymentRequirements) { r.Extra.Arbiters = append(r.Extra.Arbiters, addr["stranger"]) })
	offer("refunds at expiry too", func(r *paywall.PaymentRequirements) { r.Extra.OnExpiry = paywall.OnExpiryAny })
	offer("no arbiter", func(r *paywall.PaymentRequirements) { r.Extra.Arbiters = nil })
	offer("three arbiters", func(r *paywall.PaymentRequirements) {
		r.Extra.Arbiters = []string{addr["arbiter"], addr["stranger"], addr["buyer"]}
	})
	offer("the payee as arbiter", func(r *paywall.PaymentRequirements) { r.Extra.Arbiters = []string{addr["seller"]} })
	offer("an arbiter that is no address", func(r *paywall.PaymentRequirements) { r.Extra.Arbiters = []string{"aether1nope"} })
	offer("no invoice", func(r *paywall.PaymentRequirements) { r.Extra.Invoice = "" })
	offer("no window", func(r *paywall.PaymentRequirements) { r.Extra.DisputeWindowSeconds = 0 })
	offer("max not above the window", func(r *paywall.PaymentRequirements) { r.Extra.MaxEscrowSeconds = 3600 })
	offer("zero price", func(r *paywall.PaymentRequirements) { r.MaxAmountRequired = "0" })
	offer("bad payTo", func(r *paywall.PaymentRequirements) { r.PayTo = "aether1nope" })
	offer("another scheme", func(r *paywall.PaymentRequirements) { r.Scheme = paywall.Scheme })
	offer("unknown onExpiry", func(r *paywall.PaymentRequirements) { r.Extra.OnExpiry = "refund" })

	// Signed offers.
	signed := func(name, key string, change func(*paywall.SignedEscrowOffer), after func(*paywall.SignedEscrowOffer)) {
		o := paywall.SignedEscrowOffer{Network: network, PayTo: addr["seller"], Invoice: invoice, Arbiters: []string{addr["arbiter"]},
			WindowSeconds: 3600, MaxSeconds: 4200, CallURL: "https://api.example/x402/call/", At: at}
		if change != nil {
			change(&o)
		}
		sig, pub, err := signer(key)(paywall.EscrowOfferMessage(o))
		require.NoError(t, err)
		o.Signer, o.Signature = base64.StdEncoding.EncodeToString(pub), base64.StdEncoding.EncodeToString(sig)
		msg := string(paywall.EscrowOfferMessage(o))
		if after != nil {
			after(&o)
		}
		enc, err := paywall.EncodeHeader(o)
		require.NoError(t, err)
		v.SignedOffers = append(v.SignedOffers, ecSignedOffer{Name: name, Offer: o, Message: msg, Encoded: enc, Valid: o.VerifyWith(context.Background(), nil) == nil})
	}
	signed("the seller's", "seller", nil, nil)
	signed("no callUrl, two arbiters", "seller", func(o *paywall.SignedEscrowOffer) {
		o.CallURL, o.Arbiters = "", []string{addr["arbiter"], addr["stranger"]}
	}, nil)
	signed("signed by a stranger", "stranger", nil, nil)
	signed("arbiter changed after signing", "seller", nil, func(o *paywall.SignedEscrowOffer) { o.Arbiters = []string{addr["stranger"]} })
	signed("invoice changed after signing", "seller", nil, func(o *paywall.SignedEscrowOffer) { o.Invoice = "x402-another" })

	for _, p := range []ecPayment{{Network: network, Invoice: invoice, EscrowID: 42, TxHash: "AB12CD"}, {Network: "aether-rc-test", Invoice: "x402-another", EscrowID: 18446744073709551615}} {
		var err error
		p.Header, err = paywall.EncodeEscrowPayment(p.Network, p.Invoice, p.EscrowID, p.TxHash)
		require.NoError(t, err)
		v.Payments = append(v.Payments, p)
	}

	for _, key := range []string{"buyer", "arbiter"} {
		h, err := paywall.EncodeCallAuth(network, addr["seller"], 42, addr[key], at, signer(key))
		require.NoError(t, err)
		v.Reads = append(v.Reads, ecSigned{Key: key, Network: network, PayTo: addr["seller"], EscrowID: 42, Account: addr[key], Timestamp: at,
			Message: string(paywall.CallReadMessage(network, addr["seller"], 42, addr[key], at)), Header: h})
	}
	for _, c := range []struct{ claim, detail string }{{paywall.ClaimNothing, ""}, {paywall.ClaimBad, "it answered with filler: \"lorem ipsum\"\nnot a report"}} {
		h, err := paywall.EncodeCallClaim(network, addr["arbiter"], 42, addr["buyer"], c.claim, c.detail, at, signer("buyer"))
		require.NoError(t, err)
		require.NoError(t, paywall.VerifyCallClaim(context.Background(), nil, h, network, addr["arbiter"], 42, addr["buyer"], c.claim, c.detail, time.Unix(at, 0)))
		v.ClaimsSigned = append(v.ClaimsSigned, ecSigned{Key: "buyer", Network: network, Arbiter: addr["arbiter"], EscrowID: 42, Account: addr["buyer"],
			Claim: c.claim, Detail: c.detail, Timestamp: at,
			Message: string(paywall.CallClaimMessage(network, addr["arbiter"], 42, addr["buyer"], c.claim, c.detail, at)), Header: h})
	}

	for _, c := range []ecURL{
		{Service: "https://api.example/report", CallURL: "", ID: 42},
		{Service: "https://explorer.example/svc/address/report?x=1", CallURL: "https://explorer.example/svc/address/x402/call/", ID: 7},
		{Service: "https://api.example/report", CallURL: "https://elsewhere.example/x402/call/", ID: 42},
		{Service: "https://api.example/report", CallURL: "http://api.example/x402/call/", ID: 42},
		{Service: "https://api.example/report", CallURL: "https://api.example/x402/other/", ID: 42},
		{Service: "ftp://api.example/report", CallURL: "", ID: 42},
	} {
		u, err := paywall.CallRecordURL(c.Service, c.CallURL, c.ID)
		c.URL, c.OK = u, err == nil
		v.URLs = append(v.URLs, c)
	}

	// Receipts for the call paid by escrow 42.
	e := escrow.Escrow{Id: 42, Payer: addr["buyer"], Payee: addr["seller"], Arbiter: addr["arbiter"],
		Amount: sdk.NewCoins(sdk.NewCoin("uaeth", math.NewInt(20_000_000))), Terms: terms}
	receipt := func(name, key string, change func(*paywall.Receipt)) {
		r := paywall.Receipt{X402Version: paywall.X402Version, Network: network, PayTo: addr["seller"], Payer: addr["buyer"], Scheme: paywall.SchemeEscrow,
			Payment: "42", Amount: "20000000", Method: http.MethodPost, Host: "api.example", Path: "/report",
			RequestHash: paywall.HashHex([]byte(body)), Status: 200, ResponseHash: paywall.HashHex([]byte(`{"report":"all good"}`)), At: at}
		if change != nil {
			change(&r)
		}
		sig, pub, err := signer(key)(paywall.ReceiptSigningMessage(r))
		require.NoError(t, err)
		r.Signer, r.Signature = base64.StdEncoding.EncodeToString(pub), base64.StdEncoding.EncodeToString(sig)
		h, err := paywall.EncodeHeader(r)
		require.NoError(t, err)
		v.Receipts = append(v.Receipts, ecReceipt{Name: name, Receipt: h, Hash: paywall.ReceiptHeaderHash(h), EscrowID: e.Id, Payer: e.Payer, Payee: e.Payee, Terms: e.Terms, Invoice: invoice,
			OK: paywall.CheckCallReceipt(context.Background(), nil, &r, network, e, invoice) == nil})
	}
	receipt("the call's", "seller", nil)
	receipt("a server error, signed", "seller", func(r *paywall.Receipt) { r.Status = 503 })
	receipt("for another escrow", "seller", func(r *paywall.Receipt) { r.Payment = "43" })
	receipt("for another payer", "seller", func(r *paywall.Receipt) { r.Payer = addr["stranger"] })
	receipt("another scheme", "seller", func(r *paywall.Receipt) { r.Scheme = paywall.Scheme })
	receipt("another request than the terms", "seller", func(r *paywall.Receipt) { r.RequestHash = paywall.HashHex([]byte("other")) })
	receipt("signed by a stranger", "stranger", nil)
	return v
}

func TestEscrowCallVectors(t *testing.T) {
	v := buildEscrowCalls(t)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	require.NoError(t, enc.Encode(v))
	path := filepath.Join("..", "testdata", "escrowcalls.json")
	if *update {
		require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "run: go test ./clients/vectors -update-vectors")
	require.JSONEq(t, string(want), buf.String(), "the Go implementation no longer produces the escrowed-call vectors the clients are tested against")
}
