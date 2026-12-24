package agentprofile

import (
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
