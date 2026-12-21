package main

import (
	"context"
	"encoding/hex"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmttypes "github.com/cometbft/cometbft/types"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	gogoproto "github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

// fakeBlocks is a chain whose block h holds perBlock[h] transactions.
type fakeBlocks struct {
	height   int64
	perBlock map[int64]int
	reads    map[int64]int
}

func (f *fakeBlocks) tip(context.Context) (int64, error) { return f.height, nil }

func (f *fakeBlocks) txsAt(_ context.Context, h int64) ([]wallet.RecentTransaction, error) {
	f.reads[h]++
	out := []wallet.RecentTransaction{}
	for i := 0; i < f.perBlock[h]; i++ {
		out = append(out, wallet.RecentTransaction{Height: h, Hash: string(rune('a' + i))})
	}
	return out, nil
}

// The newest transactions come from walking back from the tip, newest
// first; a block is read once however often the list is asked for; and no
// request asks for more than recentMaxLimit.
func TestRecent_WalksBlocksAndReadsEachOnce(t *testing.T) {
	f := &fakeBlocks{height: 10, perBlock: map[int64]int{10: 2, 9: 0, 8: 3, 3: 1}, reads: map[int64]int{}}
	r := &recentReader{}

	got, err := r.recent(context.Background(), f, 4)
	require.NoError(t, err)
	require.Len(t, got, 4)
	require.Equal(t, []int64{10, 10, 8, 8}, []int64{got[0].Height, got[1].Height, got[2].Height, got[3].Height})
	require.Equal(t, "b", got[0].Hash, "newest first within a block too")

	// A second viewer inside recentTTL gets the same answer without a read.
	before := len(f.reads)
	_, err = r.recent(context.Background(), f, 2)
	require.NoError(t, err)
	require.Len(t, f.reads, before)

	// After the TTL only the new block is read.
	r.at = time.Now().Add(-recentTTL)
	f.height, f.perBlock[11] = 11, 1
	got, err = r.recent(context.Background(), f, 1000000)
	require.NoError(t, err)
	require.Len(t, got, 7, "everything there is, capped at recentMaxLimit")
	require.EqualValues(t, 11, got[0].Height)
	for h, n := range f.reads {
		require.Equal(t, 1, n, "block %d read more than once", h)
	}
}

// A refresh walks back at most recentMaxBlocks, however empty the chain is.
func TestRecent_BoundedWalk(t *testing.T) {
	f := &fakeBlocks{height: 100000, perBlock: map[int64]int{}, reads: map[int64]int{}}
	got, err := (&recentReader{}).recent(context.Background(), f, 20)
	require.NoError(t, err)
	require.Empty(t, got)
	require.Len(t, f.reads, recentMaxBlocks)
}

// A block's transactions carry their hash, height, code, first message
// type and the block's time.
func TestRecentFromBlock(t *testing.T) {
	msg, err := codectypes.NewAnyWithValue(&txtypes.TxBody{Memo: "x"})
	require.NoError(t, err)
	msg.TypeUrl = "/aether.pow.v1.MsgSubmitPoW"
	body, err := gogoproto.Marshal(&txtypes.TxBody{Messages: []*codectypes.Any{msg}})
	require.NoError(t, err)
	raw, err := gogoproto.Marshal(&txtypes.TxRaw{BodyBytes: body})
	require.NoError(t, err)

	b := &cmttypes.Block{}
	b.Height = 263144
	b.Time = time.Date(2026, 12, 21, 4, 11, 54, 0, time.UTC)
	b.Txs = cmttypes.Txs{raw, []byte("not a tx")}
	got := recentFromBlock(b, []*abci.ExecTxResult{{Code: 0}, {Code: 5}})
	require.Len(t, got, 2)
	require.Equal(t, "MsgSubmitPoW", got[0].MsgType)
	require.Equal(t, cmttypes.Tx(raw).Hash(), mustHex(t, got[0].Hash))
	require.EqualValues(t, 263144, got[0].Height)
	require.Equal(t, "2026-12-21T04:11:54Z", got[0].Timestamp)
	require.Equal(t, "", got[1].MsgType)
	require.EqualValues(t, 5, got[1].Code)
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	return b
}
