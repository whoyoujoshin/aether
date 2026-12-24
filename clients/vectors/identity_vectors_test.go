package vectors

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/identity"
)

// clients/testdata/identity.json: identity proofs (package identity,
// docs/AGENT-PROFILE.md "Proving who you are") as Go makes and checks
// them, for the TypeScript and Python clients. Signing is deterministic,
// so the tokens are byte for byte. Regenerate with go test
// ./clients/vectors -update-vectors.

type idKeyVector struct {
	Name    string `json:"name"`
	Seed    string `json:"seed"`
	Address string `json:"address"`
}

type idStatementVector struct {
	Statement identity.Statement `json:"statement"`
	Bytes     string             `json:"bytes"` // the text signed, as a string
}

type idVerifyVector struct {
	Name      string `json:"name"`
	Token     string `json:"token"`
	Audience  string `json:"audience,omitempty"`
	Nonce     string `json:"nonce,omitempty"`
	MaxAge    int64  `json:"maxAgeSeconds,omitempty"`
	Now       int64  `json:"now"`
	StoredKey string `json:"storedKey,omitempty"` // hex, the key the chain stores on the account
	Valid     bool   `json:"valid"`
	Problems  int    `json:"problems"` // how many problems Go reports
	Contains  string `json:"contains,omitempty"`
}

type idSignVector struct {
	Key      string `json:"key"`
	Audience string `json:"audience"`
	Nonce    string `json:"nonce"`
	Issued   int64  `json:"issued"`
	Token    string `json:"token"`
}

type identityVectors struct {
	Comment    string              `json:"comment"`
	Domain     string              `json:"domain"`
	Prefix     string              `json:"prefix"`
	MaxField   int                 `json:"maxField"`
	MinNonce   int                 `json:"minNonce"`
	MaxAge     int64               `json:"defaultMaxAgeSeconds"`
	ClockSkew  int64               `json:"clockSkewSeconds"`
	Keys       []idKeyVector       `json:"keys"`
	Statements []idStatementVector `json:"statements"`
	BadFields  []string            `json:"badFields"`
	Signed     []idSignVector      `json:"signed"`
	BadTokens  []string            `json:"badTokens"`
	Verify     []idVerifyVector    `json:"verify"`
}

type idKeys map[string][]byte

func (k idKeys) AccountPubKey(_ context.Context, a string) ([]byte, error) { return k[a], nil }

