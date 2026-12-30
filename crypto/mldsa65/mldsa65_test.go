package mldsa65

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSpecSeedMatchesAppendixKey(t *testing.T) {
	seed, err := hex.DecodeString("000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	require.NoError(t, err)
	k, err := FromSeed(seed)
	require.NoError(t, err)
	pub := k.Public()
	require.Len(t, pub.Key, PubKeySize)
	// First bytes of the x402 PR 4599 Appendix A public key.
	require.True(t, strings.HasPrefix(base64.RawURLEncoding.EncodeToString(pub.Key),
		"SGg9kZeOMes93biwRzSC0riKX2JZSf2PWKVh5pa9TCfQWzjbsu3wHmZO_YG-HqiT"))
}

func TestSignVerifyAndRejectTruncated(t *testing.T) {
	k, err := Generate()
	require.NoError(t, err)
	msg := []byte("offer-receipt")
	sig, err := k.Sign(msg)
	require.NoError(t, err)
	require.Len(t, sig, SignatureSize)
	require.True(t, k.Public().Verify(msg, sig))
	require.False(t, k.Public().Verify([]byte("other"), sig))
	require.False(t, k.Public().Verify(msg, sig[:len(sig)-1]))
	sig[0] ^= 1
	require.False(t, k.Public().Verify(msg, sig))
}

func TestJWKRoundTripAndRefusePriv(t *testing.T) {
	k, err := Generate()
	require.NoError(t, err)
	bz, err := json.Marshal(k.Public().JWK())
	require.NoError(t, err)
	got, err := ParseJWK(bz)
	require.NoError(t, err)
	require.Equal(t, k.Public().Key, got.Key)

	_, err = ParseJWK([]byte(`{"kty":"AKP","alg":"ML-DSA-65","pub":"AA","priv":"AA"}`))
	require.ErrorContains(t, err, "priv")
	_, err = ParseJWK([]byte(`{"kty":"AKP","alg":"ML-DSA-44","pub":"AA"}`))
	require.ErrorContains(t, err, "ML-DSA-65")
}

func TestKeyFileRoundTrip(t *testing.T) {
	k, err := Generate()
	require.NoError(t, err)
	bz, err := MarshalKeyFile(k)
	require.NoError(t, err)
	got, kid, err := LoadKeyFile("x", func(string) ([]byte, error) { return bz, nil })
	require.NoError(t, err)
	require.Equal(t, k.Seed(), got.Seed())
	require.Equal(t, k.Public().DIDKey(), kid)
}

func TestParseDIDKey_RoundTrip(t *testing.T) {
	k, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	did := k.Public().DIDKey()
	for _, s := range []string{did, strings.TrimSuffix(did, "#0")} {
		pub, err := ParseDIDKey(s)
		if err != nil {
			t.Fatal(err)
		}
		if string(pub.Key) != string(k.Public().Key) {
			t.Fatal("round trip changed the key")
		}
	}
	for _, bad := range []string{"", "did:key:z6Mk", "did:jwk:!!", "did:jwk:" + base64.RawURLEncoding.EncodeToString([]byte(`{"kty":"OKP"}`))} {
		if _, err := ParseDIDKey(bad); err == nil {
			t.Fatalf("ParseDIDKey(%q) accepted", bad)
		}
	}
}
