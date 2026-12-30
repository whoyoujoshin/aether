package paywall

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/whoyoujoshin/aether/crypto/mldsa65"
	"github.com/whoyoujoshin/aether/x402"
)

// Standard x402 offer-receipt (JWS, ML-DSA-65). Off unless
// Config.OfferReceipts is set. Existing ML-DSA-44 X-PAYMENT-RECEIPT
// receipts are unchanged.
//
// Placement follows the offer-receipt extension:
//   402:     extensions["offer-receipt"].info.offers[]
//   success: extensions["offer-receipt"].info.receipt
//
// The JWS is format "jws", alg ML-DSA-65 (RFC 9964), payload JCS.
// The public key travels as header jwk so a third party can verify
// offline. jwk proves possession, not that the key may sign for the
// resource; see OfferReceiptAuthorization.

const (
	// OfferReceiptExtension is the x402 extensions key.
	OfferReceiptExtension = "offer-receipt"
	// HeaderOfferReceiptKey carries an optional Aether payee binding
	// of the ML-DSA-65 key (base64 JSON). It is not part of the x402
	// artifact.
	HeaderOfferReceiptKey  = "X-AETHER-OFFER-RECEIPT-KEY"
	offerReceiptAuthDomain = "aether-x402-offer-receipt-key/v1\n"
	offerReceiptVersion    = 1
)

// OfferReceiptConfig signs standard x402 offers and receipts with an
// ML-DSA-65 key. Kid defaults to the key's did:jwk identifier.
type OfferReceiptConfig struct {
	Key *mldsa65.PrivateKey
	Kid string
	// IncludeTransaction puts the payment hash in the receipt payload.
	// Default true: Aether payments are already public on chain, and a
	// receipt without it cannot name the payment.
	IncludeTransaction *bool
	// Authorize, if set, signs an OfferReceiptAuthorization with the
	// payee's own ML-DSA-44 key. A receipt delegate's signature isn't
	// one verifiers accept (CheckAuthorization wants the payee's key), so
	// a payee whose key stays off the server signs one ahead of time
	// instead: Authorization.
	Authorize Signer
	// Authorization, if set, is a binding the payee signed ahead of time
	// (`paywall offer-receipt-authorize`, where the payee's key is). It is
	// served as is, until it expires, and takes the place of Authorize.
	Authorization *OfferReceiptAuthorization
}

// CheckOwnAuthorization confirms a pre-signed authorization is one a
// verifier would accept for this key, kid and payee at now: signed by the
// payee's own key, naming payTo, this public key and kid, and not expired.
func CheckOwnAuthorization(a *OfferReceiptAuthorization, pub *mldsa65.PublicKey, kid, payTo string, now int64) error {
	if a == nil {
		return errors.New("authorization: missing")
	}
	if err := a.VerifySignature(); err != nil {
		return err
	}
	if a.PayTo != payTo {
		return fmt.Errorf("authorization: names payee %s, not %s", a.PayTo, payTo)
	}
	if a.PubKey != base64.StdEncoding.EncodeToString(pub.Key) {
		return errors.New("authorization: binds a different ML-DSA-65 key")
	}
	if a.Kid != kid {
		return fmt.Errorf("authorization: kid %q is not %q", a.Kid, kid)
	}
	if a.Expires <= now {
		return errors.New("authorization: expired")
	}
	direct, err := walletSignsForOffline(a.PayTo, a.PayToPubKey)
	if err != nil {
		return err
	}
	if !direct {
		return errors.New("authorization: not signed by the payee's own key")
	}
	return nil
}

func (c *OfferReceiptConfig) includeTx() bool {
	return c.IncludeTransaction == nil || *c.IncludeTransaction
}

func (c *OfferReceiptConfig) kid() string {
	if c.Kid != "" {
		return c.Kid
	}
	return c.Key.Public().DIDKey()
}

// JWSArtifact is one offer or receipt in JWS format.
type JWSArtifact struct {
	Format      string `json:"format"`
	AcceptIndex *int   `json:"acceptIndex,omitempty"`
	Signature   string `json:"signature"`
}

// OfferReceiptInfo is extensions["offer-receipt"].info.
type OfferReceiptInfo struct {
	Offers  []JWSArtifact `json:"offers,omitempty"`
	Receipt *JWSArtifact  `json:"receipt,omitempty"`
}

// OfferReceiptExtensionObject is the extensions entry.
type OfferReceiptExtensionObject struct {
	Info OfferReceiptInfo `json:"info"`
}

