package paywall

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/crypto/mldsa65"
)

// Answer promises: a seller states, in the offers it already signs, what
// a paid answer will be, in three plain terms a program can check:
//
//   - it is not empty;
//   - it is JSON holding these fields;
//   - one of its fields is a time no older than a bound.
//
// The promise rides in the signed offers that exist already, and nowhere
// else: the standard x402 offer (OfferPayload.Answer, the JWS signed with
// --offer-receipt-key) and, for an escrowed call, the signed escrow offer
// (SignedEscrowOffer.Answer). An offer with no promise signs the same
// bytes as before.
//
// Who holds the seller to it:
//
//   - the seller's own paywall: an upstream answer that breaks the promise
//     is not sent. The buyer gets a 502 (promise_broken), which every
//     scheme counts as not served: the payment may be presented again
//     (the free retry), a Base payment is never settled, and an escrowed
//     call's receipt says 502, which an arbiter refunds;
//   - the buyer: CheckAnswer on what it received, against the promise in
//     the offer the seller signed;
//   - an arbiter, for an escrowed call: a stored response that breaks the
//     promise of the signed offer tied to the escrow is refunded with no
//     claim and no model (the call counts as not served).
//
// A promise says nothing about whether the answer is right. That stays
// with the buyer's judgment and, for escrowed calls, the arbiter's.

const (
	answerPromiseDomain = "aether-x402-answer-promise/v1\n"

	// MaxPromiseFields bounds a promise's fields; MaxPromiseField one
	// field's length.
	MaxPromiseFields = 32
	MaxPromiseField  = 128

	// ErrPromiseBroken is the error of the 502 a paywall answers in place
	// of an upstream answer that breaks its promise.
	ErrPromiseBroken = "promise_broken"

	// Why an answer breaks a promise (PromiseBroken.Reason).
	BrokenEmpty        = "empty"
	BrokenNotJSON      = "not_json"
	BrokenMissingField = "missing_field"
	BrokenNoTimestamp  = "no_timestamp"
	BrokenStale        = "stale"

	// promiseClockSkew is how far in the future a freshness timestamp may
	// be: clocks differ, but an answer dated next week isn't fresh.
	promiseClockSkew = 5 * time.Minute
)

// AnswerPromise is what a seller promises about a paid answer.
type AnswerPromise struct {
	// NonEmpty: the answer has a body, and it isn't JSON null, "", {}
	// or [].
	NonEmpty bool `json:"nonEmpty,omitempty"`
	// Fields: the answer is a JSON object in which each of these is
	// present and not null. A dot steps into an object: "quote.price".
	Fields []string `json:"fields,omitempty"`
	// Freshness: one field of the answer is a time, and it is no older
	// than the bound when the answer is given.
	Freshness *AnswerFreshness `json:"freshness,omitempty"`
}

// AnswerFreshness is a promise's freshness bound.
type AnswerFreshness struct {
	// Field holds the time the answer's data is from: an RFC 3339 string,
	// or a number of unix seconds (or milliseconds).
	Field         string `json:"field"`
	MaxAgeSeconds int64  `json:"maxAgeSeconds"`
}

// Validate says why p can't be signed: a field with a comma or a line
// break would make the signed bytes ambiguous.
func (p *AnswerPromise) Validate() error {
	if p == nil {
		return nil
	}
	if !p.NonEmpty && len(p.Fields) == 0 && p.Freshness == nil {
		return errors.New("answer promise: it promises nothing")
	}
	if len(p.Fields) > MaxPromiseFields {
		return fmt.Errorf("answer promise: %d fields; at most %d", len(p.Fields), MaxPromiseFields)
	}
	check := func(f string) error {
		if f == "" || len(f) > MaxPromiseField || strings.ContainsAny(f, ",\r\n") || strings.HasPrefix(f, ".") || strings.HasSuffix(f, ".") || strings.Contains(f, "..") {
			return fmt.Errorf("answer promise: %q is not a field name (dots step into objects; no commas or line breaks; at most %d bytes)", f, MaxPromiseField)
		}
		return nil
	}
	seen := map[string]bool{}
	for _, f := range p.Fields {
		if err := check(f); err != nil {
			return err
		}
		if seen[f] {
			return fmt.Errorf("answer promise: field %q is named twice", f)
		}
		seen[f] = true
	}
	if fr := p.Freshness; fr != nil {
		if err := check(fr.Field); err != nil {
			return err
		}
		if fr.MaxAgeSeconds <= 0 {
			return errors.New("answer promise: the freshness bound must be positive")
		}
	}
	return nil
}

