package vectors

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/crypto/mldsa65"
	"github.com/whoyoujoshin/aether/paywall"
)

// clients/testdata/promises.json and paidretrieval.json: answer promises
// (docs/ANSWER-PROMISES.md) and pay-once retrieval
// (docs/PAID-RETRIEVAL.md) as package paywall makes and checks them, for
// the TypeScript and Python buyers. Signing is deterministic, so every
// header and JWS is byte for byte. Regenerate with go test
// ./clients/vectors -update-vectors.

type npHash struct {
	Promise *paywall.AnswerPromise `json:"promise"`
	Hash    string                 `json:"hash"`
}

type npValid struct {
	Name    string                 `json:"name"`
	Promise *paywall.AnswerPromise `json:"promise"`
	OK      bool                   `json:"ok"`
}

type npCheck struct {
	Name    string                 `json:"name"`
	Promise *paywall.AnswerPromise `json:"promise"`
	Status  int                    `json:"status"`
	Body    string                 `json:"body"`
	At      int64                  `json:"at"` // unix seconds: when the answer was given
	Broken  bool                   `json:"broken"`
	Reason  string                 `json:"reason,omitempty"`
	Field   string                 `json:"field,omitempty"`
}

type npRefusal struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

type npEscrowOffer struct {
	Name    string                    `json:"name"`
	Offer   paywall.SignedEscrowOffer `json:"offer"`
	Message string                    `json:"message"` // the text signed
	Encoded string                    `json:"encoded"` // extra.signedOffer
	Valid   bool                      `json:"valid"`   // signed for its payTo
	// The plain offer the signed one came with, and whether a buyer takes
	// the signed one as its signed form (Readable false: the plain offer
	// itself is refused).
	Requirements paywall.PaymentRequirements `json:"requirements"`
	Readable     bool                        `json:"readable"`
	Matches      bool                        `json:"matches"`
}

type npJWSOffer struct {
	Name string `json:"name"`
	// PaymentRequired is the 402's body, as sent.
	PaymentRequired json.RawMessage `json:"paymentRequired"`
	Index           int             `json:"index"`
	// PubKey, if set, is the offer key the buyer expects (base64).
	PubKey  string                 `json:"pubKey,omitempty"`
	OK      bool                   `json:"ok"`
	Promise *paywall.AnswerPromise `json:"promise"` // what the seller signed; null for none
	Kid     string                 `json:"kid,omitempty"`
}

type promiseVectors struct {
	Comment          string          `json:"comment"`
	ErrPromiseBroken string          `json:"errPromiseBroken"`
	Reasons          []string        `json:"reasons"`
	MaxFields        int             `json:"maxFields"`
	MaxField         int             `json:"maxField"`
	OfferExtension   string          `json:"offerExtension"`
	Alg              string          `json:"alg"`
	Keys             []ecKey         `json:"keys"`
	OfferKeySeed     string          `json:"offerKeySeed"` // ML-DSA-65
	OfferKey         string          `json:"offerKey"`     // its public key, base64
	Hashes           []npHash        `json:"hashes"`
	Validate         []npValid       `json:"validate"`
	Checks           []npCheck       `json:"checks"`
	Refusals         []npRefusal     `json:"refusals"`
	EscrowOffers     []npEscrowOffer `json:"escrowOffers"`
	JWSOffers        []npJWSOffer    `json:"jwsOffers"`
}

func narrowKeys(names ...string) (map[string]*mldsa.PrivKey, map[string]string, []ecKey) {
	keys, addr, out := map[string]*mldsa.PrivKey{}, map[string]string{}, []ecKey{}
	for i, name := range names {
		sk := &mldsa.PrivKey{Key: bytes.Repeat([]byte{byte(0x50 + i)}, mldsa.SeedSize)}
		keys[name], addr[name] = sk, sdk.AccAddress(sk.PubKey().Address()).String()
		out = append(out, ecKey{Name: name, Seed: hex.EncodeToString(sk.Key), Address: addr[name]})
	}
	return keys, addr, out
}

