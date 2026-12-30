package paywall

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa65"
	"github.com/whoyoujoshin/aether/x402"
)

func TestPromise_CheckAnswer(t *testing.T) {
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	p := &AnswerPromise{NonEmpty: true, Fields: []string{"price", "quote.pair"}, Freshness: &AnswerFreshness{Field: "asOf", MaxAgeSeconds: 60}}
	require.NoError(t, p.Validate())
	ok := func(asOf string) string {
		return `{"price":"1.25","quote":{"pair":"AETH/USDC"},"asOf":` + asOf + `}`
	}
	for name, c := range map[string]struct {
		status int
		body   string
		want   string // "" keeps the promise
	}{
		"kept":                       {200, ok(`"2026-12-29T11:59:30Z"`), ""},
		"kept, unix seconds":         {200, ok(`1798545570`), ""},
		"kept, unix millis":          {200, ok(`1798545570000`), ""},
		"empty":                      {200, "", BrokenEmpty},
		"only space":                 {200, " \n", BrokenEmpty},
		"empty object":               {200, "{}", BrokenEmpty},
		"null":                       {200, "null", BrokenEmpty},
		"not json":                   {200, "sunny", BrokenNotJSON},
		"an array":                   {200, `[1]`, BrokenNotJSON},
		"a field missing":            {200, `{"quote":{"pair":"x"},"asOf":"2026-12-29T11:59:30Z"}`, BrokenMissingField},
		"a field null":               {200, `{"price":null,"quote":{"pair":"x"},"asOf":"2026-12-29T11:59:30Z"}`, BrokenMissingField},
		"a nested one gone":          {200, `{"price":"1","quote":{},"asOf":"2026-12-29T11:59:30Z"}`, BrokenMissingField},
		"no timestamp":               {200, `{"price":"1","quote":{"pair":"x"}}`, BrokenNoTimestamp},
		"timestamp not a time":       {200, ok(`"yesterday"`), BrokenNoTimestamp},
		"stale":                      {200, ok(`"2026-12-29T11:58:59Z"`), BrokenStale},
		"stale, unix":                {200, ok(`1798541000`), BrokenStale},
		"dated next week":            {200, ok(`"2027-01-05T12:00:00Z"`), BrokenStale},
		"a failure is not an answer": {500, "", ""},
		"nor is a refusal":           {403, "", ""},
		// What the buyer would be charged for is held to the promise,
		// whatever its status (release-desk review, item 7).
		"an empty 404":                 {404, "", BrokenEmpty},
		"an empty 400":                 {400, "", BrokenEmpty},
		"an empty 429":                 {429, "", BrokenEmpty},
		"a 404 with an error body":     {404, `{"error":"no such pair"}`, BrokenMissingField},
		"a 204":                        {204, "", BrokenEmpty},
		"a redirect":                   {302, "", BrokenEmpty},
		"a 404 that keeps the promise": {404, ok(`"2026-12-29T11:59:30Z"`), ""},
	} {
		got := p.CheckAnswer(c.status, []byte(c.body), at)
		if c.want == "" {
			require.Nil(t, got, name)
			continue
		}
		require.NotNil(t, got, name)
		require.Equal(t, c.want, got.Reason, name)
	}
	// 1798545570 is 2026-12-29T11:59:30Z: the vectors above depend on it.
	require.Equal(t, int64(1798545570), at.Add(-30*time.Second).Unix())

	require.Nil(t, (*AnswerPromise)(nil).CheckAnswer(200, nil, at), "no promise holds nothing")
	require.Nil(t, (&AnswerPromise{NonEmpty: true}).CheckAnswer(200, []byte("sunny"), at), "non-empty alone doesn't ask for JSON")
}

func TestPromise_ValidateAndHash(t *testing.T) {
	require.Error(t, (&AnswerPromise{}).Validate(), "promises nothing")
	require.Error(t, (&AnswerPromise{Fields: []string{"a,b"}}).Validate())
	require.Error(t, (&AnswerPromise{Fields: []string{"a\nb"}}).Validate())
	require.Error(t, (&AnswerPromise{Fields: []string{"a", "a"}}).Validate())
	require.Error(t, (&AnswerPromise{Fields: []string{".a"}}).Validate())
	require.Error(t, (&AnswerPromise{Freshness: &AnswerFreshness{Field: "asOf"}}).Validate(), "no bound")

	a := quotePromise()
	require.Equal(t, "", PromiseHash(nil))
	require.Len(t, PromiseHash(a), 64)
	for _, other := range []*AnswerPromise{
		{Fields: []string{"price"}, Freshness: &AnswerFreshness{Field: "asOf", MaxAgeSeconds: 60}},
		{NonEmpty: true, Fields: []string{"price", "x"}, Freshness: &AnswerFreshness{Field: "asOf", MaxAgeSeconds: 60}},
		{NonEmpty: true, Fields: []string{"price"}, Freshness: &AnswerFreshness{Field: "asOf", MaxAgeSeconds: 61}},
		{NonEmpty: true, Fields: []string{"price"}, Freshness: &AnswerFreshness{Field: "at", MaxAgeSeconds: 60}},
		{NonEmpty: true, Fields: []string{"price"}},
	} {
		require.NotEqual(t, PromiseHash(a), PromiseHash(other))
	}
}

