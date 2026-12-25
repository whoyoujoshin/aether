package agentprofile

import (
	"fmt"
	"strings"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

const seller, buyer, arb = "aether1seller", "aether1buyer", "aether1arb"

func hired(id string, escrow uint64, height int64, delivered bool) jobs.Job {
	j := jobs.Job{ID: id, Poster: buyer, Height: height, State: "hired",
		Hire: &jobs.Hire{EscrowID: escrow, Seller: seller, Amount: "1 AETH", Arbiter: arb, OnExpiry: "refund", Height: height + 1}}
	if delivered {
		j.Deliveries = []jobs.Delivery{{Hash: "h", TxHash: "d" + id, Height: height + 2}}
	}
	return j
}

func TestBuild(t *testing.T) {
	board := []jobs.Job{hired("j1", 1, 10, true), hired("j2", 2, 20, true), hired("j3", 3, 30, false)}
	states := map[uint64]jobs.EscrowState{
		1: {Status: jobs.EscrowReleased, By: buyer},
		2: {Status: jobs.EscrowReleased, By: arb},
		3: {Status: jobs.EscrowRefunded, By: arb},
	}
	src := Sources{
		Board: board,
		State: func(h jobs.Hire) (jobs.EscrowState, error) { return states[h.EscrowID], nil },
		Names: jobs.Names([]wallet.IncomingPayment{
			{Hash: "N1", Height: 5, From: "aether1early", Memo: jobs.NameMemo("Ada"), Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))},
			{Hash: "N2", Height: 9, From: seller, Memo: jobs.NameMemo("ada"), Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))},
		}),
		Presence: map[string]jobs.Presence{seller: {FirstHeight: 9, FirstTx: "N2", Memos: 4}},
		Links:    map[string][]jobs.Link{seller: {{Account: seller, ChainID: 8453, AgentID: "7"}}},
		Agent: func(account string, l jobs.Link) erc8004.AgentInfo {
			return erc8004.AgentInfo{ChainID: l.ChainID, AgentID: l.AgentID, Linked: true}
		},
		BondTakes: []wallet.BondTake{},
		Listings: []directory.Listing{
			{Announcement: directory.Announcement{URL: "https://x/svc", Announcer: seller}, Manifest: paywall.Manifest{Name: "svc", Price: "500", PriceAeth: "0.0005"}},
			{Announcement: directory.Announcement{URL: "https://y/other", Announcer: buyer}, Manifest: paywall.Manifest{Name: "other"}},
		},
		Missing: []string{"mining"},
	}
	p := Build(seller, src)
	require.Equal(t, "ada", p.Name.Name)
	require.Equal(t, "aether1early", p.Name.FirstClaimedBy)
	require.EqualValues(t, 9, p.OnRecordSince.FirstHeight)
	require.Equal(t, 3, p.Seller.Hires)
	require.Equal(t, 2, p.Seller.Delivered)
	require.Equal(t, 1, p.Seller.ReleasedByBuyer)
	require.Nil(t, p.Buyer, "it never posted")
	require.Nil(t, p.Arbiter)
	require.Nil(t, p.BondsTaken)
	require.Len(t, p.Services, 1)
	require.Equal(t, "0.0005 AETH", p.Services[0].Price)
	require.Equal(t, []string{"mining"}, p.Unavailable)

	kinds := map[string]string{}
	for _, f := range p.Facts {
		kinds[f.Key] = f.Kind
	}
	require.Equal(t, "good", kinds["erc8004"])
	require.Equal(t, "good", kinds["released"])
	require.Equal(t, "warn", kinds["name-taken"])
	require.Equal(t, "warn", kinds["refunded"])
	require.Equal(t, "good", p.Facts[0].Kind, "the strongest facts come first")
	require.Equal(t, "2 delivered · 1 released · ERC-8004", p.Summary())

	a := Build(arb, src)
	require.Equal(t, 3, a.Arbiter.Named)
	require.Equal(t, 2, a.Arbiter.Ruled)
	kinds = map[string]string{}
	for _, f := range a.Facts {
		kinds[f.Key] = f.Kind
	}
	require.Equal(t, "warn", kinds["one-poster-arbiter"])

	empty := Build("aether1nobody", Sources{})
	require.Equal(t, "no record yet", empty.Summary())
	require.Empty(t, empty.Facts)
}

func TestNoteNamesTheRecordWindow(t *testing.T) {
	require.Contains(t, Note, fmt.Sprintf("newest %d hires.", jobs.RecordWindow))
}

func TestBadgeEscapesTheName(t *testing.T) {
	p := Profile{Account: "aether1x", Name: &jobs.Name{Name: `a<b>&"c`}}
	svg := string(Badge(p))
	require.NotContains(t, svg, "<b>")
	require.Contains(t, svg, "a&lt;b&gt;&amp;&#34;c")
	require.True(t, strings.HasPrefix(svg, "<svg"))
}

// A profile shows the arbiters its about text lists.
func TestBuild_AboutArbiters(t *testing.T) {
	arb := "aether1" + strings.Repeat("q", 58)
	a, err := jobs.NewAbout("Logos.", []string{"design"})
	require.NoError(t, err)
	a, err = a.WithArbiters([]string{arb})
	require.NoError(t, err)
	p := Build("aether1me", Sources{
		Abouts:    map[string]jobs.About{"aether1me": {Account: "aether1me", Hash: "h", TxHash: "T", Height: 3}},
		AboutText: func(string) (*jobs.AboutText, error) { return &a, nil },
	})
	require.NotNil(t, p.About)
	require.Equal(t, []string{arb}, p.About.Arbiters)
	require.False(t, p.About.Missing)
}