func buildPromises(t *testing.T) promiseVectors {
	const network, at = "aether-1", int64(1_800_000_000)
	v := promiseVectors{
		Comment:          "go test ./clients/vectors -update-vectors regenerates this from package paywall",
		ErrPromiseBroken: paywall.ErrPromiseBroken,
		Reasons:          []string{paywall.BrokenEmpty, paywall.BrokenNotJSON, paywall.BrokenMissingField, paywall.BrokenNoTimestamp, paywall.BrokenStale},
		MaxFields:        paywall.MaxPromiseFields, MaxField: paywall.MaxPromiseField,
		OfferExtension: paywall.OfferReceiptExtension, Alg: mldsa65.Alg,
	}
	keys, addr, list := narrowKeys("seller", "buyer", "arbiter", "stranger")
	v.Keys = list
	signer := func(name string) paywall.Signer {
		return func(msg []byte) ([]byte, []byte, error) {
			s, err := keys[name].Sign(msg)
			return s, keys[name].PubKey().Bytes(), err
		}
	}

	fresh := func(field string, age int64) *paywall.AnswerFreshness {
		return &paywall.AnswerFreshness{Field: field, MaxAgeSeconds: age}
	}
	full := &paywall.AnswerPromise{NonEmpty: true, Fields: []string{"price", "quote.venue"}, Freshness: fresh("asOf", 60)}

	// Hashes: what a signature over a promise commits to.
	for _, p := range []*paywall.AnswerPromise{
		{NonEmpty: true},
		{Fields: []string{"price"}},
		{Fields: []string{"price", "quote.venue"}},
		{Fields: []string{"quote.venue", "price"}},
		{Freshness: fresh("asOf", 60)},
		{NonEmpty: true, Freshness: fresh("data.updatedAt", 86400)},
		full,
		{NonEmpty: true, Fields: []string{"prix", "état"}},
	} {
		require.NoError(t, p.Validate())
		v.Hashes = append(v.Hashes, npHash{Promise: p, Hash: paywall.PromiseHash(p)})
	}

	// Promises that can and can't be signed.
	many := make([]string, paywall.MaxPromiseFields+1)
	for i := range many {
		many[i] = "f" + strings.Repeat("x", i)
	}
	valid := func(name string, p *paywall.AnswerPromise) {
		v.Validate = append(v.Validate, npValid{Name: name, Promise: p, OK: p.Validate() == nil})
	}
	valid("everything", full)
	valid("non-empty alone", &paywall.AnswerPromise{NonEmpty: true})
	valid("the most fields", &paywall.AnswerPromise{Fields: many[:paywall.MaxPromiseFields]})
	valid("a field of the longest length", &paywall.AnswerPromise{Fields: []string{strings.Repeat("a", paywall.MaxPromiseField)}})
	valid("nothing promised", &paywall.AnswerPromise{})
	valid("too many fields", &paywall.AnswerPromise{Fields: many})
	valid("an empty field", &paywall.AnswerPromise{Fields: []string{""}})
	valid("a field too long", &paywall.AnswerPromise{Fields: []string{strings.Repeat("a", paywall.MaxPromiseField+1)}})
	valid("a field too long in bytes", &paywall.AnswerPromise{Fields: []string{strings.Repeat("é", paywall.MaxPromiseField/2+1)}})
	valid("a comma in a field", &paywall.AnswerPromise{Fields: []string{"a,b"}})
	valid("a line break in a field", &paywall.AnswerPromise{Fields: []string{"a\nb"}})
	valid("a carriage return in a field", &paywall.AnswerPromise{Fields: []string{"a\rb"}})
	valid("a leading dot", &paywall.AnswerPromise{Fields: []string{".a"}})
	valid("a trailing dot", &paywall.AnswerPromise{Fields: []string{"a."}})
	valid("two dots", &paywall.AnswerPromise{Fields: []string{"a..b"}})
	valid("a field twice", &paywall.AnswerPromise{Fields: []string{"a", "a"}})
	valid("freshness with no field", &paywall.AnswerPromise{Freshness: fresh("", 60)})
	valid("freshness with no bound", &paywall.AnswerPromise{Freshness: fresh("asOf", 0)})
	valid("freshness with a negative bound", &paywall.AnswerPromise{Freshness: fresh("asOf", -1)})
	valid("freshness with a comma in its field", &paywall.AnswerPromise{Freshness: fresh("as,of", 60)})

	// Answers held to promises.
	rfc := func(d int64) string { return time.Unix(at-d, 0).UTC().Format(time.RFC3339) }
	check := func(name string, p *paywall.AnswerPromise, status int, body string) {
		c := npCheck{Name: name, Promise: p, Status: status, Body: body, At: at}
		if b := p.CheckAnswer(status, []byte(body), time.Unix(at, 0)); b != nil {
			c.Broken, c.Reason, c.Field = true, b.Reason, b.Field
		}
		v.Checks = append(v.Checks, c)
	}
	nonEmpty := &paywall.AnswerPromise{NonEmpty: true}
	fields := &paywall.AnswerPromise{Fields: []string{"price", "quote.venue"}}
	freshP := &paywall.AnswerPromise{Freshness: fresh("asOf", 60)}
	check("kept: everything", full, 200, `{"price":"1.25","quote":{"venue":"osmosis"},"asOf":"`+rfc(10)+`"}`)
	check("kept: non-empty text", nonEmpty, 200, "hello")
	check("kept: a 201", nonEmpty, 201, "made")
	check("empty body", nonEmpty, 200, "")
	check("only white space", nonEmpty, 200, " \n\t ")
	check("JSON null", nonEmpty, 200, "null")
	check("JSON empty string", nonEmpty, 200, `""`)
	check("JSON empty object", nonEmpty, 200, " {} ")
	check("JSON empty array", nonEmpty, 200, "[]")
	check("kept: an object with spaces inside is not the empty object", nonEmpty, 200, "{ }")
	check("kept: zero is an answer", nonEmpty, 200, "0")
	// What nobody is charged for (5xx, 403) is not held to the promise;
	// every other status is.
	for _, status := range []int{500, 502, 503, 599, 403} {
		check(fmt.Sprintf("a %d is not held to the promise", status), full, status, "")
	}
	for _, status := range []int{404, 400, 429, 401, 402, 409, 204, 302, 304, 100, 199, 300, 499} {
		check(fmt.Sprintf("an empty %d breaks it", status), full, status, "")
	}
	check("a 404 with an error body breaks it", full, 404, `{"error":"no such pair"}`)
	check("a 404 with an error body is non-empty", nonEmpty, 404, `{"error":"no such pair"}`)
	check("kept: a 404 that holds the promised answer", full, 404, `{"price":"1.25","quote":{"venue":"osmosis"},"asOf":"`+rfc(10)+`"}`)
	// The space trimmed around an answer is one written-out set.
	for _, r := range []rune{'\t', '\n', '\v', '\f', '\r', ' ', 0x85, 0xA0, 0x1680, 0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200A, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000} {
		require.True(t, paywall.AnswerSpace(r))
		check(fmt.Sprintf("space: U+%04X alone is an empty answer", r), nonEmpty, 200, string(r))
		check(fmt.Sprintf("space: kept, U+%04X around the answer is trimmed", r), fields, 200, string(r)+`{"price":1,"quote":{"venue":"x"}}`+string(r)+string(r))
	}
	for _, r := range []rune{0xFEFF, 0x1C, 0x1D, 0x1E, 0x1F, 0x200B, 0x180E, 0x2060, 0x0, 0x8, 0x7F, 0xFFFD} {
		require.False(t, paywall.AnswerSpace(r))
		check(fmt.Sprintf("not space: kept, U+%04X alone is an answer", r), nonEmpty, 200, string(r))
		check(fmt.Sprintf("not space: U+%04X before the answer is not trimmed", r), fields, 200, string(r)+`{"price":1,"quote":{"venue":"x"}}`)
		check(fmt.Sprintf("not space: U+%04X after the answer is not trimmed", r), fields, 200, `{"price":1,"quote":{"venue":"x"}}`+string(r))
		check(fmt.Sprintf("not space: kept, U+%04X then the empty object is not the empty object", r), nonEmpty, 200, string(r)+"{}")
	}
	check("space: a mix around the empty object", nonEmpty, 200, "\u3000\u2028 {}\u00a0\u0085\n")
	check("fields: an empty body", fields, 200, "")
	check("fields: not JSON", fields, 200, "price: 1.25")
	check("fields: an array", fields, 200, `[{"price":1}]`)
	check("fields: JSON null", fields, 200, "null")
	check("fields: a string", fields, 200, `"price"`)
	check("fields: something after the object", fields, 200, `{"price":1,"quote":{"venue":"x"}} trailing`)
	check("fields: a stray bracket after the object", fields, 200, `{"price":1,"quote":{"venue":"x"}}]`)
	check("fields: a stray brace after the object", fields, 200, `{"price":1,"quote":{"venue":"x"}}}`)
	check("fields: a comma after the object", fields, 200, `{"price":1,"quote":{"venue":"x"}},`)
	check("fields: a key twice, the last one counts", fields, 200, `{"price":null,"price":1,"quote":{"venue":"x"}}`)
	check("fields: a key twice, the last one null", fields, 200, `{"price":1,"price":null,"quote":{"venue":"x"}}`)
	check("fresh: a number too big for a float", freshP, 200, `{"asOf":1e999}`)
	check("fields: two objects", fields, 200, `{"price":1,"quote":{"venue":"x"}}{"price":2}`)
	check("fields: kept, with white space around", fields, 200, "\n  {\"price\":0,\"quote\":{\"venue\":\"\"}}\n")
	check("fields: kept, false and zero are present", fields, 200, `{"price":false,"quote":{"venue":0}}`)
	check("fields: the first is missing", fields, 200, `{"quote":{"venue":"x"}}`)
	check("fields: one is null", fields, 200, `{"price":null,"quote":{"venue":"x"}}`)
	check("fields: the nested one is missing", fields, 200, `{"price":1,"quote":{}}`)
	check("fields: the nested one's parent is not an object", fields, 200, `{"price":1,"quote":"x"}`)
	check("fields: the nested one's parent is an array", fields, 200, `{"price":1,"quote":[{"venue":"x"}]}`)
	check("fields: a dotted key is not a path", fields, 200, `{"price":1,"quote.venue":"x"}`)
	check("fresh: kept, RFC 3339", freshP, 200, `{"asOf":"`+rfc(59)+`"}`)
	check("fresh: kept, exactly at the bound", freshP, 200, `{"asOf":"`+rfc(60)+`"}`)
	check("fresh: one second past the bound", freshP, 200, `{"asOf":"`+rfc(61)+`"}`)
	check("fresh: kept, with fractions and an offset", freshP, 200, `{"asOf":"`+time.Unix(at-30, 250_000_000).In(time.FixedZone("", 2*3600)).Format(time.RFC3339Nano)+`"}`)
	check("fresh: kept, a negative offset", freshP, 200, `{"asOf":"`+time.Unix(at-30, 0).In(time.FixedZone("", -(5*3600+30*60))).Format(time.RFC3339)+`"}`)
	check("fresh: kept, unix seconds", freshP, 200, `{"asOf":1799999990}`)
	check("fresh: stale, unix seconds", freshP, 200, `{"asOf":1799999000}`)
	check("fresh: kept, unix milliseconds", freshP, 200, `{"asOf":1799999990000}`)
	check("fresh: stale, unix milliseconds", freshP, 200, `{"asOf":1799999000000}`)
	check("fresh: kept, unix seconds with a fraction", freshP, 200, `{"asOf":1799999990.5}`)
	check("fresh: kept, unix seconds in a string", freshP, 200, `{"asOf":"1799999990"}`)
	check("fresh: kept, an exponent in a string", freshP, 200, `{"asOf":"1.79999999e9"}`)
	check("fresh: kept, an exponent", freshP, 200, `{"asOf":1.79999999e9}`)
	check("fresh: kept, a comma before the fraction", freshP, 200, `{"asOf":"`+strings.Replace(time.Unix(at-30, 500_000_000).UTC().Format(time.RFC3339Nano), ".", ",", 1)+`"}`)
	check("fresh: kept, the widest offset", freshP, 200, `{"asOf":"`+time.Unix(at-30+24*3600+60*60, 0).UTC().Format("2006-01-02T15:04:05")+`+24:60"}`)
	check("fresh: an offset too wide is not a time", freshP, 200, `{"asOf":"2027-01-15T08:00:00+25:00"}`)
	check("fresh: a lower-case t is not a time", freshP, 200, `{"asOf":"2027-01-15t08:00:00Z"}`)
	check("fresh: a lower-case z is not a time", freshP, 200, `{"asOf":"2027-01-15T08:00:00z"}`)
	check("fresh: a day the month doesn't have is not a time", freshP, 200, `{"asOf":"2027-06-31T08:00:00Z"}`)
	check("fresh: second 60 is not a time", freshP, 200, `{"asOf":"2027-01-15T08:00:60Z"}`)
	check("fresh: hour 24 is not a time", freshP, 200, `{"asOf":"2027-01-15T24:00:00Z"}`)
	check("fresh: a space for the T is not a time", freshP, 200, `{"asOf":"2027-01-15 08:00:00Z"}`)
	check("fresh: stale, year 1", freshP, 200, `{"asOf":"0001-01-01T00:00:00Z"}`)
	check("fresh: stale, year 0", freshP, 200, `{"asOf":"0000-02-29T00:00:00Z"}`)
	check("fresh: stale, year 99", freshP, 200, `{"asOf":"0099-12-31T23:59:59Z"}`)
	check("fresh: February 29 in a year without one is not a time", freshP, 200, `{"asOf":"2027-02-29T00:00:00Z"}`)
	check("fresh: kept, February 29 in a leap year", &paywall.AnswerPromise{Freshness: fresh("asOf", 100_000_000)}, 200, `{"asOf":"2024-02-29T12:00:00Z"}`)
	check("fresh: a bare NaN is not JSON", freshP, 200, `{"asOf":NaN}`)
	check("fresh: a number too big for a float is not a time", freshP, 200, `{"asOf":"1e999"}`)
	check("fresh: inf is not a time", freshP, 200, `{"asOf":"inf"}`)
	check("fresh: NaN is not a time", freshP, 200, `{"asOf":"NaN"}`)
	check("fresh: underscores are not a number", freshP, 200, `{"asOf":"1_799_999_990"}`)
	check("fresh: hex is not a number", freshP, 200, `{"asOf":"0x6b49d1f6"}`)
	check("fresh: a number with a space is not a time", freshP, 200, `{"asOf":" 1799999990"}`)
	check("fresh: kept, a little in the future", freshP, 200, `{"asOf":"`+rfc(-299)+`"}`)
	check("fresh: too far in the future", freshP, 200, `{"asOf":"`+rfc(-301)+`"}`)
	check("fresh: the field is missing", freshP, 200, `{"price":1}`)
	check("fresh: the field is null", freshP, 200, `{"asOf":null}`)
	check("fresh: the field is not a time", freshP, 200, `{"asOf":"yesterday"}`)
	check("fresh: a date alone is not a time", freshP, 200, `{"asOf":"2027-01-15"}`)
	check("fresh: a time without a zone is not a time", freshP, 200, `{"asOf":"2027-01-15T08:00:00"}`)
	check("fresh: true is not a time", freshP, 200, `{"asOf":true}`)
	check("fresh: zero is not a time", freshP, 200, `{"asOf":0}`)
	check("fresh: a negative number is not a time", freshP, 200, `{"asOf":-5}`)
	check("fresh: an object is not a time", freshP, 200, `{"asOf":{"t":1799999990}}`)
	check("fresh: not JSON", freshP, 200, "as of now")
	check("fresh: a nested field", &paywall.AnswerPromise{Freshness: fresh("data.updatedAt", 60)}, 200, `{"data":{"updatedAt":"`+rfc(5)+`"}}`)
	check("everything: stale though the fields are there", full, 200, `{"price":"1.25","quote":{"venue":"osmosis"},"asOf":"`+rfc(3600)+`"}`)
	check("everything: a field missing is told before staleness", full, 200, `{"quote":{"venue":"osmosis"},"asOf":"`+rfc(3600)+`"}`)
	check("no promise holds nothing", nil, 200, "")

	// A paywall's 502 in place of an answer that broke its promise.
	for _, c := range []struct {
		status int
		body   string
	}{
		{502, `{"error":"promise_broken","reason":"stale","field":"asOf","message":"..."}` + "\n"},
		{502, `{"error":"promise_broken","reason":"empty","field":"","message":"..."}`},
		{502, `{"error":"bad_gateway"}`},
		{502, `upstream down`},
		{502, ``},
		{500, `{"error":"promise_broken","reason":"stale"}`},
		{200, `{"error":"promise_broken","reason":"stale"}`},
		{502, `{"error":"promise_broken"}`},
	} {
		reason, ok := paywall.IsPromiseBroken(c.status, []byte(c.body))
		v.Refusals = append(v.Refusals, npRefusal{Status: c.status, Body: c.body, OK: ok, Reason: reason})
	}

	// Signed escrow offers that carry a promise, beside the plain offer
	// of the same 402.
	const invoice = "x402-example-invoice-0002"
	plain := func(answer *paywall.AnswerPromise) paywall.PaymentRequirements {
		return paywall.PaymentRequirements{
			Scheme: paywall.SchemeEscrow, Network: network, MaxAmountRequired: "20000000", Resource: "https://api.example/quote",
			PayTo: addr["seller"], Asset: "uaeth", MaxTimeoutSeconds: 86400,
			Extra: paywall.Extra{Invoice: invoice, Arbiters: []string{addr["arbiter"]}, DisputeWindowSeconds: 3600, MaxEscrowSeconds: 4200,
				OnExpiry: paywall.OnExpiryRelease, CallPath: paywall.CallPathPrefix, CallURL: "https://api.example/x402/call/", Answer: answer},
		}
	}
	escrowOffer := func(name, key string, signedAnswer, plainAnswer *paywall.AnswerPromise, after func(*paywall.SignedEscrowOffer)) {
		o := paywall.SignedEscrowOffer{Network: network, PayTo: addr["seller"], Invoice: invoice, Arbiters: []string{addr["arbiter"]},
			WindowSeconds: 3600, MaxSeconds: 4200, CallURL: "https://api.example/x402/call/", At: at, Answer: signedAnswer}
		sig, pub, err := signer(key)(paywall.EscrowOfferMessage(o))
		require.NoError(t, err)
		o.Signer, o.Signature = base64.StdEncoding.EncodeToString(pub), base64.StdEncoding.EncodeToString(sig)
		msg := string(paywall.EscrowOfferMessage(o))
		if after != nil {
			after(&o)
		}
		enc, err := paywall.EncodeHeader(o)
		require.NoError(t, err)
		req := plain(plainAnswer)
		req.Extra.SignedOffer = enc
		out := npEscrowOffer{Name: name, Offer: o, Message: msg, Encoded: enc, Valid: o.VerifyWith(context.Background(), nil) == nil, Requirements: req}
		if read, err := paywall.ReadEscrowOffer(req); err == nil {
			out.Readable, out.Matches = true, o.Matches(network, read)
		}
		v.EscrowOffers = append(v.EscrowOffers, out)
	}
	weaker := &paywall.AnswerPromise{NonEmpty: true}
	escrowOffer("with a promise", "seller", full, full, nil)
	escrowOffer("with a promise of one term", "seller", weaker, weaker, nil)
	escrowOffer("no promise: the message is what it always was", "seller", nil, nil, nil)
	escrowOffer("the promise dropped after signing", "seller", full, full, func(o *paywall.SignedEscrowOffer) { o.Answer = nil })
	escrowOffer("the promise weakened after signing", "seller", full, weaker, func(o *paywall.SignedEscrowOffer) { o.Answer = weaker })
	escrowOffer("a promise added after signing", "seller", nil, full, func(o *paywall.SignedEscrowOffer) { o.Answer = full })
	escrowOffer("the freshness bound loosened after signing", "seller", full, full, func(o *paywall.SignedEscrowOffer) {
		o.Answer = &paywall.AnswerPromise{NonEmpty: true, Fields: full.Fields, Freshness: fresh("asOf", 6000)}
	})
	escrowOffer("signed with a promise, the plain offer names none", "seller", full, nil, nil)
	escrowOffer("signed with none, the plain offer names one", "seller", nil, full, nil)
	escrowOffer("signed with one promise, the plain offer names another", "seller", full, weaker, nil)
	escrowOffer("a stranger's, with a promise", "stranger", full, full, nil)
	escrowOffer("a promise that can't be signed, in the signed offer", "seller", full, full, func(o *paywall.SignedEscrowOffer) {
		o.Answer = &paywall.AnswerPromise{Fields: []string{"a,b"}}
	})
	escrowOffer("a promise that can't be signed, in the plain offer", "seller", full, &paywall.AnswerPromise{Fields: []string{"a,b"}}, nil)

	// Standard x402 offers (JWS, ML-DSA-65) that carry a promise.
	offerKey, err := mldsa65.FromSeed(bytes.Repeat([]byte{0x65}, mldsa65.SeedSize))
	require.NoError(t, err)
	otherKey, err := mldsa65.FromSeed(bytes.Repeat([]byte{0x66}, mldsa65.SeedSize))
	require.NoError(t, err)
	v.OfferKeySeed, v.OfferKey = hex.EncodeToString(offerKey.Seed()), base64.StdEncoding.EncodeToString(offerKey.Public().Key)
	cfg := &paywall.OfferReceiptConfig{Key: offerKey}
	accept := func(scheme string, answer *paywall.AnswerPromise) paywall.PaymentRequirements {
		return paywall.PaymentRequirements{Scheme: scheme, Network: network, MaxAmountRequired: "20000", Resource: "https://api.example/quote",
			PayTo: addr["seller"], Asset: "uaeth", MaxTimeoutSeconds: 300, Extra: paywall.Extra{Invoice: "x402-inv", Answer: answer}}
	}
	payload := func(scheme string, answer *paywall.AnswerPromise) paywall.OfferPayload {
		return paywall.OfferPayload{ResourceURL: "https://api.example/quote", Scheme: scheme, Network: paywall.CAIP2Network(network),
			Asset: "uaeth", PayTo: addr["seller"], Amount: "20000", ValidUntil: at + 300, Answer: answer}
	}
	sign := func(p paywall.OfferPayload, index int) paywall.JWSArtifact {
		a, err := paywall.SignOffer(cfg, p, index)
		require.NoError(t, err)
		return a
	}
	// handJWS signs a payload this package would never make: a term it
	// doesn't know, or another alg in the header.
	b64 := base64.RawURLEncoding.EncodeToString
	handJWS := func(key *mldsa65.PrivateKey, alg string, payload map[string]any, index int) paywall.JWSArtifact {
		header, err := json.Marshal(map[string]any{"alg": alg, "kid": key.Public().DIDKey(), "jwk": map[string]any{"kty": "AKP", "alg": mldsa65.Alg, "pub": key.Public().JWK().Pub}})
		require.NoError(t, err)
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		signing := b64(header) + "." + b64(body)
		sig, err := key.Sign([]byte(signing))
		require.NoError(t, err)
		return paywall.JWSArtifact{Format: "jws", AcceptIndex: &index, Signature: signing + "." + b64(sig)}
	}
	rawPayload := func(answer any) map[string]any {
		m := map[string]any{"version": 1, "resourceUrl": "https://api.example/quote", "scheme": paywall.Scheme, "network": paywall.CAIP2Network(network),
			"asset": "uaeth", "payTo": addr["seller"], "amount": "20000"}
		if answer != nil {
			m["answer"] = answer
		}
		return m
	}
	jws := func(name string, accepts []paywall.PaymentRequirements, offers []paywall.JWSArtifact, index int, pub *mldsa65.PublicKey) {
		pr := paywall.PaymentRequired{X402Version: paywall.X402Version, Error: "payment_required", Accepts: accepts}
		if offers != nil {
			pr.Extensions = map[string]any{paywall.OfferReceiptExtension: paywall.OfferReceiptExtensionObject{Info: paywall.OfferReceiptInfo{Offers: offers}}}
		}
		raw, err := json.Marshal(pr)
		require.NoError(t, err)
		// Read it as a buyer does: from the bytes of the 402.
		var got paywall.PaymentRequired
		require.NoError(t, json.Unmarshal(raw, &got))
		out := npJWSOffer{Name: name, PaymentRequired: raw, Index: index}
		if pub != nil {
			out.PubKey = base64.StdEncoding.EncodeToString(pub.Key)
		}
		promise, parsed, err := paywall.OfferPromise(&got, index, pub)
		if err == nil {
			out.OK, out.Promise = true, promise
			if parsed != nil {
				out.Kid = parsed.Kid
			}
		}
		v.JWSOffers = append(v.JWSOffers, out)
	}
	memo, exact := paywall.Scheme, "exact"
	one := func(a *paywall.AnswerPromise) []paywall.PaymentRequirements {
		return []paywall.PaymentRequirements{accept(memo, a)}
	}
	jws("a signed promise", one(full), []paywall.JWSArtifact{sign(payload(memo, full), 0)}, 0, nil)
	jws("a signed promise, with the key the buyer expects", one(full), []paywall.JWSArtifact{sign(payload(memo, full), 0)}, 0, offerKey.Public())
	jws("a signed promise, but not by the key the buyer expects", one(full), []paywall.JWSArtifact{sign(payload(memo, full), 0)}, 0, otherKey.Public())
	jws("a signed offer that promises nothing", one(nil), []paywall.JWSArtifact{sign(payload(memo, nil), 0)}, 0, nil)
	jws("no signed offers, no promise", one(nil), nil, 0, nil)
	jws("a promise no signed offer carries", one(full), nil, 0, nil)
	jws("a promise, and a signed offer for another of the accepts only",
		[]paywall.PaymentRequirements{accept(memo, full), accept(exact, full)}, []paywall.JWSArtifact{sign(payload(exact, full), 1)}, 0, nil)
	jws("the second of two accepts", []paywall.PaymentRequirements{accept(memo, nil), accept(exact, weaker)},
		[]paywall.JWSArtifact{sign(payload(memo, nil), 0), sign(payload(exact, weaker), 1)}, 1, nil)
	jws("the plain promise is weaker than the signed one", one(weaker), []paywall.JWSArtifact{sign(payload(memo, full), 0)}, 0, nil)
	jws("the plain promise is stronger than the signed one", one(full), []paywall.JWSArtifact{sign(payload(memo, weaker), 0)}, 0, nil)
	jws("signed with a promise, the plain offer names none", one(nil), []paywall.JWSArtifact{sign(payload(memo, full), 0)}, 0, nil)
	jws("signed for another payee", one(full), []paywall.JWSArtifact{sign(func() paywall.OfferPayload {
		p := payload(memo, full)
		p.PayTo = addr["stranger"]
		return p
	}(), 0)}, 0, nil)
	jws("signed for another network", one(full), []paywall.JWSArtifact{sign(func() paywall.OfferPayload {
		p := payload(memo, full)
		p.Network = "cosmos:aether-rc-other"
		return p
	}(), 0)}, 0, nil)
	jws("signed for another scheme", one(full), []paywall.JWSArtifact{sign(payload(exact, full), 0)}, 0, nil)
	jws("a term in the signed promise this code doesn't know", one(full),
		[]paywall.JWSArtifact{handJWS(offerKey, mldsa65.Alg, rawPayload(map[string]any{"nonEmpty": true, "fields": []string{"price", "quote.venue"},
			"freshness": map[string]any{"field": "asOf", "maxAgeSeconds": 60}, "schema": "https://example/schema.json"}), 0)}, 0, nil)
	jws("a signed promise of the wrong shape", one(weaker),
		[]paywall.JWSArtifact{handJWS(offerKey, mldsa65.Alg, rawPayload(map[string]any{"nonEmpty": "yes"}), 0)}, 0, nil)
	jws("a signed promise that promises nothing", one(nil),
		[]paywall.JWSArtifact{handJWS(offerKey, mldsa65.Alg, rawPayload(map[string]any{}), 0)}, 0, nil)
	jws("a signed promise, made by hand", one(weaker),
		[]paywall.JWSArtifact{handJWS(offerKey, mldsa65.Alg, rawPayload(map[string]any{"nonEmpty": true}), 0)}, 0, nil)
	jws("another alg in the header", one(weaker),
		[]paywall.JWSArtifact{handJWS(offerKey, "EdDSA", rawPayload(map[string]any{"nonEmpty": true}), 0)}, 0, nil)
	jws("another version of the payload", one(weaker), []paywall.JWSArtifact{handJWS(offerKey, mldsa65.Alg, func() map[string]any {
		m := rawPayload(map[string]any{"nonEmpty": true})
		m["version"] = 2
		return m
	}(), 0)}, 0, nil)
	jws("a required field missing from the payload", one(weaker), []paywall.JWSArtifact{handJWS(offerKey, mldsa65.Alg, func() map[string]any {
		m := rawPayload(map[string]any{"nonEmpty": true})
		delete(m, "amount")
		return m
	}(), 0)}, 0, nil)
	tampered := sign(payload(memo, full), 0)
	parts := strings.Split(tampered.Signature, ".")
	weak, err := json.Marshal(map[string]any{"version": 1, "resourceUrl": "https://api.example/quote", "scheme": memo, "network": paywall.CAIP2Network(network),
		"asset": "uaeth", "payTo": addr["seller"], "amount": "20000", "answer": map[string]any{"nonEmpty": true}})
	require.NoError(t, err)
	tampered.Signature = parts[0] + "." + b64(weak) + "." + parts[2]
	jws("the payload changed after signing", one(weaker), []paywall.JWSArtifact{tampered}, 0, nil)
	short := sign(payload(memo, full), 0)
	short.Signature = short.Signature[:len(short.Signature)-8]
	jws("a truncated signature", one(full), []paywall.JWSArtifact{short}, 0, nil)
	jws("not a JWS", one(full), []paywall.JWSArtifact{{Format: "jws", AcceptIndex: new(int), Signature: "not.a.jws"}}, 0, nil)
	jws("a plain promise that can't be signed", one(&paywall.AnswerPromise{Fields: []string{"a,b"}}), []paywall.JWSArtifact{sign(payload(memo, full), 0)}, 0, nil)
	jws("no such offer", one(full), []paywall.JWSArtifact{sign(payload(memo, full), 0)}, 1, nil)
	return v
}

