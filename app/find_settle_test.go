package app_test

import (
	"context"
	"sync/atomic"
	"testing"

	sdkmath "cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/miner"
	"github.com/whoyoujoshin/aether/x/pow"
)

// A lone native find on a chain with no merged mining, through the real
// bank and EndBlock (x/pow/find_settle.go): its transaction pays the
// native share and names the top-up, EndBlock pays the rest, and the
// miner ends the block with the full reward less the treasury's 15%
// (within the 1 uaeth two payments can round to), every invariant
// holding.
func TestFindSettle_LoneFindIsPaidInFullByTheEndOfItsBlock(t *testing.T) {
	c := newTippingChain(t, "0.0001uaeth", "m1")
	c.fund("m1")
	c.app.PowKeeper.SetDifficulty(c.ctx(), sdkmath.NewInt(4))
	c.block()
	height := c.height
	prevHash, ok := c.app.PowKeeper.GetRecentHash(c.ctx(), height)
	require.True(t, ok)
	diff, ok := c.app.PowKeeper.GetRecentDifficulty(c.ctx(), height)
	require.True(t, ok)
	var n atomic.Uint64
	f, ok := miner.Search(context.Background(), miner.Header{Height: uint64(height), Timestamp: e2eGenesisTime.Unix(), PrevHash: prevHash,
		MerkleRoot: miner.MerkleRoot, Difficulty: diff.Uint64(), Miner: c.addr("m1")}, 0, 1, 1_000_000, &n)
	require.True(t, ok)
	tx := c.signWithFee("m1", &pow.MsgSubmitPoW{Miner: c.addr("m1").String(), Submission: &pow.MsgSubmitPoW_Native{Native: &pow.NativeSubmission{
		Height: f.Height, Timestamp: f.Timestamp, PrevHash: f.PrevHash, MerkleRoot: f.MerkleRoot, Nonce: f.Nonce, Difficulty: f.Difficulty,
	}}}, 0)

	reward := c.app.PowKeeper.GetBlockReward(c.ctx())
	before := c.app.BankKeeper.GetBalance(c.ctx(), c.addr("m1"), "uaeth").Amount
	out := c.block(tx)
	require.Zero(t, out[0].Code, out[0].Log)

	var topUp string
	for _, e := range out[0].Events {
		if e.Type == pow.EventTypeFind {
			for _, a := range e.Attributes {
				if a.Key == "topup_if_alone" {
					topUp = a.Value
				}
			}
		}
	}
	require.NotEmpty(t, topUp, "the find's transaction names the top-up it gets alone")

	got := c.app.BankKeeper.GetBalance(c.ctx(), c.addr("m1"), "uaeth").Amount.Sub(before)
	want := reward.Sub(sdkmath.LegacyNewDecFromInt(reward).Mul(sdkmath.LegacyMustNewDecFromStr("0.15")).TruncateInt())
	require.True(t, got.Sub(want).Abs().LTE(sdkmath.OneInt()), "miner got %s, one payment of the full reward gives %s", got, want)
	require.Zero(t, c.app.PowKeeper.FindTopUpsHeld(c.ctx()), "EndBlock clears what it held")
	require.NoError(t, c.app.CheckInvariants(c.ctx()))
}
