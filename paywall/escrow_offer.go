package paywall

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/wallet"
)

// Two signed statements an arbiter weighs in a dispute over an escrowed
// call (escrow.go), beside the seller's receipt:
//
//   - the seller's signed offer: that this payee offered this invoice for
//     an escrow naming these arbiters. It is the seller's consent to their
//     rulings, and it holds after the seller changes or takes down what it
//     publishes. An escrow's terms commit to the invoice, so an offer ties
//     to one escrow.
//   - the buyer's signed claim: that the escrow's payer, and nobody posing
//     as it, says what went wrong.

const (
	escrowOfferDomain = "aether-x402-escrow-offer/v1\n"
	callClaimDomain   = "aether-x402-call-claim/v1\n"

	// ClaimNothing: the buyer says no response arrived. ClaimBad: one did,
	// and it isn't what the service sells.
	ClaimNothing = "nothing"
	ClaimBad     = "bad"

	// MaxClaimDetail bounds the buyer's own words about a call.
	MaxClaimDetail = 2000
)

// SignedEscrowOffer is the aether-escrow offer of one 402, signed with
// the key that signs the service's receipts.
type SignedEscrowOffer struct {
	Network       string   `json:"network"`
	PayTo         string   `json:"payTo"`
	Invoice       string   `json:"invoice"`
	Arbiters      []string `json:"arbiters"`
	WindowSeconds int64    `json:"disputeWindowSeconds"`
	MaxSeconds    int64    `json:"maxEscrowSeconds"`
	// CallURL is where the call's record will be, less the escrow id
	// ("" when the paywall doesn't know its public URL).
	CallURL string `json:"callUrl,omitempty"`
	// Answer is what the seller promises about the answer (promise.go).
	// The signature covers it; an offer with none signs what it always
	// did.
	Answer     *AnswerPromise     `json:"answer,omitempty"`
	At         int64              `json:"at"`
	Signer     string             `json:"signer"`    // base64 ML-DSA-44 public key
	Signature  string             `json:"signature"` // base64, over EscrowOfferMessage
	Delegation *ReceiptDelegation `json:"delegation,omitempty"`
}

// EscrowOfferMessage is what a signed escrow offer's signature covers.
func EscrowOfferMessage(o SignedEscrowOffer) []byte {
	fields := []string{o.Network, o.PayTo, o.Invoice, strings.Join(o.Arbiters, ","),
		strconv.FormatInt(o.WindowSeconds, 10), strconv.FormatInt(o.MaxSeconds, 10), o.CallURL, strconv.FormatInt(o.At, 10)}
	if o.Answer != nil {
		fields = append(fields, "answer:"+PromiseHash(o.Answer))
	}
	return lines(escrowOfferDomain, fields...)
}

// signEscrowOffer is the offer in a 402's extra.signedOffer, "" when
// the paywall signs nothing or the signing fails.
func (p *Paywall) signEscrowOffer(invoice string, m *ManifestEscrow) string {
	rc := p.cfg.Receipts
	if rc == nil {
		return ""
	}
	o := SignedEscrowOffer{
		Network: p.cfg.Network, PayTo: p.cfg.PayTo, Invoice: invoice, Arbiters: m.Arbiters,
		WindowSeconds: m.DisputeWindowSeconds, MaxSeconds: m.MaxEscrowSeconds, CallURL: m.CallURL,
		At: p.cfg.Now().Unix(), Delegation: rc.Delegation, Answer: p.cfg.Promise,
	}
	sig, pub, err := rc.Sign(EscrowOfferMessage(o))
	if err != nil {
		return ""
	}
	o.Signer, o.Signature = base64.StdEncoding.EncodeToString(pub), base64.StdEncoding.EncodeToString(sig)
	h, err := EncodeHeader(o)
	if err != nil {
		return ""
	}
	return h
}

// DecodeEscrowOffer reads an extra.signedOffer value.
func DecodeEscrowOffer(s string) (*SignedEscrowOffer, error) {
	var o SignedEscrowOffer
	if err := DecodeHeader(s, &o); err != nil {
		return nil, err
	}
	return &o, nil
}

// VerifyWith checks that o was signed for its payee: by the key that
// signs for PayTo on chain, or by a key PayTo delegated its receipts to.
func (o *SignedEscrowOffer) VerifyWith(ctx context.Context, keys wallet.AccountKeys) error {
	if o.PayTo == "" || o.Invoice == "" || len(o.Arbiters) < 1 || len(o.Arbiters) > MaxEscrowArbiters {
		return errors.New("escrow offer: malformed")
	}
	if err := o.Answer.Validate(); err != nil {
		return fmt.Errorf("escrow offer: %w", err)
	}
	for _, a := range o.Arbiters {
		if a == "" || strings.ContainsAny(a, ",\n") {
			return errors.New("escrow offer: malformed")
		}
	}
	pub, err := decodePubKey(o.Signer)
	if err != nil {
		return fmt.Errorf("escrow offer: %w", err)
	}
	direct, err := wallet.SignsFor(ctx, keys, o.PayTo, pub.Key)
	if err != nil {
		return fmt.Errorf("escrow offer: reading the payee's key: %w", err)
	}
	if !direct {
		d := o.Delegation
		if d == nil {
			return errors.New("escrow offer: signed by a key that isn't the payee's, with no delegation")
		}
		if d.PayTo != o.PayTo || d.Signer != addressOf(pub) {
			return errors.New("escrow offer: the delegation is for another payee or key")
		}
		if err := d.verify(ctx, keys); err != nil {
			return fmt.Errorf("escrow offer: %w", err)
		}
		if o.At > d.Expires {
			return errors.New("escrow offer: signed after its delegation expired")
		}
	}
	sig, err := base64.StdEncoding.DecodeString(o.Signature)
	if err != nil || !pub.VerifySignature(EscrowOfferMessage(*o), sig) {
		return errors.New("escrow offer: bad signature")
	}
	return nil
}