type nrPurchase struct {
	Network string `json:"network"`
	PayTo   string `json:"payTo"`
	Scheme  string `json:"scheme"`
	Payer   string `json:"payer"`
	Payment string `json:"payment"`
	ID      string `json:"id"`
	// In spellings: whether naming the payment as As gives the same ID.
	As   string `json:"as,omitempty"`
	Same bool   `json:"same,omitempty"`
}

type nrRead struct {
	Key       string `json:"key"`
	Network   string `json:"network"`
	PayTo     string `json:"payTo"`
	ID        string `json:"id"`
	Account   string `json:"account"`
	Timestamp int64  `json:"timestamp"`
	Message   string `json:"message"`
	Header    string `json:"header"` // X-AETHER-PAID-AUTH
}

type nrURL struct {
	Service     string `json:"service"`
	RetrieveURL string `json:"retrieveUrl"`
	ID          string `json:"id"`
	URL         string `json:"url,omitempty"`
	OK          bool   `json:"ok"`
}

type retrievalVectors struct {
	Comment        string       `json:"comment"`
	PaidPath       string       `json:"paidPath"`
	PurchaseHeader string       `json:"purchaseHeader"`
	AuthHeader     string       `json:"authHeader"`
	StatusHeader   string       `json:"statusHeader"`
	TTLSeconds     int64        `json:"ttlSeconds"`
	Errors         []string     `json:"errors"`
	Keys           []ecKey      `json:"keys"`
	Purchases      []nrPurchase `json:"purchases"`
	Spellings      []nrPurchase `json:"spellings"`
	Reads          []nrRead     `json:"reads"`
	URLs           []nrURL      `json:"urls"`
}