// A seller's paywall holds its own upstream to the promise: a stale (or
// empty, or incomplete) answer is not served, the payment isn't used,
// and presenting it again is the free retry.
func TestPromise_ABrokenAnswerIsNotServedAndThePaymentStaysGood(t *testing.T) {
	for name, bad := range map[string]func(h *narrowRig) string{
		"stale":         func(h *narrowRig) string { return h.aged(2 * time.Minute) },
		"empty":         func(h *narrowRig) string { return "" },
		"field missing": func(h *narrowRig) string { return `{"asOf":"` + h.now.Format(time.RFC3339) + `"}` },
	} {
		t.Run(name, func(t *testing.T) {
			h := newNarrowRig(t, func(c *Config) { c.Promise = quotePromise() })
			h.answer = bad(h)
			pr := h.offer("/quote")
			pay, _ := h.pay(pr)
			res, body := h.get("/quote", map[string]string{HeaderPayment: pay})
			require.Equal(t, http.StatusBadGateway, res.StatusCode, string(body))
			reason, ok := IsPromiseBroken(res.StatusCode, body)
			require.True(t, ok, string(body))
			require.NotEmpty(t, reason)
			require.NotContains(t, string(body), "1.25", "the broken answer itself isn't sent")
			require.Empty(t, res.Header.Get(HeaderPurchase))
			require.True(t, Unserved(res.StatusCode))

			// The upstream recovers; the same payment buys the answer.
			h.answer = h.fresh()
			res, body = h.get("/quote", map[string]string{HeaderPayment: pay})
			require.Equal(t, http.StatusOK, res.StatusCode, string(body))
			require.Equal(t, h.answer, string(body))
			require.Equal(t, 2, h.served)

			// And only once.
			res, _ = h.get("/quote", map[string]string{HeaderPayment: pay})
			require.Equal(t, http.StatusPaymentRequired, res.StatusCode)
		})
	}
}

func TestPromise_AKeptPromiseAndAnUpstreamFailurePassThrough(t *testing.T) {
	h := newNarrowRig(t, func(c *Config) { c.Promise = quotePromise() })
	res, body, _ := h.buy("/quote")
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Equal(t, h.answer, string(body))

	// What nobody is charged for keeps its own status.
	for _, status := range []int{500, 503, 403} {
		h.status, h.answer = status, `{"error":"down"}`
		res, body, _ = h.buy("/quote")
		require.Equal(t, status, res.StatusCode, "a failure the buyer isn't charged for keeps its own status")
		require.Equal(t, h.answer, string(body))
	}
}

// A promise can't be dodged with a status: an upstream that answers an
// empty 404, 400 or 429 (which a paywall charges for) is held to the
// promise like any answer, so the buyer isn't charged and the same
// payment buys the real answer (release-desk review, item 7).
func TestPromise_ANon2xxAnswerIsHeldToItToo(t *testing.T) {
	for _, status := range []int{404, 400, 429, 204} {
		for _, answer := range []string{"", `{"error":"no such pair"}`} {
			h := newNarrowRig(t, func(c *Config) { c.Promise = quotePromise() })
			h.status, h.answer = status, answer
			pr := h.offer("/quote")
			pay, _ := h.pay(pr)
			res, body := h.get("/quote", map[string]string{HeaderPayment: pay})
			require.Equal(t, http.StatusBadGateway, res.StatusCode, "%d %q: %s", status, answer, body)
			_, broken := IsPromiseBroken(res.StatusCode, body)
			require.True(t, broken, string(body))
			require.True(t, Unserved(res.StatusCode))

			h.status, h.answer = 200, h.fresh()
			res, body = h.get("/quote", map[string]string{HeaderPayment: pay})
			require.Equal(t, http.StatusOK, res.StatusCode, "the payment wasn't used up: %s", body)
		}
	}
	// Without a promise a 404 is the upstream's answer, as before.
	h := newNarrowRig(t, nil)
	h.status, h.answer = 404, `{"error":"no such pair"}`
	res, body, _ := h.buy("/quote")
	require.Equal(t, http.StatusNotFound, res.StatusCode)
	require.Equal(t, h.answer, string(body))
}