// OfferPayload is the canonical signed offer (x402 offer-receipt §4.2).
type OfferPayload struct {
	Version     int    `json:"version"`
	ResourceURL string `json:"resourceUrl"`
	Scheme      string `json:"scheme"`
	Network     string `json:"network"`
	Asset       string `json:"asset"`
	PayTo       string `json:"payTo"`
	Amount      string `json:"amount"`
	ValidUntil  int64  `json:"validUntil,omitempty"`
	// Answer is what the seller promises about the paid answer
	// (promise.go): an Aether addition to the payload, absent unless the
	// seller promises something.
	Answer *AnswerPromise `json:"answer,omitempty"`
}

// OfferReceiptPayload is the canonical signed receipt (§5.2).
type OfferReceiptPayload struct {
	Version     int    `json:"version"`
	Network     string `json:"network"`
	ResourceURL string `json:"resourceUrl"`
	Payer       string `json:"payer"`
	IssuedAt    int64  `json:"issuedAt"`
	Transaction string `json:"transaction,omitempty"`
}

// OfferReceiptAuthorization binds an ML-DSA-65 receipt key to an Aether
// payee. Signed with the payee's ML-DSA-44 key.
type OfferReceiptAuthorization struct {
	PayTo       string `json:"payTo"`
	Alg         string `json:"alg"`
	PubKey      string `json:"pubKey"` // base64 ML-DSA-65 public key
	Kid         string `json:"kid"`
	Expires     int64  `json:"expires"`
	PayToPubKey string `json:"payToPubKey"`
	Signature   string `json:"signature"`
}

// CAIP2Network maps an Aether chain ID or an already-CAIP-2 network to
// the identifier offer and receipt payloads must carry.
func CAIP2Network(network string) string {
	if strings.Contains(network, ":") {
		return network
	}
	return x402.Network(network)
}

func offerPayloadMap(p OfferPayload) map[string]any {
	m := map[string]any{
		"version":     p.Version,
		"resourceUrl": p.ResourceURL,
		"scheme":      p.Scheme,
		"network":     p.Network,
		"asset":       p.Asset,
		"payTo":       p.PayTo,
		"amount":      p.Amount,
	}
	if p.ValidUntil != 0 {
		m["validUntil"] = p.ValidUntil
	}
	if p.Answer != nil {
		m["answer"] = p.Answer.payloadMap()
	}
	return m
}

func receiptPayloadMap(p OfferReceiptPayload) map[string]any {
	m := map[string]any{
		"version":     p.Version,
		"network":     p.Network,
		"resourceUrl": p.ResourceURL,
		"payer":       p.Payer,
		"issuedAt":    p.IssuedAt,
	}
	if p.Transaction != "" {
		m["transaction"] = p.Transaction
	}
	return m
}

func signJWS(c *OfferReceiptConfig, payload map[string]any) (string, error) {
	header := map[string]any{
		"alg": mldsa65.Alg,
		"kid": c.kid(),
		"jwk": map[string]any{
			"kty": "AKP",
			"alg": mldsa65.Alg,
			"pub": c.Key.Public().JWK().Pub,
		},
	}
	hb, err := jcs(header)
	if err != nil {
		return "", err
	}
	pb, err := jcs(payload)
	if err != nil {
		return "", err
	}
	signing := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(pb)
	sig, err := c.Key.Sign([]byte(signing))
	if err != nil {
		return "", err
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// SignOffer signs one offer payload.
func SignOffer(c *OfferReceiptConfig, p OfferPayload, acceptIndex int) (JWSArtifact, error) {
	if p.Version == 0 {
		p.Version = offerReceiptVersion
	}
	jws, err := signJWS(c, offerPayloadMap(p))
	if err != nil {
		return JWSArtifact{}, err
	}
	idx := acceptIndex
	return JWSArtifact{Format: "jws", AcceptIndex: &idx, Signature: jws}, nil
}

// SignOfferReceipt signs one receipt payload.
func SignOfferReceipt(c *OfferReceiptConfig, p OfferReceiptPayload) (JWSArtifact, error) {
	if p.Version == 0 {
		p.Version = offerReceiptVersion
	}
	jws, err := signJWS(c, receiptPayloadMap(p))
	if err != nil {
		return JWSArtifact{}, err
	}
	return JWSArtifact{Format: "jws", Signature: jws}, nil
}

// ParsedJWS is a decoded offer-receipt JWS.
type ParsedJWS struct {
	Alg     string
	Kid     string
	JWK     *mldsa65.JWK
	Pub     *mldsa65.PublicKey
	Payload map[string]any
	Raw     string
}

type jwsHeader struct {
	Alg string          `json:"alg"`
	Kid string          `json:"kid"`
	JWK json.RawMessage `json:"jwk"`
}

// ParseOfferReceiptJWS decodes a compact JWS and checks its structure.
// It does not verify the signature.
func ParseOfferReceiptJWS(compact string) (*ParsedJWS, error) {
	parts := strings.Split(compact, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, errors.New("jws: compact serialization must have three parts")
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("jws: header is not base64url")
	}
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("jws: payload is not base64url")
	}
	var h jwsHeader
	if err := json.Unmarshal(hb, &h); err != nil {
		return nil, fmt.Errorf("jws: header: %w", err)
	}
	if h.Alg == "" || h.Kid == "" {
		return nil, errors.New("jws: header must include alg and kid")
	}
	var payload map[string]any
	dec := json.NewDecoder(strings.NewReader(string(pb)))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		return nil, fmt.Errorf("jws: payload: %w", err)
	}
	out := &ParsedJWS{Alg: h.Alg, Kid: h.Kid, Payload: payload, Raw: compact}
	if len(h.JWK) > 0 && string(h.JWK) != "null" {
		pub, err := mldsa65.ParseJWK(h.JWK)
		if err != nil {
			return nil, err
		}
		j := pub.JWK()
		out.JWK = &j
		out.Pub = pub
	}
	return out, nil
}

