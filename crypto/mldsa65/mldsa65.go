// Package mldsa65 is ML-DSA-65 (FIPS 204) for off-chain x402
// offer-receipts. Aether accounts stay ML-DSA-44 (crypto/mldsa); this
// package is not a chain key type and is never used in consensus.
package mldsa65

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

const (
	// Alg is the JWS / RFC 9964 algorithm identifier.
	Alg = "ML-DSA-65"
	// PubKeySize is the FIPS 204 ML-DSA-65 public key size.
	PubKeySize = mldsa65.PublicKeySize
	// SignatureSize is the FIPS 204 ML-DSA-65 signature size.
	SignatureSize = mldsa65.SignatureSize
	// SeedSize is the FIPS 204 seed ML-DSA.KeyGen_internal takes.
	SeedSize = mldsa65.SeedSize
)

// PrivateKey is a seed-backed ML-DSA-65 key. Signing is the
// deterministic FIPS 204 variant with an empty context, matching
// RFC 9964 and the x402 offer-receipt ML-DSA-65 notes.
type PrivateKey struct {
	seed [SeedSize]byte
}

// PublicKey is a packed ML-DSA-65 public key.
type PublicKey struct {
	Key []byte
}

// JWK is an AKP public JWK (RFC 9964). priv is never written.
type JWK struct {
	Kty string `json:"kty"`
	Alg string `json:"alg"`
	Pub string `json:"pub"`
}

// KeyFile is the on-disk form `paywall offer-receipt-keygen` writes.
type KeyFile struct {
	Alg  string `json:"alg"`
	Seed string `json:"seed"` // hex, 32 bytes
	Kid  string `json:"kid,omitempty"`
}

// Generate creates a random key.
func Generate() (*PrivateKey, error) {
	var seed [SeedSize]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return nil, err
	}
	return FromSeed(seed[:])
}

// FromSeed reconstructs a key from a 32-byte FIPS 204 seed.
func FromSeed(seed []byte) (*PrivateKey, error) {
	if len(seed) != SeedSize {
		return nil, fmt.Errorf("mldsa65: seed must be %d bytes", SeedSize)
	}
	k := &PrivateKey{}
	copy(k.seed[:], seed)
	return k, nil
}

// Seed returns a copy of the key's seed.
func (k *PrivateKey) Seed() []byte {
	out := make([]byte, SeedSize)
	copy(out, k.seed[:])
	return out
}

// Public returns the packed public key.
func (k *PrivateKey) Public() *PublicKey {
	pub, _ := mldsa65.NewKeyFromSeed(&k.seed)
	b, err := pub.MarshalBinary()
	if err != nil {
		panic("mldsa65: marshal public key: " + err.Error())
	}
	return &PublicKey{Key: b}
}

// Sign signs msg with deterministic ML-DSA-65 and an empty context.
func (k *PrivateKey) Sign(msg []byte) ([]byte, error) {
	_, priv := mldsa65.NewKeyFromSeed(&k.seed)
	sig := make([]byte, SignatureSize)
	if err := mldsa65.SignTo(priv, msg, nil, false, sig); err != nil {
		return nil, err
	}
	return sig, nil
}

// ParsePublicKey unpacks a 1952-byte public key.
func ParsePublicKey(b []byte) (*PublicKey, error) {
	if len(b) != PubKeySize {
		return nil, fmt.Errorf("mldsa65: public key must be %d bytes", PubKeySize)
	}
	pk := new(mldsa65.PublicKey)
	if err := pk.UnmarshalBinary(b); err != nil {
		return nil, fmt.Errorf("mldsa65: %w", err)
	}
	return &PublicKey{Key: append([]byte(nil), b...)}, nil
}

// Verify checks sig over msg. Wrong lengths fail closed.
func (pk *PublicKey) Verify(msg, sig []byte) bool {
	if pk == nil || len(pk.Key) != PubKeySize || len(sig) != SignatureSize {
		return false
	}
	pub := new(mldsa65.PublicKey)
	if err := pub.UnmarshalBinary(pk.Key); err != nil {
		return false
	}
	return mldsa65.Verify(pub, msg, nil, sig)
}