func buildIdentity(t *testing.T) identityVectors {
	v := identityVectors{Comment: "go test ./clients/vectors -update-vectors regenerates this from package identity",
		Domain: identity.Domain, Prefix: identity.TokenPrefix, MaxField: identity.MaxField, MinNonce: identity.MinNonce,
		MaxAge: int64(identity.DefaultMaxAge / time.Second), ClockSkew: int64(identity.ClockSkew / time.Second)}
	keys := map[string]*mldsa.PrivKey{}
	addrs := map[string]string{}
	for i, name := range []string{"agent", "rotated"} {
		sk := &mldsa.PrivKey{Key: bytes.Repeat([]byte{byte(i + 1)}, mldsa.SeedSize)}
		keys[name] = sk
		addrs[name] = sdk.AccAddress(sk.PubKey().Address()).String()
		v.Keys = append(v.Keys, idKeyVector{Name: name, Seed: hex.EncodeToString(sk.Key), Address: addrs[name]})
	}
	sign := func(key, account, audience, nonce string, issued int64) string {
		sk := keys[key]
		p, err := identity.Sign(account, audience, nonce, time.Unix(issued, 0), func(msg []byte) ([]byte, []byte, error) {
			s, err := sk.Sign(msg)
			return s, sk.PubKey().Bytes(), err
		})
		require.NoError(t, err)
		return p.Token()
	}
	const at = 1_800_000_000
	agent := addrs["agent"]
	for _, s := range []identity.Statement{
		{Account: agent, Audience: "https://buyer.example/jobs", Nonce: "n-0123456789", Issued: at},
		{Account: agent, Audience: "", Nonce: "Zz 9 ~!", Issued: 1},
	} {
		v.Statements = append(v.Statements, idStatementVector{Statement: s, Bytes: string(s.Bytes())})
	}
	v.BadFields = []string{"line\nbreak", " lead", "trail ", "tab\there", "é", strings.Repeat("x", identity.MaxField+1)}
	for _, f := range v.BadFields {
		require.Error(t, identity.CheckField("nonce", f), f)
	}

	tok := sign("agent", agent, "buyer-bot", "n-0123456789", at)
	v.Signed = append(v.Signed, idSignVector{Key: "agent", Audience: "buyer-bot", Nonce: "n-0123456789", Issued: at, Token: tok})
	rotatedTok := sign("rotated", agent, "buyer-bot", "n-0123456789", at)
	short := sign("agent", agent, "", "abc", at)
	p, err := identity.Parse(tok)
	require.NoError(t, err)
	edited := p
	edited.Statement.Nonce = "n-9999999999"
	v.BadTokens = []string{"", "aid2." + tok[5:], tok + ".x", strings.Replace(tok, ".", ".!", 1), identity.TokenPrefix + "AAAA.AAAA.AAAA"}
	for _, b := range v.BadTokens {
		_, err := identity.Parse(b)
		require.Error(t, err, b)
	}
	rotatedKey := hex.EncodeToString(keys["rotated"].PubKey().Bytes())
	cases := []idVerifyVector{
		{Name: "valid", Token: tok, Audience: "buyer-bot", Nonce: "n-0123456789", Now: at + 60},
		{Name: "any audience, its nonce", Token: tok, Nonce: "n-0123456789", Now: at},
		{Name: "no nonce asked, long enough", Token: tok, Now: at},
		{Name: "wrong audience", Token: tok, Audience: "someone-else", Nonce: "n-0123456789", Now: at, Contains: "made for"},
		{Name: "wrong nonce", Token: tok, Nonce: "n-other", Now: at, Contains: "different nonce"},
		{Name: "too old", Token: tok, Now: at + 601, Contains: "older than"},
		{Name: "older allowed", Token: tok, Now: at + 3000, MaxAge: 3600},
		{Name: "from the future", Token: tok, Now: at - 121, Contains: "future"},
		{Name: "retired key after rotation", Token: tok, Now: at, StoredKey: rotatedKey, Contains: "doesn't sign for"},
		{Name: "new key after rotation", Token: rotatedTok, Now: at, StoredKey: rotatedKey},
		{Name: "another account's key", Token: rotatedTok, Now: at, Contains: "doesn't sign for"},
		{Name: "edited statement", Token: edited.Token(), Now: at, Contains: "signature doesn't match"},
		{Name: "short nonce", Token: short, Now: at, Contains: "under 8"},
		{Name: "not a proof", Token: "aid2.x", Now: at, Contains: "starts aid1."},
		{Name: "two problems", Token: tok, Audience: "x", Nonce: "y", Now: at},
	}
	for _, c := range cases {
		k := idKeys{}
		if c.StoredKey != "" {
			b, _ := hex.DecodeString(c.StoredKey)
			k[agent] = b
		}
		r, err := identity.Verify(context.Background(), k, c.Token, identity.Expect{Audience: c.Audience, Nonce: c.Nonce,
			MaxAge: time.Duration(c.MaxAge) * time.Second, Now: time.Unix(c.Now, 0)})
		require.NoError(t, err)
		c.Valid, c.Problems = r.Valid, len(r.Problems)
		if c.Contains != "" {
			require.Contains(t, strings.Join(r.Problems, " | "), c.Contains, c.Name)
		}
		v.Verify = append(v.Verify, c)
	}
	return v
}

func TestIdentityVectors(t *testing.T) {
	v := buildIdentity(t)
	bz, err := json.MarshalIndent(v, "", "  ")
	require.NoError(t, err)
	path := filepath.Join("..", "testdata", "identity.json")
	if *update {
		require.NoError(t, os.WriteFile(path, append(bz, '\n'), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "run: go test ./clients/vectors -update-vectors")
	require.JSONEq(t, string(want), string(bz), "the Go implementation no longer produces the identity vectors the clients are tested against")
}
