package jobs

import (
	"strings"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

func TestWithdrawOffer(t *testing.T) {
	_, err := WithdrawMemo("0123")
	require.Error(t, err)
	pay := func(hash string, h int64, from, memo string) wallet.IncomingPayment {
		return wallet.IncomingPayment{Hash: hash, Height: h, From: from, Memo: memo, Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))}
	}
	postTx := "00000000000000B1" + strings.Repeat("0", 48)
	id := IDOf(postTx)
	w, _ := WithdrawMemo(id)
	offer := func(p string) string { m, _ := OfferMemo(id, p, ""); return m }
	board := Derive([]wallet.IncomingPayment{
		pay(postTx, 10, "aether1poster", PostMemo(strings.Repeat("a", 64))),
		pay("O1", 11, "aether1s1", offer("1 AETH")),
		pay("O2", 11, "aether1s2", offer("2 AETH")),
		pay("W1", 12, "aether1s1", w),               // s1 takes its offer back
		pay("W3", 12, "aether1s3", w),               // no offer: nothing
		pay("O3", 13, "aether1s2", offer("3 AETH")), // s2's latest stands
	}, nil)
	require.Len(t, board, 1)
	require.Len(t, board[0].Offers, 1)
	require.Equal(t, "aether1s2", board[0].Offers[0].Seller)
	require.Equal(t, "3 AETH", board[0].Offers[0].Price)
	require.Nil(t, board[0].OfferOf("aether1s1"))
}
