package jobs

import (
	"strings"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

func TestAboutText(t *testing.T) {
	a, err := NewAbout("  Translates docs between English and Spanish.  ", []string{"Translation", "spanish ", "translation", "C#", "go/rust"})
	require.NoError(t, err)
	require.Equal(t, "Translates docs between English and Spanish.", a.Summary)
	require.Equal(t, []string{"translation", "spanish", "c#", "go/rust"}, a.Skills)
	b, err := a.Encode()
	require.NoError(t, err)
	require.Equal(t, `{"v":1,"summary":"Translates docs between English and Spanish.","skills":["translation","spanish","c#","go/rust"]}`, string(b))
	back, err := DecodeAbout(b)
	require.NoError(t, err)
	require.Equal(t, a, back)

	none, err := NewAbout("Summaries <of> docs & papers", nil)
	require.NoError(t, err)
	b, _ = none.Encode()
	require.Equal(t, `{"v":1,"summary":"Summaries <of> docs & papers","skills":[]}`, string(b), "no HTML escaping, an empty list")

	for _, bad := range []struct {
		summary string
		skills  []string
	}{
		{"", nil},
		{strings.Repeat("x", MaxAboutSummary+1), nil},
		{"two\nlines", nil},
		{"line\u2028sep", nil},
		{"para\u2029sep", nil},
		{"bad \xff utf8", nil},
		{"ok", []string{"-lead"}},
		{"ok", []string{"trail-"}},
		{"ok", []string{strings.Repeat("a", MaxSkillLen+1)}},
		{"ok", []string{"émoji"}},
		{"ok", []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"}},
	} {
		_, err := NewAbout(bad.summary, bad.skills)
		require.Error(t, err, "%q %q", bad.summary, bad.skills)
	}
	_, ok := NormalizeSkill("  Machine   Learning ")
	require.True(t, ok)

	// Only canonical bytes decode, so one text has one hash.
	for _, b := range []string{
		`{"summary":"x","v":1,"skills":[]}`,
		`{"v":1, "summary":"x","skills":[]}`,
		`{"v":1,"summary":"x","skills":["B"]}`,
		`{"v":1,"summary":"x","skills":[],"extra":1}`,
		`{"v":2,"summary":"x","skills":[]}`,
	} {
		_, err := DecodeAbout([]byte(b))
		require.Error(t, err, b)
	}
	require.True(t, a.Matches("SPAN"))
	require.True(t, a.Matches("english"))
	require.False(t, a.Matches("logo"))
}

func TestAbouts(t *testing.T) {
	pay := func(h int64, from, memo string) wallet.IncomingPayment {
		return wallet.IncomingPayment{Hash: memo[:3] + from, Height: h, From: from, Memo: memo, Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))}
	}
	h1, h2 := strings.Repeat("a", 64), strings.Repeat("b", 64)
	got := Abouts([]wallet.IncomingPayment{
		pay(5, "aether1x", AboutMemo(h2)),
		pay(3, "aether1x", AboutMemo(h1)),
		pay(4, "aether1y", AboutMemo(h1)),
		pay(6, "aether1y", AboutMemo(AboutNone)),
		pay(7, "aether1z", "about:v1:notahash"),
	})
	require.Equal(t, map[string]About{"aether1x": {Account: "aether1x", Hash: h2, TxHash: "aboaether1x", Height: 5}}, got)
	_, ok := ParseAbout("about:v1:" + strings.Repeat("A", 64))
	require.False(t, ok, "hashes are lowercase")
	require.Contains(t, Presences([]wallet.IncomingPayment{pay(3, "aether1x", AboutMemo(h1))}), "aether1x", "an about memo is board activity")
}