// The characters trimmed before an answer is held to a promise are one
// written-out set, the same in Go, TypeScript and Python: each
// language's own trim takes a different one (release-desk review,
// item 9).
func TestPromise_TrimsOneSetOfSpace(t *testing.T) {
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	nonEmpty := &AnswerPromise{NonEmpty: true}
	fields := &AnswerPromise{Fields: []string{"price"}}
	trimmed := []rune{'\t', '\n', '\v', '\f', '\r', ' ', 0x85, 0xA0, 0x1680, 0x2000, 0x2005, 0x200A, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000}
	for _, r := range trimmed {
		require.True(t, AnswerSpace(r), "%U", r)
		pad := string(r)
		b := nonEmpty.CheckAnswer(200, []byte(pad+pad), at)
		require.NotNil(t, b, "%U alone is an empty answer", r)
		require.Equal(t, BrokenEmpty, b.Reason)
		require.Nil(t, fields.CheckAnswer(200, []byte(pad+`{"price":1}`+pad), at), "%U around the answer is trimmed", r)
	}
	// Not space: JavaScript's trim takes U+FEFF, Python's strip takes
	// U+001C to U+001F, and neither is White_Space.
	for _, r := range []rune{0xFEFF, 0x1C, 0x1D, 0x1E, 0x1F, 0x200B, 0x180E, 0x2060, 0} {
		require.False(t, AnswerSpace(r), "%U", r)
		pad := string(r)
		require.Nil(t, nonEmpty.CheckAnswer(200, []byte(pad), at), "%U alone is not an empty answer", r)
		b := fields.CheckAnswer(200, []byte(pad+`{"price":1}`), at)
		require.NotNil(t, b, "%U before the answer is not trimmed", r)
		require.Equal(t, BrokenNotJSON, b.Reason)
	}
}

// An arbiter knows when an answer was given only to the second, and a
// little after the paywall checked it. An answer the paywall rightly
// served right at a bound is not broken for the arbiter (release-desk
// review, item 6).
func TestPromise_BrokenAroundAllowsForTheReceiptsRounding(t *testing.T) {
	p := &AnswerPromise{Freshness: &AnswerFreshness{Field: "asOf", MaxAgeSeconds: 60}}
	receipt := time.Unix(1_798_545_600, 0)
	body := func(at time.Time) []byte {
		return []byte(fmt.Sprintf(`{"asOf":%q}`, at.UTC().Format(time.RFC3339Nano)))
	}
	const slack = 2 * time.Second

	// Dated 299.6 s after the paywall's check at receipt+0.9 s: inside
	// the 5 minutes a clock may be ahead, by the paywall's clock.
	ahead := body(receipt.Add(900*time.Millisecond + 299600*time.Millisecond))
	require.Nil(t, p.CheckAnswer(200, ahead, receipt.Add(900*time.Millisecond)), "the paywall served it")
	require.NotNil(t, p.CheckAnswer(200, ahead, receipt), "at the receipt's whole second it looks too far ahead")
	require.Nil(t, p.BrokenAround(200, ahead, receipt, slack))

	// Exactly as old as allowed when the paywall checked, a moment
	// before the receipt's second.
	old := body(receipt.Add(-100*time.Millisecond - 60*time.Second))
	require.Nil(t, p.CheckAnswer(200, old, receipt.Add(-100*time.Millisecond)))
	require.NotNil(t, p.CheckAnswer(200, old, receipt))
	require.Nil(t, p.BrokenAround(200, old, receipt, slack))

	// Broken by more than the rounding is broken.
	require.NotNil(t, p.BrokenAround(200, body(receipt.Add(-70*time.Second)), receipt, slack))
	require.NotNil(t, p.BrokenAround(200, body(receipt.Add(6*time.Minute)), receipt, slack))
	// What doesn't depend on the time is broken either way.
	require.NotNil(t, p.BrokenAround(200, []byte(`{}`), receipt, slack))
	require.Nil(t, p.BrokenAround(200, body(receipt), receipt, slack))
}

func TestPromise_NeedsAKeyToSignIt(t *testing.T) {
	h := newNarrowRig(t, nil)
	_, err := New(Config{PayTo: h.payee.address, Price: h.pw.cfg.Price, Network: "aether-testnet-1", Lookup: h.ledger.lookup, Promise: quotePromise()})
	require.Error(t, err)
	_, err = New(Config{PayTo: h.payee.address, Price: h.pw.cfg.Price, Network: "aether-testnet-1", Lookup: h.ledger.lookup,
		Receipts: &ReceiptConfig{Sign: h.payee.sign}, Promise: &AnswerPromise{}})
	require.Error(t, err)
}

