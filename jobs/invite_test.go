package jobs

import (
	"strings"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

func TestInvites(t *testing.T) {
	seller := "aether1" + strings.Repeat("q", 58)
	other := "aether1" + strings.Repeat("p", 58)
	_, err := InviteMemo("0123456789abcdef", "cosmos1abc")
	require.Error(t, err)
	_, err = InviteMemo("0123456789abcdef", strings.ToUpper(seller))
	require.Error(t, err, "lowercase only")
	m, err := InviteMemo("0123456789abcdef", seller)
	require.NoError(t, err)
	require.Equal(t, "job-invite:0123456789abcdef:"+seller, m)

	pay := func(hash string, h int64, from, memo string) wallet.IncomingPayment {
		return wallet.IncomingPayment{Hash: hash, Height: h, From: from, Memo: memo, Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))}
	}
	postTx := "00000000000000A1" + strings.Repeat("0", 48)
	id := IDOf(postTx)
	inv := func(s string) string { m, _ := InviteMemo(id, s); return m }
	board := Derive([]wallet.IncomingPayment{
		pay(postTx, 10, "aether1poster", PostMemo(strings.Repeat("a", 64))),
		pay("I0", 9, "aether1poster", inv(seller)), // before the post
		pay("I1", 11, "aether1poster", inv(seller)),
		pay("I2", 12, "aether1poster", inv(seller)),                      // again: the first stands
		pay("I3", 12, "aether1stranger", inv(other)),                     // not the poster
		pay("I4", 13, "aether1poster", InvitePrefix+id+":aether1poster"), // itself (and not an address)
		pay("I5", 14, "aether1poster", inv(other)),
	}, nil)
	require.Len(t, board, 1)
	require.Equal(t, []Invite{{Seller: seller, TxHash: "I1", Height: 11}, {Seller: other, TxHash: "I5", Height: 14}}, board[0].Invites)
	require.True(t, board[0].InvitedSeller(other))
	require.True(t, boardMemo(inv(seller)), "an invitation is board activity")

	// After a close, invitations don't count.
	closed := Derive([]wallet.IncomingPayment{
		pay(postTx, 10, "aether1poster", PostMemo(strings.Repeat("a", 64))),
		pay("C1", 11, "aether1poster", CloseMemo(id)),
		pay("I1", 12, "aether1poster", inv(seller)),
	}, nil)
	require.Empty(t, closed[0].Invites)
}

func TestDeclines(t *testing.T) {
	seller := "aether1" + strings.Repeat("q", 58)
	other := "aether1" + strings.Repeat("p", 58)
	_, err := DeclineMemo("0123")
	require.Error(t, err)
	m, err := DeclineMemo("0123456789abcdef")
	require.NoError(t, err)
	require.Equal(t, "job-decline:0123456789abcdef", m)

	pay := func(hash string, h int64, from, memo string) wallet.IncomingPayment {
		return wallet.IncomingPayment{Hash: hash, Height: h, From: from, Memo: memo, Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))}
	}
	postTx := "00000000000000A1" + strings.Repeat("0", 48)
	id := IDOf(postTx)
	inv := func(s string) string { m, _ := InviteMemo(id, s); return m }
	dec, _ := DeclineMemo(id)
	board := Derive([]wallet.IncomingPayment{
		pay(postTx, 10, "aether1poster", PostMemo(strings.Repeat("a", 64))),
		pay("D0", 10, seller, dec), // before it was invited
		pay("I1", 11, "aether1poster", inv(seller)),
		pay("I2", 11, "aether1poster", inv(other)),
		pay("D1", 12, seller, dec),
		pay("D2", 13, seller, dec),            // again: the first stands
		pay("D3", 13, "aether1stranger", dec), // not invited
	}, nil)
	require.Len(t, board, 1)
	j := board[0]
	require.True(t, j.DeclinedBy(seller))
	require.False(t, j.DeclinedBy(other))
	require.Equal(t, 1, j.Declines())
	require.Equal(t, Invite{Seller: seller, TxHash: "I1", Height: 11, DeclinedHeight: 12, DeclineTx: "D1"}, j.Invites[0])

	open := func(Hire) (EscrowState, error) { return EscrowState{Status: EscrowOpen}, nil }
	require.Empty(t, Inbox(board, seller, open), "a declined invitation leaves the seller's inbox")
	require.Equal(t, []InboxItem{{JobID: id, Kind: InboxInvited, Act: true, Height: 10}}, Inbox(board, other, open))
	require.Equal(t, 1, Inbox(board, "aether1poster", open)[0].Declines)
}