// VerifyOfferReceiptJWS verifies a compact JWS. pub, if set, is the
// expected key; otherwise the header jwk is used. If both are present
// they must be the same key. alg must be ML-DSA-65.
func VerifyOfferReceiptJWS(compact string, pub *mldsa65.PublicKey) (*ParsedJWS, error) {
	p, err := ParseOfferReceiptJWS(compact)
	if err != nil {
		return nil, err
	}
	if p.Alg != mldsa65.Alg {
		return nil, fmt.Errorf("jws: alg %q is not %s", p.Alg, mldsa65.Alg)
	}
	key := pub
	if p.Pub != nil {
		if key != nil && string(key.Key) != string(p.Pub.Key) {
			return nil, errors.New("jws: header jwk does not match the given public key")
		}
		if key == nil {
			key = p.Pub
		}
	}
	if key == nil {
		return nil, errors.New("jws: no public key: pass --pubkey or use a JWS whose header carries jwk")
	}
	parts := strings.Split(compact, ".")
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("jws: signature is not base64url")
	}
	if len(sig) != mldsa65.SignatureSize {
		return nil, fmt.Errorf("jws: signature is %d bytes, want %d", len(sig), mldsa65.SignatureSize)
	}
	signing := parts[0] + "." + parts[1]
	if !key.Verify([]byte(signing), sig) {
		return nil, errors.New("jws: bad signature")
	}
	p.Pub = key
	return p, nil
}

func payloadVersion(m map[string]any) (int, error) {
	v, ok := m["version"]
	if !ok {
		return 0, errors.New("payload: missing version")
	}
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		return int(i), err
	case float64:
		return int(n), nil
	case int:
		return n, nil
	default:
		return 0, errors.New("payload: version is not a number")
	}
}