// Matches reports whether o is the signed form of the plain offer req
// from payTo on network: a buyer checks it before locking anything.
func (o *SignedEscrowOffer) Matches(network string, plain EscrowOffer) bool {
	if o.Network != network || o.PayTo != plain.PayTo || o.Invoice != plain.Invoice || o.CallURL != plain.CallURL ||
		time.Duration(o.WindowSeconds)*time.Second != plain.Window || time.Duration(o.MaxSeconds)*time.Second != plain.Max ||
		len(o.Arbiters) != len(plain.Arbiters) || !samePromise(o.Answer, plain.Answer) {
		return false
	}
	for i := range o.Arbiters {
		if o.Arbiters[i] != plain.Arbiters[i] {
			return false
		}
	}
	return true
}

// CallClaim is a buyer's signed claim about a call, sent to the arbiter
// its escrow names.
type CallClaim struct {
	Account   string `json:"account"`
	PubKey    string `json:"pubKey"` // base64 ML-DSA-44 public key
	Timestamp int64  `json:"timestamp"`
	Signature string `json:"signature"` // base64, over CallClaimMessage
}

// CallClaimMessage is what a claim's signature covers: the arbiter it is
// made to, the escrow, the claim and the hash of the buyer's own words.
// It shares nothing with CallReadMessage, so a signed read of the
// seller's record can't be passed to an arbiter as a claim.
func CallClaimMessage(network, arbiter string, id uint64, account, claim, detail string, timestamp int64) []byte {
	sum := sha256.Sum256([]byte(detail))
	return lines(callClaimDomain, network, arbiter, strconv.FormatUint(id, 10), account, claim, hex.EncodeToString(sum[:]), strconv.FormatInt(timestamp, 10))
}

// ValidClaim reports a claim an arbiter knows.
func ValidClaim(claim string) bool { return claim == ClaimNothing || claim == ClaimBad }

// EncodeCallClaim signs a claim as account.
func EncodeCallClaim(network, arbiter string, id uint64, account, claim, detail string, timestamp int64, sign Signer) (string, error) {
	if !ValidClaim(claim) {
		return "", fmt.Errorf("claim %q: %q (no response arrived) or %q (it isn't what the service sells)", claim, ClaimNothing, ClaimBad)
	}
	if len(detail) > MaxClaimDetail {
		return "", fmt.Errorf("the claim's detail is %d bytes; at most %d", len(detail), MaxClaimDetail)
	}
	sig, pub, err := sign(CallClaimMessage(network, arbiter, id, account, claim, detail, timestamp))
	if err != nil {
		return "", err
	}
	return EncodeHeader(CallClaim{Account: account, PubKey: base64.StdEncoding.EncodeToString(pub), Timestamp: timestamp, Signature: base64.StdEncoding.EncodeToString(sig)})
}

// VerifyCallClaim checks that the escrow's payer signed this claim, to
// this arbiter, within signedRequestWindow of now.
func VerifyCallClaim(ctx context.Context, keys wallet.AccountKeys, encoded, network, arbiter string, id uint64, payer, claim, detail string, now time.Time) error {
	var c CallClaim
	if err := DecodeHeader(encoded, &c); err != nil {
		return errors.New("claim: unreadable")
	}
	if c.Account != payer {
		return fmt.Errorf("claim: signed by %s, not the escrow's payer", c.Account)
	}
	if d := now.Sub(time.Unix(c.Timestamp, 0)); d > signedRequestWindow || d < -signedRequestWindow {
		return errors.New("claim: its timestamp is too far from now; sign it again")
	}
	pub, err := decodePubKey(c.PubKey)
	if err != nil {
		return fmt.Errorf("claim: %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(c.Signature)
	if err != nil || !pub.VerifySignature(CallClaimMessage(network, arbiter, id, c.Account, claim, detail, c.Timestamp), sig) {
		return errors.New("claim: bad signature")
	}
	ok, err := wallet.SignsFor(ctx, keys, c.Account, pub.Key)
	if err != nil {
		return fmt.Errorf("claim: reading the payer's key: %w", err)
	}
	if !ok {
		return errors.New("claim: signed by a key that isn't the payer's")
	}
	return nil
}
