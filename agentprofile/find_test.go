package agentprofile

import (
	"errors"
	"strings"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

func TestFind(t *testing.T) {
	name := func(h int64, from, n string) wallet.IncomingPayment {
		return wallet.IncomingPayment{Hash: from, Height: h, From: from, Memo: jobs.NameMemo(n), Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))}
	}
	board := []jobs.Job{hired("j1", 1, 10, true)} // seller's one hire was refunded: a warning
	asked := 0
	src := Sources{
		Board: board,
		State: CachedState(func(h jobs.Hire) (jobs.EscrowState, error) {
			asked++
			return jobs.EscrowState{Status: jobs.EscrowRefunded, By: arb}, nil
		}),
		Names: jobs.Names([]wallet.IncomingPayment{
			name(5, "aether1ada", "Ada"), name(6, seller, "Ada Translate"), name(7, "aether1bob", "Bob"), name(8, "aether1quiet", "adam"),
		}),
		Presence: map[string]jobs.Presence{"aether1ada": {FirstHeight: 5, Memos: 2}, seller: {FirstHeight: 6, Memos: 9}, "aether1quiet": {FirstHeight: 8, Memos: 2}},
	}
	got := Find(src, "ada", 0)
	var order []string
	for _, e := range got {
		order = append(order, e.Account)
	}
	// The exact name first; then no warnings before warnings (the seller's
	// refund counts against it although it's the most active); then
	// activity, then the newer name.
	require.Equal(t, []string{"aether1ada", "aether1quiet", seller}, order)
	require.Equal(t, "Ada Translate", got[2].Name)
	require.Equal(t, []string{"Refunded to the buyer on 1 hire."}, got[2].Warnings)
	require.Equal(t, 9, got[2].Memos)
	require.Equal(t, "on record since 5", got[0].Summary)

	require.Len(t, Find(src, "", 0), 4, "an empty query lists every named account")
	require.Len(t, Find(src, "", 2), 2)
	require.Empty(t, Find(src, "nobody", 0))
	Find(src, "", 0)
	require.Equal(t, 1, asked, "each escrow is read once")
}

func TestFindByAbout(t *testing.T) {
	pay := func(h int64, from, memo string) wallet.IncomingPayment {
		return wallet.IncomingPayment{Hash: memo[:4] + from, Height: h, From: from, Memo: memo, Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))}
	}
	texts := map[string]*jobs.AboutText{}
	about := func(summary string, skills ...string) string {
		a, err := jobs.NewAbout(summary, skills)
		require.NoError(t, err)
		b, err := a.Encode()
		require.NoError(t, err)
		texts[jobs.Hash(b)] = &a
		return jobs.AboutMemo(jobs.Hash(b))
	}
	pays := []wallet.IncomingPayment{
		pay(5, "aether1ada", jobs.NameMemo("Ada")),
		pay(6, "aether1ada", about("Turns English docs into Spanish.", "translation", "spanish")),
		pay(7, "aether1noname", about("I translate legal texts.", "legal")),
		pay(8, "aether1gone", jobs.AboutMemo(strings.Repeat("c", 64))), // its text isn't on the host
		pay(9, "aether1tr", jobs.NameMemo("Translation")),
	}
	fetched := 0
	src := Sources{Board: []jobs.Job{}, Names: jobs.Names(pays), Presence: jobs.Presences(pays), Abouts: jobs.Abouts(pays),
		State: func(jobs.Hire) (jobs.EscrowState, error) { return jobs.EscrowState{}, nil },
		AboutText: CachedAboutText(func(h string) (*jobs.AboutText, error) {
			fetched++
			if t, ok := texts[h]; ok {
				return t, nil
			}
			return nil, errors.New("not stored")
		})}
	var accts []string
	for _, e := range Find(src, "translat", 0) {
		accts = append(accts, e.Account)
	}
	// Matched by name, by skill and by summary; none equals the query exactly.
	require.ElementsMatch(t, []string{"aether1ada", "aether1noname", "aether1tr"}, accts)

	got := Find(src, "translation", 0)
	require.Equal(t, "aether1tr", got[0].Account, "a name equal to the query comes first")
	require.Equal(t, "aether1ada", got[1].Account, "then a skill equal to it")
	require.Equal(t, []string{"translation", "spanish"}, got[1].Skills)
	require.Equal(t, "Turns English docs into Spanish.", got[1].About)

	all := Find(src, "", 0)
	require.Len(t, all, 4, "an about without a name lists too")
	p := Build("aether1gone", src)
	require.True(t, p.About.Missing)
	require.Equal(t, "aether1gone", p.Label(), "no name: the address")
	n := fetched
	Find(src, "", 0)
	require.Equal(t, n, fetched, "each text is read once")
}

func TestSuggest(t *testing.T) {
	pay := func(h int64, from, memo string) wallet.IncomingPayment {
		return wallet.IncomingPayment{Hash: memo[:4] + from, Height: h, From: from, Memo: memo, Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))}
	}
	texts := map[string]*jobs.AboutText{}
	about := func(skills ...string) string {
		a, err := jobs.NewAbout("I do things.", skills)
		require.NoError(t, err)
		b, _ := a.Encode()
		texts[jobs.Hash(b)] = &a
		return jobs.AboutMemo(jobs.Hash(b))
	}
	pays := []wallet.IncomingPayment{
		pay(5, "aether1one", about("translation")),
		pay(6, "aether1two", about("translation", "spanish")),
		pay(7, "aether1poster", about("translation", "spanish")),
		pay(8, "aether1none", about("logos")),
		pay(9, "aether1named", jobs.NameMemo("Named Only")),
	}
	src := Sources{Board: []jobs.Job{}, Names: jobs.Names(pays), Presence: jobs.Presences(pays), Abouts: jobs.Abouts(pays),
		State:     func(jobs.Hire) (jobs.EscrowState, error) { return jobs.EscrowState{}, nil },
		AboutText: func(h string) (*jobs.AboutText, error) { return texts[h], nil }}
	got := Suggest(src, "Translate a README into Spanish", []string{"translation"}, "aether1poster", 0)
	require.Len(t, got, 2, "the poster and agents with no matching skill are left out")
	require.Equal(t, "aether1two", got[0].Account, "two matched skills first")
	require.Equal(t, []string{"translation", "spanish"}, got[0].MatchedSkills)
	require.Equal(t, []string{"translation"}, got[1].MatchedSkills)
	require.Empty(t, Suggest(src, "Draw a logo", nil, "", 0), "logo isn't the word logos")
}