// PromiseHash is what a signature that covers p commits to: the hex
// SHA-256 of its terms, a line each under a domain line. "" for no
// promise.
func PromiseHash(p *AnswerPromise) string {
	if p == nil {
		return ""
	}
	field, age := "", "0"
	if p.Freshness != nil {
		field, age = p.Freshness.Field, strconv.FormatInt(p.Freshness.MaxAgeSeconds, 10)
	}
	sum := sha256.Sum256(lines(answerPromiseDomain, strconv.FormatBool(p.NonEmpty), strings.Join(p.Fields, ","), field, age))
	return hex.EncodeToString(sum[:])
}

// samePromise reports two promises with the same terms.
func samePromise(a, b *AnswerPromise) bool { return PromiseHash(a) == PromiseHash(b) }

// payloadMap is p as a JWS offer payload carries it.
func (p *AnswerPromise) payloadMap() map[string]any {
	m := map[string]any{}
	if p.NonEmpty {
		m["nonEmpty"] = true
	}
	if len(p.Fields) > 0 {
		fields := make([]any, len(p.Fields))
		for i, f := range p.Fields {
			fields[i] = f
		}
		m["fields"] = fields
	}
	if p.Freshness != nil {
		m["freshness"] = map[string]any{"field": p.Freshness.Field, "maxAgeSeconds": p.Freshness.MaxAgeSeconds}
	}
	return m
}

