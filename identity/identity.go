// Package identity proves that an agent controls an Aether account
// (docs/AGENT-PROFILE.md, "Proving who you are"). A profile says what
// an account did; a proof says the agent you're talking to holds that
// account's key, so the record is its own.
//
// The verifier picks a nonce (and names itself as the audience); the
// agent signs a short statement with its account's ML-DSA-44 key; the
// verifier checks the signature and that the key is the one the chain
// says signs for the account (wallet.SignsFor, so a rotated account
// proves with its new key and never its retired one). Nothing goes on
// chain and nothing is paid.
//
// The statement is text under its own first line, so a signature over it
// is never a transaction's (a SignDoc's bytes begin 0x0a) nor any other
// Aether signature (each signs under its own domain line).
package identity

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cosmos/cosmos-sdk/types/bech32"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/wallet"
)

const (
	// Domain is the statement's first line.
	Domain = "aether-identity/v1"
	// TokenPrefix starts a proof token.
	TokenPrefix = "aid1."
	// MaxField is the longest audience or nonce.
	MaxField = 128
	// MinNonce is the shortest nonce a verifier should ask for; Verify
	// refuses a shorter one, since a guessable nonce lets a proof be
	// made ahead of time and replayed.
	MinNonce = 8
	// DefaultMaxAge is how old a proof Verify accepts by default.
	DefaultMaxAge = 10 * time.Minute
	// ClockSkew is how far in the future a proof's time may be.
	ClockSkew = 2 * time.Minute
)

// Statement is what an agent signs.
type Statement struct {
	Account  string `json:"account"`
	Audience string `json:"audience"` // who asked: a URL, an address or a name; "" for anyone
	Nonce    string `json:"nonce"`    // chosen by whoever asked
	Issued   int64  `json:"issued"`   // unix seconds
}

// Bytes is the exact text signed.
func (s Statement) Bytes() []byte {
	return []byte(Domain + "\naccount: " + s.Account + "\naudience: " + s.Audience + "\nnonce: " + s.Nonce +
		"\nissued: " + strconv.FormatInt(s.Issued, 10) + "\n")
}

// CheckField reports why v can't be an audience or nonce: at most
// MaxField printable ASCII characters (spaces allowed inside), so a
// statement always reads back as the four lines it was made from.
func CheckField(name, v string) error {
	if len(v) > MaxField {
		return fmt.Errorf("%s is at most %d characters", name, MaxField)
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] > 0x7e {
			return fmt.Errorf("%s may hold only printable ASCII characters", name)
		}
	}
	if strings.TrimSpace(v) != v {
		return fmt.Errorf("%s may not start or end with a space", name)
	}
	return nil
}

func (s Statement) check() error {
	if hrp, _, err := bech32.DecodeAndConvert(s.Account); err != nil || hrp != "aether" || s.Account != strings.ToLower(s.Account) {
		return errors.New("account is not an Aether address")
	}
	if err := CheckField("audience", s.Audience); err != nil {
		return err
	}
	if err := CheckField("nonce", s.Nonce); err != nil {
		return err
	}
	if s.Nonce == "" {
		return errors.New("nonce is required: ask the verifier for one")
	}
	if s.Issued <= 0 {
		return errors.New("issued is required")
	}
	return nil
}

// ParseStatement reads Bytes back.
func ParseStatement(b []byte) (Statement, error) {
	lines := strings.Split(string(b), "\n")
	if len(lines) != 6 || lines[0] != Domain || lines[5] != "" {
		return Statement{}, errors.New("not an aether-identity/v1 statement")
	}
	var s Statement
	fields := []struct {
		key string
		v   *string
	}{{"account: ", &s.Account}, {"audience: ", &s.Audience}, {"nonce: ", &s.Nonce}}
	for i, f := range fields {
		v, ok := strings.CutPrefix(lines[i+1], f.key)
		if !ok {
			return Statement{}, fmt.Errorf("line %d is not %q", i+2, strings.TrimSpace(f.key))
		}
		*f.v = v
	}
	issued, ok := strings.CutPrefix(lines[4], "issued: ")
	n, err := strconv.ParseInt(issued, 10, 64)
	if !ok || err != nil || strconv.FormatInt(n, 10) != issued {
		return Statement{}, errors.New("line 5 is not \"issued: <unix seconds>\"")
	}
	s.Issued = n
	if err := s.check(); err != nil {
		return Statement{}, err
	}
	return s, nil
}

// Proof is a signed statement.
type Proof struct {
	Statement Statement
	PubKey    []byte
	Signature []byte
}

var b64 = base64.RawURLEncoding

// Token is p as one string: aid1.<statement>.<public key>.<signature>,
// each part unpadded base64url. It fits in an HTTP header.
func (p Proof) Token() string {
	return TokenPrefix + b64.EncodeToString(p.Statement.Bytes()) + "." + b64.EncodeToString(p.PubKey) + "." + b64.EncodeToString(p.Signature)
}