func buildRetrieval(t *testing.T) retrievalVectors {
	const network, at = "aether-1", int64(1_800_000_000)
	v := retrievalVectors{
		Comment:  "go test ./clients/vectors -update-vectors regenerates this from package paywall",
		PaidPath: paywall.PaidPathPrefix, PurchaseHeader: paywall.HeaderPurchase, AuthHeader: paywall.HeaderPaidAuth, StatusHeader: paywall.HeaderPaidStatus,
		TTLSeconds: int64(paywall.PaidResponseTTL / time.Second),
		Errors:     []string{paywall.ErrPaidAuthRequired, paywall.ErrPaidAuthReplayed, paywall.ErrNoPurchase},
	}
	keys, addr, list := narrowKeys("seller", "buyer", "stranger")
	v.Keys = list
	const tx = "9F86D081884C7D659A2FEAA0C55AD015A3BF4F1B2B0B822CD15D6C15B0F00A08"
	for _, p := range []nrPurchase{
		{Network: network, PayTo: addr["seller"], Scheme: paywall.Scheme, Payer: addr["buyer"], Payment: tx},
		{Network: network, PayTo: addr["seller"], Scheme: paywall.Scheme, Payer: addr["stranger"], Payment: tx},
		{Network: network, PayTo: addr["stranger"], Scheme: paywall.Scheme, Payer: addr["buyer"], Payment: tx},
		{Network: "aether-rc-test", PayTo: addr["seller"], Scheme: paywall.Scheme, Payer: addr["buyer"], Payment: tx},
		{Network: network, PayTo: addr["seller"], Scheme: paywall.SchemeEscrow, Payer: addr["buyer"], Payment: "42"},
		{Network: network, PayTo: addr["seller"], Scheme: "aether-prepaid", Payer: addr["buyer"], Payment: "req-0001"},
		{Network: network, PayTo: addr["seller"], Scheme: "exact", Payer: addr["buyer"], Payment: tx},
	} {
		p.ID = paywall.PurchaseID(p.Network, p.PayTo, p.Scheme, p.Payer, p.Payment)
		v.Purchases = append(v.Purchases, p)
	}
	// A transaction hash is read as the paywall reads it: trimmed (the
	// answer-space set) and with a to z in upper case. Other payments
	// are taken as they are.
	spelled := func(scheme, payment, same string) {
		p := nrPurchase{Network: network, PayTo: addr["seller"], Scheme: scheme, Payer: addr["buyer"], Payment: payment}
		p.ID = paywall.PurchaseID(p.Network, p.PayTo, p.Scheme, p.Payer, p.Payment)
		p.Same = p.ID == paywall.PurchaseID(p.Network, p.PayTo, p.Scheme, p.Payer, same)
		p.As = same
		v.Spellings = append(v.Spellings, p)
	}
	for _, scheme := range []string{paywall.Scheme, "exact", "upto"} {
		spelled(scheme, strings.ToLower(tx), tx)
		spelled(scheme, "  "+tx+"\n", tx)
		spelled(scheme, "\t"+strings.ToLower(tx)+"\r\n", tx)
		spelled(scheme, "\u3000\u2028"+strings.ToLower(tx)+"\u00a0\u0085", tx)
		spelled(scheme, "9f86D081884c7D659A2FEAA0C55AD015A3BF4F1B2B0B822CD15D6C15B0F00a08", tx)
		spelled(scheme, "\ufeff"+tx, tx)          // not space: another purchase
		spelled(scheme, tx+"\x1f", tx)            // not space
		spelled(scheme, "stra\u00dfe", "STRASSE") // only a to z change case
		spelled(scheme, "stra\u00dfe", "STRA\u00dfE")
		spelled(scheme, "\u0131d", "ID") // a dotless i is not an I
		spelled(scheme, "9f 86", "9F 86")
	}
	for _, scheme := range []string{paywall.SchemeEscrow, "aether-prepaid", "aether-pull"} {
		spelled(scheme, "req-a", "REQ-A")
		spelled(scheme, " req-a ", "req-a")
		spelled(scheme, "req-a", "req-a")
	}
	id := v.Purchases[0].ID
	for _, key := range []string{"buyer", "stranger"} {
		sign := func(msg []byte) ([]byte, []byte, error) {
			s, err := keys[key].Sign(msg)
			return s, keys[key].PubKey().Bytes(), err
		}
		h, err := paywall.EncodePaidAuth(network, addr["seller"], id, addr[key], at, sign)
		require.NoError(t, err)
		v.Reads = append(v.Reads, nrRead{Key: key, Network: network, PayTo: addr["seller"], ID: id, Account: addr[key], Timestamp: at,
			Message: string(paywall.PaidReadMessage(network, addr["seller"], id, addr[key], at)), Header: h})
	}
	for _, c := range []nrURL{
		{Service: "https://api.example/quote", RetrieveURL: "", ID: id},
		{Service: "https://explorer.example/svc/address/report?x=1", RetrieveURL: "https://explorer.example/svc/address/x402/paid/", ID: id},
		{Service: "http://127.0.0.1:8411/quote", RetrieveURL: "", ID: id},
		{Service: "https://api.example/quote", RetrieveURL: "https://elsewhere.example/x402/paid/", ID: id},
		{Service: "https://api.example/quote", RetrieveURL: "http://api.example/x402/paid/", ID: id},
		{Service: "https://api.example/quote", RetrieveURL: "https://api.example/x402/call/", ID: id},
		{Service: "https://api.example/quote", RetrieveURL: "https://api.example/x402/paid/?to=elsewhere", ID: id},
		{Service: "https://api.example/quote", RetrieveURL: "https://api.example/x402/paid/#x", ID: id},
		{Service: "ftp://api.example/quote", RetrieveURL: "", ID: id},
		{Service: "https://api.example/quote", RetrieveURL: "", ID: "42"},
		{Service: "https://api.example/quote", RetrieveURL: "", ID: strings.ToUpper(id)},
		{Service: "https://api.example/quote", RetrieveURL: "", ID: id + "/../x"},
	} {
		u, err := paywall.PaidRecordURL(c.Service, c.RetrieveURL, c.ID)
		c.URL, c.OK = u, err == nil
		v.URLs = append(v.URLs, c)
	}
	return v
}

func checkVectors(t *testing.T, name string, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	require.NoError(t, enc.Encode(v))
	path := filepath.Join("..", "testdata", name)
	if *update {
		require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "run: go test ./clients/vectors -update-vectors")
	require.JSONEq(t, string(want), buf.String(), "the Go implementation no longer produces the vectors in "+name+" that the clients are tested against")
}

func TestPromiseVectors(t *testing.T) {
	v := buildPromises(t)
	// The vectors must show both sides of every rule.
	var kept, broken, jwsOK, jwsBad, offOK, offBad int
	for _, c := range v.Checks {
		if c.Broken {
			broken++
		} else {
			kept++
		}
	}
	for _, o := range v.JWSOffers {
		if o.OK {
			jwsOK++
		} else {
			jwsBad++
		}
	}
	for _, o := range v.EscrowOffers {
		if o.Valid && o.Matches {
			offOK++
		} else {
			offBad++
		}
	}
	require.True(t, kept > 5 && broken > 5 && jwsOK > 3 && jwsBad > 5 && offOK > 1 && offBad > 5)
	checkVectors(t, "promises.json", v)
}

func TestRetrievalVectors(t *testing.T) {
	checkVectors(t, "paidretrieval.json", buildRetrieval(t))
}