// promiseFromPayload reads a JWS offer payload's "answer" (nil if the
// offer promises nothing).
func promiseFromPayload(v any) (*AnswerPromise, error) {
	if v == nil {
		return nil, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var p AnswerPromise
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		// A term this code doesn't know is a promise it can't check, and
		// must not be read as a weaker one.
		return nil, fmt.Errorf("answer promise: %w", err)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// PromiseBroken is how an answer breaks a promise.
type PromiseBroken struct {
	Reason string // BrokenEmpty, BrokenNotJSON, BrokenMissingField, BrokenNoTimestamp or BrokenStale
	Field  string // the field, for a missing or stale one
	Detail string
}

func (b *PromiseBroken) Error() string { return "the answer breaks the seller's promise: " + b.Detail }

// AnswerSpace reports the characters trimmed from both ends of an answer
// before it is held to a promise, and of a transaction hash before it
// names a purchase. The set is written out, the same in the Go,
// TypeScript and Python code, because each language's own "trim" takes a
// different one: this is Unicode's White_Space (as Go's unicode.IsSpace),
// without U+FEFF (which JavaScript trims) and without U+001C to U+001F
// (which Python strips).
func AnswerSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x85, 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

// CheckAnswer holds a paid answer to p: nil if it keeps the promise, or
// if there is nothing to hold it to: no promise, or a status that is
// "not served" already (Unserved: 5xx or 403), which nobody is charged
// for. Every other status is held to the promise, 404, 400 and 429
// included: an answer the buyer would be charged for is the promised
// one, or it is not served. at is when the answer was given: now for a
// paywall or a buyer; an arbiter uses BrokenAround.
func (p *AnswerPromise) CheckAnswer(status int, body []byte, at time.Time) *PromiseBroken {
	if p == nil || Unserved(status) {
		return nil
	}
	trimmed := bytes.TrimFunc(body, AnswerSpace)
	if p.NonEmpty || len(p.Fields) > 0 || p.Freshness != nil {
		if len(trimmed) == 0 {
			return &PromiseBroken{Reason: BrokenEmpty, Detail: "it is empty"}
		}
	}
	if p.NonEmpty {
		switch string(trimmed) {
		case "null", `""`, "{}", "[]":
			return &PromiseBroken{Reason: BrokenEmpty, Detail: "it is an empty JSON value (" + string(trimmed) + ")"}
		}
	}
	if len(p.Fields) == 0 && p.Freshness == nil {
		return nil
	}
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	// One JSON object and nothing after it: what any JSON parser reads
	// the same way.
	// (Decoder.More is no test of that: it reads a stray "]" or "}" as
	// the end.)
	err := dec.Decode(&doc)
	if err == nil {
		if _, more := dec.Token(); more != io.EOF {
			err = errors.New("data after the JSON object")
		}
	}
	if err != nil || doc == nil {
		return &PromiseBroken{Reason: BrokenNotJSON, Detail: "it is not a JSON object, so it holds none of the promised fields"}
	}
	for _, f := range p.Fields {
		if v, ok := lookupField(doc, f); !ok || v == nil {
			return &PromiseBroken{Reason: BrokenMissingField, Field: f, Detail: fmt.Sprintf("the promised field %q is missing", f)}
		}
	}
	if fr := p.Freshness; fr != nil {
		v, ok := lookupField(doc, fr.Field)
		if !ok || v == nil {
			return &PromiseBroken{Reason: BrokenNoTimestamp, Field: fr.Field, Detail: fmt.Sprintf("the field %q, which says how fresh it is, is missing", fr.Field)}
		}
		t, ok := answerTime(v)
		if !ok {
			return &PromiseBroken{Reason: BrokenNoTimestamp, Field: fr.Field, Detail: fmt.Sprintf("the field %q is not a time (RFC 3339, or unix seconds)", fr.Field)}
		}
		if age := at.Sub(t); age > time.Duration(fr.MaxAgeSeconds)*time.Second {
			return &PromiseBroken{Reason: BrokenStale, Field: fr.Field, Detail: fmt.Sprintf("it is %s old by its own %q; the promise is at most %ds", age.Round(time.Second), fr.Field, fr.MaxAgeSeconds)}
		} else if age < -promiseClockSkew {
			return &PromiseBroken{Reason: BrokenStale, Field: fr.Field, Detail: fmt.Sprintf("its %q is %s in the future", fr.Field, (-age).Round(time.Second))}
		}
	}
	return nil
}

// BrokenAround holds an answer to p as CheckAnswer does, for a checker
// that knows when the answer was given only to within slack: an arbiter,
// which has the receipt's time in whole seconds where the paywall
// checked against its clock. The promise is broken only if it is broken
// at both ends of that span, so an answer the paywall rightly served
// right at a bound is not refunded on the rounding.
func (p *AnswerPromise) BrokenAround(status int, body []byte, at time.Time, slack time.Duration) *PromiseBroken {
	b := p.CheckAnswer(status, body, at)
	if b == nil || p.CheckAnswer(status, body, at.Add(-slack)) == nil || p.CheckAnswer(status, body, at.Add(slack)) == nil {
		return nil
	}
	return b
}

func lookupField(doc map[string]any, path string) (any, bool) {
	var cur any = doc
	for _, step := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[step]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// answerTime reads a freshness field: an RFC 3339 string, or unix
// seconds (milliseconds past the year 5000 in seconds).
func answerTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case string:
		if t, err := time.Parse(time.RFC3339Nano, x); err == nil {
			return t, true
		}
		if !plainNumber(x) {
			return time.Time{}, false
		}
		if n, err := strconv.ParseFloat(x, 64); err == nil {
			return unixTime(n)
		}
	case json.Number:
		if n, err := x.Float64(); err == nil {
			return unixTime(n)
		}
	case float64:
		return unixTime(x)
	}
	return time.Time{}, false
}

// plainNumber reports a decimal number as JSON writes one, with an
// optional sign: digits, an optional fraction and an optional exponent.
// strconv.ParseFloat alone also takes "inf", "NaN", hex and underscores,
// which other languages' parsers don't.
func plainNumber(s string) bool {
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	digits := func() int {
		n := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i, n = i+1, n+1
		}
		return n
	}
	whole := digits()
	frac := 0
	if i < len(s) && s[i] == '.' {
		i++
		frac = digits()
	}
	if whole+frac == 0 {
		return false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if digits() == 0 {
			return false
		}
	}
	return i == len(s)
}

