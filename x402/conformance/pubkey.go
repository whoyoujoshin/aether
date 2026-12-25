package conformance

import (
	"encoding/base64"
	"fmt"
	"os"
	"strings"

	"github.com/whoyoujoshin/aether/crypto/mldsa65"
)

type mldsa65Public = mldsa65.PublicKey

func parsePubFile(path string) (*mldsa65.PublicKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) > 0 && raw[0] == '{' {
		return mldsa65.ParseJWK(raw)
	}
	if b, err := base64.StdEncoding.DecodeString(string(raw)); err == nil {
		return mldsa65.ParsePublicKey(b)
	}
	if b, err := base64.RawURLEncoding.DecodeString(string(raw)); err == nil {
		return mldsa65.ParsePublicKey(b)
	}
	return nil, fmt.Errorf("not an ML-DSA-65 key")
}