// A Base payment settled before the upstream is asked is charged whatever
// the answer: a seller can't promise an answer and take payment that way.
func TestPromise_NotWithBasePaymentsSettledFirst(t *testing.T) {
	h := newNarrowRig(t, nil)
	cfg := Config{PayTo: h.payee.address, Price: h.pw.cfg.Price, Network: "aether-testnet-1", Lookup: h.ledger.lookup,
		Receipts: &ReceiptConfig{Sign: h.payee.sign}, Promise: quotePromise(),
		EVM: &EVMConfig{Network: x402.NetworkBaseSepolia, PayTo: evmPayee, Price: math.NewInt(1000), Facilitator: a3PendingEVM{}, SettleFirst: true}}
	_, err := New(cfg)
	require.ErrorContains(t, err, "SettleFirst")
	// Either alone is fine.
	cfg.EVM.SettleFirst = false
	_, err = New(cfg)
	require.NoError(t, err)
	cfg.EVM.SettleFirst, cfg.Promise = true, nil
	_, err = New(cfg)
	require.NoError(t, err)
}

// The promise is in the offer the seller already signs (the JWS of
// --offer-receipt-key), and a buyer reads it from there.
func TestPromise_IsSignedInTheStandardOffer(t *testing.T) {
	k := specSeedKey(t)
	h := newNarrowRig(t, func(c *Config) {
		c.Promise = quotePromise()
		c.OfferReceipts = &OfferReceiptConfig{Key: k}
		c.PublicURL = "https://seller.example/svc/quote"
	})
	pr := h.offer("/quote")
	require.True(t, samePromise(quotePromise(), pr.Accepts[0].Extra.Answer))

	got, parsed, err := OfferPromise(pr, 0, k.Public())
	require.NoError(t, err)
	require.True(t, samePromise(quotePromise(), got))
	require.NotNil(t, parsed.Payload["answer"])
	got, _, err = OfferPromise(pr, 0, nil)
	require.NoError(t, err, "the key in the JWS header serves too")
	require.NotNil(t, got)

	// A plain promise the signature doesn't cover is refused: weakened...
	weak := *pr
	weak.Accepts = append([]PaymentRequirements(nil), pr.Accepts...)
	weak.Accepts[0].Extra.Answer = &AnswerPromise{NonEmpty: true}
	_, _, err = OfferPromise(&weak, 0, k.Public())
	require.ErrorContains(t, err, "not the one the seller signed")
	// ...dropped...
	weak.Accepts[0].Extra.Answer = nil
	_, _, err = OfferPromise(&weak, 0, k.Public())
	require.Error(t, err)
	// ...or with the signed offers stripped.
	bare := *pr
	bare.Extensions = nil
	_, _, err = OfferPromise(&bare, 0, k.Public())
	require.ErrorContains(t, err, "binds nobody")

	// Another key didn't sign it.
	other, err := mldsa65.Generate()
	require.NoError(t, err)
	_, _, err = OfferPromise(pr, 0, other.Public())
	require.Error(t, err)
}

func TestPromise_AnOfferWithoutOneIsUnchanged(t *testing.T) {
	k := specSeedKey(t)
	h := newNarrowRig(t, func(c *Config) { c.OfferReceipts = &OfferReceiptConfig{Key: k} })
	pr := h.offer("/quote")
	got, _, err := OfferPromise(pr, 0, k.Public())
	require.NoError(t, err)
	require.Nil(t, got)
	raw, _ := json.Marshal(pr)
	require.NotContains(t, string(raw), `"answer"`)
	var info OfferReceiptExtensionObject
	ext, _ := json.Marshal(pr.Extensions[OfferReceiptExtension])
	require.NoError(t, json.Unmarshal(ext, &info))
	parsed, _, err := VerifyOffer(info.Info.Offers[0].Signature, k.Public())
	require.NoError(t, err)
	_, has := parsed.Payload["answer"]
	require.False(t, has, "no promise, no new payload key")

	// A payload with an unknown promise term is not half-read.
	_, err = promiseFromPayload(map[string]any{"nonEmpty": true, "maxBytes": json.Number("5")})
	require.Error(t, err)
}