// Parse reads a token. It checks the form only; Verify checks the rest.
func Parse(token string) (Proof, error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(token), TokenPrefix)
	if !ok {
		return Proof{}, errors.New("a proof starts " + TokenPrefix)
	}
	parts := strings.Split(rest, ".")
	if len(parts) != 3 {
		return Proof{}, errors.New("a proof is aid1.<statement>.<public key>.<signature>")
	}
	var raw [3][]byte
	for i, part := range parts {
		b, err := b64.DecodeString(part)
		if err != nil {
			return Proof{}, fmt.Errorf("part %d is not base64url", i+1)
		}
		raw[i] = b
	}
	s, err := ParseStatement(raw[0])
	if err != nil {
		return Proof{}, err
	}
	if len(raw[1]) != mldsa.PubKeySize {
		return Proof{}, errors.New("the public key is not an ML-DSA-44 key")
	}
	if len(raw[2]) != mldsa.SignatureSize {
		return Proof{}, errors.New("the signature is not an ML-DSA-44 signature")
	}
	return Proof{Statement: s, PubKey: raw[1], Signature: raw[2]}, nil
}

// Signer signs msg with the account's key, returning the signature and
// public key (wallet.Wallet.SignBytes).
type Signer func(msg []byte) (sig, pub []byte, err error)

// Sign makes a proof for account. audience and nonce come from whoever
// asked; issued is now.
func Sign(account, audience, nonce string, now time.Time, sign Signer) (Proof, error) {
	s := Statement{Account: account, Audience: audience, Nonce: nonce, Issued: now.Unix()}
	if err := s.check(); err != nil {
		return Proof{}, err
	}
	sig, pub, err := sign(s.Bytes())
	if err != nil {
		return Proof{}, err
	}
	return Proof{Statement: s, PubKey: pub, Signature: sig}, nil
}

// Expect is what the verifier asked for.
type Expect struct {
	Audience string        // "" accepts any audience
	Nonce    string        // "" accepts any nonce (only for a proof shown in public, never for a sign-in)
	MaxAge   time.Duration // 0: DefaultMaxAge
	Now      time.Time     // zero: time.Now
}

// Result is a proof's check.
type Result struct {
	Valid    bool      `json:"valid"`
	Account  string    `json:"account,omitempty"`
	Audience string    `json:"audience"`
	Nonce    string    `json:"nonce,omitempty"`
	Issued   time.Time `json:"issued,omitempty"`
	// Problems are why it isn't valid, in words.
	Problems []string `json:"problems,omitempty"`
}

// ErrUnavailable: the chain couldn't be read, so nothing is known yet.
var ErrUnavailable = errors.New("can't read the account's key from the chain; retry")

// Verify checks token against want and the chain's key for the account.
// A proof that fails any check is Valid false with its Problems; the
// error is only for a chain that couldn't be read (ErrUnavailable).
func Verify(ctx context.Context, keys wallet.AccountKeys, token string, want Expect) (Result, error) {
	p, err := Parse(token)
	if err != nil {
		return Result{Problems: []string{err.Error()}}, nil
	}
	s := p.Statement
	r := Result{Account: s.Account, Audience: s.Audience, Nonce: s.Nonce, Issued: time.Unix(s.Issued, 0).UTC()}
	now := want.Now
	if now.IsZero() {
		now = time.Now()
	}
	maxAge := want.MaxAge
	if maxAge <= 0 {
		maxAge = DefaultMaxAge
	}
	issued := time.Unix(s.Issued, 0)
	switch {
	case issued.After(now.Add(ClockSkew)):
		r.Problems = append(r.Problems, "it was made in the future: check the agent's clock")
	case issued.Before(now.Add(-maxAge)):
		r.Problems = append(r.Problems, fmt.Sprintf("it is older than %s: ask for a fresh one", maxAge))
	}
	if want.Audience != "" && s.Audience != want.Audience {
		r.Problems = append(r.Problems, fmt.Sprintf("it was made for %q, not %q", s.Audience, want.Audience))
	}
	if want.Nonce != "" && s.Nonce != want.Nonce {
		r.Problems = append(r.Problems, "it signs a different nonce: it was made for another request")
	} else if want.Nonce == "" && len(s.Nonce) < MinNonce {
		r.Problems = append(r.Problems, fmt.Sprintf("its nonce is under %d characters", MinNonce))
	}
	pub := &mldsa.PubKey{Key: p.PubKey}
	if !pub.VerifySignature(s.Bytes(), p.Signature) {
		r.Problems = append(r.Problems, "the signature doesn't match the statement")
		return r, nil
	}
	ok, err := wallet.SignsFor(ctx, keys, s.Account, p.PubKey)
	if err != nil {
		return r, ErrUnavailable
	}
	if !ok {
		r.Problems = append(r.Problems, "the key that signed doesn't sign for "+s.Account+" (a retired key after a rotation, or another account's)")
	}
	r.Valid = len(r.Problems) == 0
	return r, nil
}
