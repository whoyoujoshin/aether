package jobcheck

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// GenerateKey writes a new Ed25519 private key as hex to path (mode 0600)
// and returns the matching public key as hex.
func GenerateKey(path string) (pubHex string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(priv)+"\n"), 0o600); err != nil {
		return "", err
	}
	return hex.EncodeToString(pub), nil
}

// LoadPrivateKey reads a hex Ed25519 private key from path.
func LoadPrivateKey(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParsePrivateKey(strings.TrimSpace(string(b)))
}

// ParsePrivateKey decodes a hex Ed25519 private key (64 bytes).
func ParsePrivateKey(h string) (ed25519.PrivateKey, error) {
	raw, err := hex.DecodeString(h)
	if err != nil {
		return nil, fmt.Errorf("private key: %w", err)
	}
	if len(raw) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("private key is %d bytes, want %d", len(raw), ed25519.PrivateKeySize)
	}
	return ed25519.PrivateKey(raw), nil
}

// ParsePublicKey decodes a hex Ed25519 public key (32 bytes).
func ParsePublicKey(h string) (ed25519.PublicKey, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(h))
	if err != nil {
		return nil, fmt.Errorf("public key: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("public key is %d bytes, want %d", len(raw), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(raw), nil
}

// PublicKeyHex is the hex of priv's public key.
func PublicKeyHex(priv ed25519.PrivateKey) string {
	return hex.EncodeToString(priv.Public().(ed25519.PublicKey))
}

// SignVerdict encodes v and signs those bytes.
func SignVerdict(priv ed25519.PrivateKey, v Verdict, output string) (SignedVerdict, error) {
	if err := v.validate(); err != nil {
		return SignedVerdict{}, err
	}
	b, err := EncodeVerdict(v)
	if err != nil {
		return SignedVerdict{}, err
	}
	sig := ed25519.Sign(priv, b)
	return SignedVerdict{
		Verdict:     v,
		VerdictJSON: string(b),
		Signature:   hex.EncodeToString(sig),
		Output:      output,
	}, nil
}

// Verify checks s against pub: the signature, the canonical encoding, and
// that the decoded verdict matches the signed bytes.
func Verify(pub ed25519.PublicKey, s SignedVerdict) error {
	if len(pub) != ed25519.PublicKeySize {
		return errors.New("public key is the wrong size")
	}
	if s.VerdictJSON == "" || s.Signature == "" {
		return errors.New("signed verdict is missing its bytes or signature")
	}
	sig, err := hex.DecodeString(s.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("signature is not a hex Ed25519 signature")
	}
	if !ed25519.Verify(pub, []byte(s.VerdictJSON), sig) {
		return errors.New("verdict signature is invalid")
	}
	var decoded Verdict
	if err := json.Unmarshal([]byte(s.VerdictJSON), &decoded); err != nil {
		return fmt.Errorf("verdict JSON: %w", err)
	}
	if err := decoded.validate(); err != nil {
		return err
	}
	canon, err := EncodeVerdict(decoded)
	if err != nil {
		return err
	}
	if string(canon) != s.VerdictJSON {
		return errors.New("verdict JSON is not the canonical encoding")
	}
	if decoded != s.Verdict {
		return errors.New("verdict fields do not match the signed bytes")
	}
	if decoded.Runner != hex.EncodeToString(pub) {
		return errors.New("verdict runner does not match the pinned public key")
	}
	return nil
}

// LoadSecret reads a shared HMAC secret from path. The file holds at
// least 32 bytes of text (whitespace trimmed).
func LoadSecret(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := strings.TrimSpace(string(b))
	if len(s) < 32 {
		return nil, fmt.Errorf("the shared secret in %s is %d bytes; at least 32", path, len(s))
	}
	return []byte(s), nil
}