// The escrow offer the seller signs carries the promise too; without one
// it signs the bytes it always did.
func TestPromise_IsSignedInTheEscrowOffer(t *testing.T) {
	h := newEscrowHarness(t, func(c *Config) {
		c.Promise = &AnswerPromise{NonEmpty: true, Fields: []string{"report"}}
	})
	o := h.offer(`{"q":"report"}`)
	require.NotNil(t, o.Answer)
	so, err := DecodeEscrowOffer(o.SignedOffer)
	require.NoError(t, err)
	require.NoError(t, so.VerifyWith(context.Background(), nil))
	require.True(t, so.Matches("aether-rc-test", o))
	require.Contains(t, string(EscrowOfferMessage(*so)), "answer:"+PromiseHash(so.Answer))

	// Changing the promise breaks the signature; a plain offer that
	// names another promise doesn't match the signed one.
	forged := *so
	forged.Answer = &AnswerPromise{NonEmpty: true}
	require.Error(t, forged.VerifyWith(context.Background(), nil))
	forged.Answer = nil
	require.Error(t, forged.VerifyWith(context.Background(), nil))
	plain := o
	plain.Answer = nil
	require.False(t, so.Matches("aether-rc-test", plain))

	none := newEscrowHarness(t, nil)
	so, err = DecodeEscrowOffer(none.offer(`{"q":"report"}`).SignedOffer)
	require.NoError(t, err)
	require.NoError(t, so.VerifyWith(context.Background(), nil))
	require.False(t, strings.Contains(string(EscrowOfferMessage(*so)), "answer:"))
}

// An escrowed call whose answer breaks the promise counts as not served:
// the receipt says 502, the record is an unserved one (which an arbiter
// refunds, and the seller's own refund-call accepts), and the same
// escrow buys one more try.
func TestPromise_ABrokenEscrowedCallIsUnserved(t *testing.T) {
	h := newEscrowHarness(t, func(c *Config) {
		c.Promise = &AnswerPromise{NonEmpty: true, Fields: []string{"report"}}
	})
	body := `{"q":"report"}`
	o := h.offer(body)
	id := h.lock(o, body, nil)
	h.answer = `{"status":"pending"}`

	res, got := h.present(o, id, body)
	require.Equal(t, http.StatusBadGateway, res.StatusCode, string(got))
	reason, ok := IsPromiseBroken(res.StatusCode, got)
	require.True(t, ok)
	require.Equal(t, BrokenMissingField, reason)
	rec, err := DecodeReceipt(res.Header.Get(HeaderReceipt))
	require.NoError(t, err)
	require.Equal(t, http.StatusBadGateway, rec.Status)
	kept, err := h.pw.cfg.Escrow.Calls.Get(id)
	require.NoError(t, err)
	require.True(t, Unserved(kept.Status))
	require.Equal(t, HashHex(got), kept.ResponseHash, "what is kept is the 502 the buyer got, not the upstream's broken answer")

	h.answer = `{"report":"fine"}`
	res, got = h.present(o, id, body)
	require.Equal(t, http.StatusOK, res.StatusCode, string(got))
	require.Equal(t, h.answer, string(got))
}

// Buyers in other languages hold an answer to the same promise, so the
// check takes only what every JSON and number parser reads alike.
func TestPromise_CheckAnswerReadsWhatEveryParserReads(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	fields := &AnswerPromise{Fields: []string{"price"}}
	fresh := &AnswerPromise{Freshness: &AnswerFreshness{Field: "asOf", MaxAgeSeconds: 60}}
	for _, body := range []string{`{"price":1} trailing`, `{"price":1}{"price":2}`, `{"price":1}]`} {
		b := fields.CheckAnswer(200, []byte(body), at)
		require.NotNil(t, b, body)
		require.Equal(t, BrokenNotJSON, b.Reason, body)
	}
	require.Nil(t, fields.CheckAnswer(200, []byte("  {\"price\":1}\n\n"), at), "white space after the object is nothing")
	for _, v := range []string{`"inf"`, `"+Inf"`, `"NaN"`, `"0x6b49d200"`, `"1_799_999_990"`, `" 1799999990"`, `"1e999"`, `""`, `"."`, `"e5"`, `"1e"`} {
		b := fresh.CheckAnswer(200, []byte(`{"asOf":`+v+`}`), at)
		require.NotNil(t, b, v)
		require.Equal(t, BrokenNoTimestamp, b.Reason, v)
	}
	for _, v := range []string{`"1799999990"`, `"1799999990.5"`, `"+1799999990"`, `"1.79999999e9"`, `"1799999990."`, `1799999990`, `1.79999999E+9`} {
		require.Nil(t, fresh.CheckAnswer(200, []byte(`{"asOf":`+v+`}`), at), v)
	}
}