func payloadString(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func payloadInt64(m map[string]any, k string) int64 {
	switch n := m[k].(type) {
	case json.Number:
		i, _ := n.Int64()
		return i
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	default:
		return 0
	}
}

// VerifyOffer checks a JWS offer: signature, version 1, required fields.
func VerifyOffer(compact string, pub *mldsa65.PublicKey) (*ParsedJWS, OfferPayload, error) {
	p, err := VerifyOfferReceiptJWS(compact, pub)
	if err != nil {
		return nil, OfferPayload{}, err
	}
	ver, err := payloadVersion(p.Payload)
	if err != nil {
		return nil, OfferPayload{}, err
	}
	if ver != offerReceiptVersion {
		return nil, OfferPayload{}, fmt.Errorf("offer: unsupported version %d", ver)
	}
	o := OfferPayload{
		Version: ver, ResourceURL: payloadString(p.Payload, "resourceUrl"),
		Scheme: payloadString(p.Payload, "scheme"), Network: payloadString(p.Payload, "network"),
		Asset: payloadString(p.Payload, "asset"), PayTo: payloadString(p.Payload, "payTo"),
		Amount: payloadString(p.Payload, "amount"), ValidUntil: payloadInt64(p.Payload, "validUntil"),
	}
	if o.ResourceURL == "" || o.Scheme == "" || o.Network == "" || o.Asset == "" || o.PayTo == "" || o.Amount == "" {
		return nil, OfferPayload{}, errors.New("offer: missing a required payload field")
	}
	if o.Answer, err = promiseFromPayload(p.Payload["answer"]); err != nil {
		return nil, OfferPayload{}, fmt.Errorf("offer: %w", err)
	}
	return p, o, nil
}

// VerifyOfferReceipt checks a JWS receipt: signature, version 1, required fields.
func VerifyOfferReceipt(compact string, pub *mldsa65.PublicKey) (*ParsedJWS, OfferReceiptPayload, error) {
	p, err := VerifyOfferReceiptJWS(compact, pub)
	if err != nil {
		return nil, OfferReceiptPayload{}, err
	}
	ver, err := payloadVersion(p.Payload)
	if err != nil {
		return nil, OfferReceiptPayload{}, err
	}
	if ver != offerReceiptVersion {
		return nil, OfferReceiptPayload{}, fmt.Errorf("receipt: unsupported version %d", ver)
	}
	r := OfferReceiptPayload{
		Version: ver, Network: payloadString(p.Payload, "network"),
		ResourceURL: payloadString(p.Payload, "resourceUrl"), Payer: payloadString(p.Payload, "payer"),
		IssuedAt: payloadInt64(p.Payload, "issuedAt"), Transaction: payloadString(p.Payload, "transaction"),
	}
	if r.Network == "" || r.ResourceURL == "" || r.Payer == "" || r.IssuedAt == 0 {
		return nil, OfferReceiptPayload{}, errors.New("receipt: missing a required payload field")
	}
	return p, r, nil
}

// AuthorizationSigningMessage is the byte string a payee signs to bind
// an ML-DSA-65 key.
func AuthorizationSigningMessage(payTo, pubKeyB64, kid string, expires int64) []byte {
	return lines(offerReceiptAuthDomain, payTo, mldsa65.Alg, pubKeyB64, kid, fmt.Sprintf("%d", expires))
}

// NewOfferReceiptAuthorization signs a binding of the ML-DSA-65 key to payTo.
func NewOfferReceiptAuthorization(payTo string, pub *mldsa65.PublicKey, kid string, expires int64, sign Signer) (*OfferReceiptAuthorization, error) {
	pubB64 := base64.StdEncoding.EncodeToString(pub.Key)
	sig, payPub, err := sign(AuthorizationSigningMessage(payTo, pubB64, kid, expires))
	if err != nil {
		return nil, err
	}
	a := &OfferReceiptAuthorization{
		PayTo: payTo, Alg: mldsa65.Alg, PubKey: pubB64, Kid: kid, Expires: expires,
		PayToPubKey: base64.StdEncoding.EncodeToString(payPub),
		Signature:   base64.StdEncoding.EncodeToString(sig),
	}
	if err := a.VerifySignature(); err != nil {
		return nil, err
	}
	return a, nil
}

// VerifySignature checks the ML-DSA-44 signature on the authorization.
// Whether PayToPubKey signs for PayTo is the caller's check (SignsFor).
func (a *OfferReceiptAuthorization) VerifySignature() error {
	if a.Alg != mldsa65.Alg {
		return fmt.Errorf("authorization: alg %q is not %s", a.Alg, mldsa65.Alg)
	}
	pub, err := decodePubKey(a.PayToPubKey)
	if err != nil {
		return fmt.Errorf("authorization: %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(a.Signature)
	if err != nil || !pub.VerifySignature(AuthorizationSigningMessage(a.PayTo, a.PubKey, a.Kid, a.Expires), sig) {
		return errors.New("authorization: bad signature")
	}
	return nil
}

// CheckAuthorization confirms a verified JWS was signed by the key the
// authorization names, and that the authorization is for this payTo.
func CheckAuthorization(a *OfferReceiptAuthorization, parsed *ParsedJWS, payTo string, now int64) error {
	if a == nil {
		return errors.New("authorization: missing")
	}
	if err := a.VerifySignature(); err != nil {
		return err
	}
	if payTo != "" && a.PayTo != payTo {
		return errors.New("authorization: payTo does not match")
	}
	if parsed.Kid != "" && a.Kid != parsed.Kid {
		return errors.New("authorization: kid does not match")
	}
	raw, err := base64.StdEncoding.DecodeString(a.PubKey)
	if err != nil {
		return errors.New("authorization: pubKey is not base64")
	}
	if parsed.Pub == nil || string(parsed.Pub.Key) != string(raw) {
		return errors.New("authorization: public key does not match the JWS")
	}
	if now > 0 && a.Expires > 0 && now > a.Expires {
		return errors.New("authorization: expired")
	}
	direct, err := walletSignsForOffline(a.PayTo, a.PayToPubKey)
	if err != nil {
		return err
	}
	if !direct {
		return errors.New("authorization: not signed by the payee's key")
	}
	return nil
}

func walletSignsForOffline(payTo, payToPubKey string) (bool, error) {
	pub, err := decodePubKey(payToPubKey)
	if err != nil {
		return false, err
	}
	return addressOf(pub) == payTo, nil
}
