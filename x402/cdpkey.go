package x402

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// CDPKey is a Coinbase Developer Platform API key, which Coinbase's
// facilitator wants on every request as a short-lived JWT (as the CDP
// SDKs make it: github.com/coinbase/cdp-sdk, go/auth/jwt.go). Secret is
// an Ed25519 key (base64 of 64 bytes) or an EC key (PEM).
type CDPKey struct {
	ID     string
	Secret string
}

// LoadCDPKey reads a key file: the JSON CDP's portal downloads ({"id" or
// "name", "privateKey"}), or two lines, the key's id and its secret. The
// file must not be readable by others.
func LoadCDPKey(path string) (CDPKey, error) {
	st, err := os.Stat(path)
	if err != nil {
		return CDPKey{}, err
	}
	if st.Mode().Perm()&0o007 != 0 {
		return CDPKey{}, fmt.Errorf("%s is readable by others: chmod 600 it", path)
	}
	bz, err := os.ReadFile(path)
	if err != nil {
		return CDPKey{}, err
	}
	var j struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		PrivateKey string `json:"privateKey"`
	}
	var k CDPKey
	if json.Unmarshal(bz, &j) == nil {
		k = CDPKey{ID: j.ID, Secret: j.PrivateKey}
		if k.ID == "" {
			k.ID = j.Name
		}
	} else {
		id, secret, _ := strings.Cut(strings.TrimSpace(string(bz)), "\n")
		k = CDPKey{ID: strings.TrimSpace(id), Secret: strings.TrimSpace(secret)}
	}
	if k.ID == "" || k.Secret == "" {
		return CDPKey{}, fmt.Errorf("%s: want the key's id and private key", path)
	}
	if _, err := k.signer(); err != nil {
		return CDPKey{}, fmt.Errorf("%s: %w", path, err)
	}
	return k, nil
}

type jwtSigner struct {
	alg  string
	sign func([]byte) ([]byte, error)
}

// Algorithm is the key's JWT algorithm, ES256 or EdDSA, or an error if
// the secret is neither.
func (k CDPKey) Algorithm() (string, error) {
	s, err := k.signer()
	return s.alg, err
}

func (k CDPKey) signer() (jwtSigner, error) {
	secret := k.Secret
	if strings.Contains(secret, `\n`) { // a PEM pasted with its line breaks escaped, as Coinbase's SDKs allow
		secret = strings.ReplaceAll(secret, `\n`, "\n")
	}
	if block, _ := pem.Decode([]byte(secret)); block != nil {
		var key *ecdsa.PrivateKey
		if ec, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
			key = ec
		} else if pk, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
			key, _ = pk.(*ecdsa.PrivateKey)
		}
		if key == nil {
			return jwtSigner{}, errors.New("the PEM private key isn't an EC key")
		}
		return jwtSigner{alg: "ES256", sign: func(msg []byte) ([]byte, error) {
			sum := sha256.Sum256(msg)
			r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
			if err != nil {
				return nil, err
			}
			out := make([]byte, 64)
			r.FillBytes(out[:32])
			s.FillBytes(out[32:])
			return out, nil
		}}, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(secret))
	if err != nil || len(raw) != ed25519.PrivateKeySize {
		return jwtSigner{}, errors.New("the private key is neither a PEM EC key nor base64 of a 64-byte Ed25519 key")
	}
	// Signed from the seed (the first 32 bytes), as Coinbase's SDKs do. The
	// rest should be its public key; if it isn't, the secret was mangled
	// in copying and every request would come back 401.
	key := ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize])
	if !bytes.Equal(key[ed25519.SeedSize:], raw[ed25519.SeedSize:]) {
		return jwtSigner{}, errors.New("the Ed25519 secret's second half isn't the public key of its first: the secret is damaged or incomplete; copy it again from the key file Coinbase gave you")
	}
	return jwtSigner{alg: "EdDSA", sign: func(msg []byte) ([]byte, error) { return ed25519.Sign(key, msg), nil }}, nil
}

// JWT is a bearer token for one request (method, host, path), valid two
// minutes from now.
func (k CDPKey) JWT(method, host, path string, now time.Time) (string, error) {
	s, err := k.signer()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	header, _ := json.Marshal(map[string]any{"alg": s.alg, "typ": "JWT", "kid": k.ID, "nonce": hex.EncodeToString(nonce)})
	claims, _ := json.Marshal(map[string]any{
		"sub": k.ID, "iss": "cdp", "nbf": now.Unix(), "iat": now.Unix(), "exp": now.Add(2 * time.Minute).Unix(),
		"uris": []string{method + " " + host + path},
	})
	enc := base64.RawURLEncoding
	signing := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	sig, err := s.sign([]byte(signing))
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// Authorize sets r's Authorization header to a JWT for r.
func (k CDPKey) Authorize(r *http.Request) error {
	tok, err := k.JWT(r.Method, r.URL.Host, r.URL.Path, time.Now())
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+tok)
	return nil
}
