package identity

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/bech32"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
)

type keys map[string][]byte

func (k keys) AccountPubKey(_ context.Context, a string) ([]byte, error) {
	if a == "down" {
		return nil, errors.New("node down")
	}
	return k[a], nil
}

func newKey(t *testing.T, b byte) (*mldsa.PrivKey, string) {
	sk := &mldsa.PrivKey{Key: []byte(strings.Repeat(string([]byte{b}), mldsa.SeedSize))}
	a, err := bech32.ConvertAndEncode("aether", sk.PubKey().Address())
	require.NoError(t, err)
	return sk, a
}

func signer(sk *mldsa.PrivKey) Signer {
	return func(msg []byte) ([]byte, []byte, error) {
		sig, err := sk.Sign(msg)
		return sig, sk.PubKey().Bytes(), err
	}
}

func TestSignAndVerify(t *testing.T) {
	ctx := context.Background()
	sk, addr := newKey(t, 1)
	other, otherAddr := newKey(t, 2)
	now := time.Unix(1_800_000_000, 0)
	p, err := Sign(addr, "https://buyer.example", "n-12345678", now, signer(sk))
	require.NoError(t, err)
	tok := p.Token()
	require.True(t, strings.HasPrefix(tok, TokenPrefix))
	back, err := Parse(tok)
	require.NoError(t, err)
	require.Equal(t, p.Statement, back.Statement)

	want := Expect{Audience: "https://buyer.example", Nonce: "n-12345678", Now: now.Add(time.Minute)}
	r, err := Verify(ctx, keys{}, tok, want)
	require.NoError(t, err)
	require.True(t, r.Valid, r.Problems)
	require.Equal(t, addr, r.Account)

	bad := func(w Expect, k keys, token, problem string) {
		t.Helper()
		r, err := Verify(ctx, k, token, w)
		require.NoError(t, err)
		require.False(t, r.Valid)
		require.Contains(t, strings.Join(r.Problems, " | "), problem)
	}
	bad(Expect{Audience: "https://other.example", Nonce: want.Nonce, Now: want.Now}, keys{}, tok, "made for")
	bad(Expect{Audience: want.Audience, Nonce: "n-other", Now: want.Now}, keys{}, tok, "different nonce")
	bad(Expect{Now: now.Add(11 * time.Minute)}, keys{}, tok, "older than")
	bad(Expect{Now: now.Add(-3 * time.Minute)}, keys{}, tok, "future")
	// After a rotation the chain stores another key: the old one no longer proves.
	bad(want, keys{addr: other.PubKey().Bytes()}, tok, "doesn't sign for")
	// And the new one does.
	rotated, err := Sign(addr, want.Audience, want.Nonce, now, signer(other))
	require.NoError(t, err)
	r, err = Verify(ctx, keys{addr: other.PubKey().Bytes()}, rotated.Token(), want)
	require.NoError(t, err)
	require.True(t, r.Valid, r.Problems)
	// Another account's key, claiming this account.
	bad(want, keys{}, rotated.Token(), "doesn't sign for")
	_ = otherAddr
	// A statement edited after signing.
	edited := p
	edited.Statement.Nonce = "n-87654321"
	bad(Expect{Now: want.Now}, keys{}, edited.Token(), "signature doesn't match")
	// No nonce asked for: a short one is refused.
	short, err := Sign(addr, "", "abc", now, signer(sk))
	require.NoError(t, err)
	bad(Expect{Now: want.Now}, keys{}, short.Token(), "under 8")
	// The node can't be read.
	down, err := Sign(addr, "", "n-12345678", now, signer(sk))
	require.NoError(t, err)
	_, err = Verify(ctx, failing{}, down.Token(), Expect{Now: want.Now})
	require.ErrorIs(t, err, ErrUnavailable)
}

type failing struct{}

func (failing) AccountPubKey(context.Context, string) ([]byte, error) { return nil, errors.New("down") }

func TestParseRefuses(t *testing.T) {
	sk, addr := newKey(t, 3)
	now := time.Unix(1_800_000_000, 0)
	for _, f := range []string{"line\nbreak", " lead", "tab\there", strings.Repeat("x", MaxField+1)} {
		_, err := Sign(addr, f, "n-12345678", now, signer(sk))
		require.Error(t, err, "audience %q", f)
		_, err = Sign(addr, "", f, now, signer(sk))
		require.Error(t, err, "nonce %q", f)
	}
	_, err := Sign(addr, "", "", now, signer(sk))
	require.ErrorContains(t, err, "nonce is required")
	_, err = Sign("cosmos1xyz", "", "n-12345678", now, signer(sk))
	require.Error(t, err)

	p, err := Sign(addr, "a", "n-12345678", now, signer(sk))
	require.NoError(t, err)
	tok := p.Token()
	for _, s := range []string{"", "aid2." + tok[5:], tok + ".x", strings.Replace(tok, ".", ".!", 1)} {
		_, err := Parse(s)
		require.Error(t, err, s)
	}
	// The statement can never be a SignDoc (whose bytes start with field 1, 0x0a).
	require.NotEqual(t, byte(0x0a), p.Statement.Bytes()[0])
}

func TestMain(m *testing.M) {
	// Every binary sets Aether's prefixes at start (app.SetAddressPrefixes);
	// wallet.SignsFor compares addresses in them.
	sdk.GetConfig().SetBech32PrefixForAccount("aether", "aetherpub")
	m.Run()
}