// JWK returns the RFC 9964 public JWK.
func (pk *PublicKey) JWK() JWK {
	return JWK{Kty: "AKP", Alg: Alg, Pub: base64.RawURLEncoding.EncodeToString(pk.Key)}
}

// ParseJWK reads an AKP ML-DSA-65 public JWK and refuses a private key.
func ParseJWK(raw []byte) (*PublicKey, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("jwk: %w", err)
	}
	if _, ok := m["priv"]; ok {
		return nil, errors.New("jwk: public key must not contain priv")
	}
	var j JWK
	if err := json.Unmarshal(raw, &j); err != nil {
		return nil, fmt.Errorf("jwk: %w", err)
	}
	if j.Kty != "AKP" {
		return nil, fmt.Errorf("jwk: kty %q is not AKP", j.Kty)
	}
	if j.Alg != Alg {
		return nil, fmt.Errorf("jwk: alg %q is not %s", j.Alg, Alg)
	}
	pub, err := base64.RawURLEncoding.DecodeString(j.Pub)
	if err != nil {
		return nil, errors.New("jwk: pub is not base64url")
	}
	return ParsePublicKey(pub)
}

// Thumbprint is the RFC 7638 / RFC 9964 thumbprint of the public JWK:
// SHA-256 of the JCS object {"alg","kty","pub"}.
func (pk *PublicKey) Thumbprint() string {
	j := pk.JWK()
	// Keys in lexicographic order, no whitespace.
	canon := `{"alg":"` + j.Alg + `","kty":"` + j.Kty + `","pub":"` + j.Pub + `"}`
	sum := sha256.Sum256([]byte(canon))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// DIDKey is a did:jwk identifier for this public key.
func (pk *PublicKey) DIDKey() string {
	j := pk.JWK()
	bz, _ := json.Marshal(j)
	return "did:jwk:" + base64.RawURLEncoding.EncodeToString(bz) + "#0"
}

// ParseDIDKey reads a did:jwk identifier as DIDKey writes it (an optional
// "#0" fragment) and returns its public key.
func ParseDIDKey(did string) (*PublicKey, error) {
	rest, ok := strings.CutPrefix(did, "did:jwk:")
	if !ok {
		return nil, errors.New("did: not a did:jwk identifier")
	}
	rest, _, _ = strings.Cut(rest, "#")
	raw, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return nil, errors.New("did: JWK is not base64url")
	}
	return ParseJWK(raw)
}

// LoadKeyFile reads a keygen file.
func LoadKeyFile(path string, readFile func(string) ([]byte, error)) (*PrivateKey, string, error) {
	bz, err := readFile(path)
	if err != nil {
		return nil, "", err
	}
	var f KeyFile
	if err := json.Unmarshal(bz, &f); err != nil {
		return nil, "", fmt.Errorf("offer-receipt key: %w", err)
	}
	if f.Alg != "" && f.Alg != Alg {
		return nil, "", fmt.Errorf("offer-receipt key: alg %q is not %s", f.Alg, Alg)
	}
	seed, err := hex.DecodeString(f.Seed)
	if err != nil {
		return nil, "", errors.New("offer-receipt key: seed is not hex")
	}
	k, err := FromSeed(seed)
	if err != nil {
		return nil, "", err
	}
	kid := f.Kid
	if kid == "" {
		kid = k.Public().DIDKey()
	}
	return k, kid, nil
}

// MarshalKeyFile encodes a key for disk. Callers write it 0600.
func MarshalKeyFile(k *PrivateKey) ([]byte, error) {
	f := KeyFile{Alg: Alg, Seed: hex.EncodeToString(k.Seed()), Kid: k.Public().DIDKey()}
	bz, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(bz, '\n'), nil
}