func unixTime(n float64) (time.Time, bool) {
	if math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 {
		return time.Time{}, false
	}
	if n > 1e11 { // milliseconds
		n /= 1000
	}
	sec := int64(n)
	return time.Unix(sec, int64((n-float64(sec))*1e9)), true
}

// promiseBrokenBody is the 502 a paywall answers in place of an answer
// that breaks its promise.
func promiseBrokenBody(b *PromiseBroken) []byte {
	out, _ := json.Marshal(map[string]string{
		"error":   ErrPromiseBroken,
		"reason":  b.Reason,
		"field":   b.Field,
		"message": "the upstream's answer broke this service's signed promise (" + b.Detail + "), so it was not served: the same payment may be presented again, and nothing was settled for it",
	})
	return append(out, '\n')
}

// IsPromiseBroken reports a paywall's promise_broken answer and why.
func IsPromiseBroken(status int, body []byte) (reason string, ok bool) {
	if status != 502 {
		return "", false
	}
	var e struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(body, &e) != nil || e.Error != ErrPromiseBroken {
		return "", false
	}
	return e.Reason, true
}

// OfferPromise is the buyer's read of a 402: the promise the seller
// signed in its standard x402 offer for accepts[index] (the JWS in
// extensions["offer-receipt"], signed with --offer-receipt-key). nil
// with no error if the seller promises nothing. pub, if set, is the
// offer key the buyer expects; otherwise the key in the JWS header is
// used, and the returned ParsedJWS names it: the X-OFFER-RECEIPT-KEY
// authorization of a paid response (CheckAuthorization) ties that key to
// the payee.
//
// A promise named in the offer's plain extra.answer that no signed offer
// carries is an error, not a promise: nothing holds the seller to it.
func OfferPromise(pr *PaymentRequired, index int, pub *mldsa65.PublicKey) (*AnswerPromise, *ParsedJWS, error) {
	if pr == nil || index < 0 || index >= len(pr.Accepts) {
		return nil, nil, errors.New("no such offer")
	}
	accept := pr.Accepts[index]
	plain := accept.Extra.Answer
	if err := plain.Validate(); err != nil {
		return nil, nil, err
	}
	var info OfferReceiptInfo
	if ext, ok := pr.Extensions[OfferReceiptExtension]; ok {
		raw, err := json.Marshal(ext)
		if err != nil {
			return nil, nil, err
		}
		var wrap OfferReceiptExtensionObject
		if err := json.Unmarshal(raw, &wrap); err != nil {
			return nil, nil, fmt.Errorf("offer-receipt extension: %w", err)
		}
		info = wrap.Info
	}
	for _, art := range info.Offers {
		if art.AcceptIndex == nil || *art.AcceptIndex != index {
			continue
		}
		parsed, o, err := VerifyOffer(art.Signature, pub)
		if err != nil {
			return nil, nil, err
		}
		if o.PayTo != accept.PayTo || o.Scheme != accept.Scheme || o.Network != CAIP2Network(accept.Network) {
			return nil, nil, errors.New("the signed offer is for other terms than the offer it is attached to")
		}
		if !samePromise(o.Answer, plain) {
			return nil, nil, errors.New("the offer's answer promise is not the one the seller signed")
		}
		return o.Answer, parsed, nil
	}
	if plain != nil {
		return nil, nil, errors.New("the offer names an answer promise, but no signed offer carries it: it binds nobody")
	}
	return nil, nil, nil
}
