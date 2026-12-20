package pow_test

import (
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x/pow"
)

// settleCase is a tracks case on a rehearsal chain, where find settlement
// is on from block 1; quietNative/quietAux leave that track's last find
// outside the active window, otherwise it found a minute ago.
func settleCase(t *testing.T, quietNative, quietAux bool) (*auxPowCase, []byte) {
	t.Helper()
	c, nativeHash := newTracksCase(t)
	c.ctx = c.ctx.WithChainID("aether-rc-settle")
	now := c.ctx.BlockTime().Unix()
	if !quietNative {
		c.k.SetLastBlockTime(c.ctx, now-60)
	}
	if !quietAux {
		c.k.SetAuxLastBlockTime(c.ctx, now-60)
	}
	c.k.SetAuxDifficulty(c.ctx, math.NewInt(auxTestDifficulty))
	return c, nativeHash
}

// minted is everything minted so far, in uaeth.
func (c *auxPowCase) minted() int64 {
	var n int64
	for _, m := range c.bank.MintCalls {
		n += m.Coins.AmountOf("uaeth").Int64()
	}
	return n
}

func (c *auxPowCase) mints() []string {
	var out []string
	for _, m := range c.bank.MintCalls {
		out = append(out, m.Coins.String())
	}
	return out
}

// Venci's report: with both tracks quiet, the block's two finds earned
// 175% or 125% of a reward depending on their order. From the height they
// earn 75% and 25% in either order.
func TestFindSettle_OrderDoesNotChangeThePay(t *testing.T) {
	for _, quiet := range [][2]bool{{true, true}, {true, false}, {false, true}, {false, false}} {
		for _, auxFirst := range []bool{false, true} {
			c, nativeHash := settleCase(t, quiet[0], quiet[1])
			if auxFirst {
				require.NoError(t, c.submit(c.proof(t, c.pool)))
				require.NoError(t, c.submitNative(nativeHash, 1))
			} else {
				require.NoError(t, c.submitNative(nativeHash, 1))
				require.NoError(t, c.submit(c.proof(t, c.pool)))
			}
			c.k.SettleFinds(c.ctx)
			require.EqualValues(t, testReward, c.minted(), "quiet native %v, quiet aux %v, aux first %v: %v", quiet[0], quiet[1], auxFirst, c.mints())
			require.Zero(t, c.k.FindTopUpsHeld(c.ctx))
			if auxFirst {
				require.Equal(t, []string{"1250000uaeth", "3750000uaeth"}, c.mints())
			} else {
				require.Equal(t, []string{"3750000uaeth", "1250000uaeth"}, c.mints())
			}
		}
	}
}

// A track finding alone while the other is quiet still earns the full
// reward: its share in its transaction, the rest in EndBlock.
func TestFindSettle_LoneTrackIsToppedUpAtEndBlock(t *testing.T) {
	c, nativeHash := settleCase(t, true, true)
	require.NoError(t, c.submitNative(nativeHash, 1))
	require.Equal(t, []string{"3750000uaeth"}, c.mints())
	require.Equal(t, 1, c.k.FindTopUpsHeld(c.ctx))
	c.k.SettleFinds(c.ctx)
	require.Equal(t, []string{"3750000uaeth", "1250000uaeth"}, c.mints())
	require.Zero(t, c.k.FindTopUpsHeld(c.ctx))
	c.k.SettleFinds(c.ctx) // nothing held: nothing paid twice
	require.EqualValues(t, testReward, c.minted())

	c, _ = settleCase(t, true, true)
	require.NoError(t, c.submit(c.proof(t, c.pool)))
	c.k.SettleFinds(c.ctx)
	require.Equal(t, []string{"1250000uaeth", "3750000uaeth"}, c.mints())
}

// While the other track is mining, a lone find's share is final: nothing
// is held for EndBlock.
func TestFindSettle_NoTopUpWhileTheOtherTrackMines(t *testing.T) {
	c, nativeHash := settleCase(t, false, false)
	require.NoError(t, c.submitNative(nativeHash, 1))
	require.Zero(t, c.k.FindTopUpsHeld(c.ctx))
	c.k.SettleFinds(c.ctx)
	require.Equal(t, []string{"3750000uaeth"}, c.mints())
}

// The find's transaction names its track, and the top-up it would get
// alone, for wallets (EventTypeFind); EndBlock records the top-up.
func TestFindSettle_Events(t *testing.T) {
	c, nativeHash := settleCase(t, true, true)
	require.NoError(t, c.submitNative(nativeHash, 1))
	var find sdk.Event
	for _, e := range c.ctx.EventManager().Events() {
		if e.Type == pow.EventTypeFind {
			find = e
		}
	}
	attrs := map[string]string{}
	for _, a := range find.Attributes {
		attrs[a.Key] = a.Value
	}
	require.Equal(t, "native", attrs["track"])
	require.Equal(t, "3750000uaeth", attrs["amount"])
	require.Equal(t, "1250000uaeth", attrs["topup_if_alone"])

	c.ctx = c.ctx.WithEventManager(sdk.NewEventManager())
	c.k.SettleFinds(c.ctx)
	var topUp []string
	for _, e := range c.ctx.EventManager().Events() {
		if e.Type == pow.EventTypeFindTopUp {
			for _, a := range e.Attributes {
				topUp = append(topUp, a.Key+"="+a.Value)
			}
		}
	}
	require.Contains(t, topUp, "amount=1250000uaeth")
	require.Contains(t, topUp, "track=native")
}

// Before the height (an empty chain ID never has it) the old rule stands,
// order-dependent pay and all: this pins what the height changes.
func TestFindSettle_BeforeTheHeightPayIsOrderDependent(t *testing.T) {
	c, nativeHash := newTracksCase(t)
	c.k.SetAuxDifficulty(c.ctx, math.NewInt(auxTestDifficulty))
	require.NoError(t, c.submit(c.proof(t, c.pool)))
	require.NoError(t, c.submitNative(nativeHash, 1))
	c.k.SettleFinds(c.ctx)
	require.Equal(t, []string{"5000000uaeth", "3750000uaeth"}, c.mints(), "175% of a reward")
}

// On aether-1 it starts at FindSettleHeight, not before.
func TestFindSettle_MainnetGate(t *testing.T) {
	restore := pow.SetFindSettleHeightForTest(pow.MergedMiningActivationHeight + 1)
	defer restore()
	c, nativeHash := settleCase(t, true, true)
	c.ctx = c.ctx.WithChainID("aether-1")
	require.NoError(t, c.submitNative(nativeHash, 1))
	require.Equal(t, []string{"5000000uaeth"}, c.mints(), "below the height: the old rule")

	c, nativeHash = settleCase(t, true, true)
	c.ctx = c.ctx.WithChainID("aether-1").WithBlockHeight(pow.MergedMiningActivationHeight + 1)
	require.NoError(t, c.submitNative(nativeHash, 1))
	require.Equal(t, []string{"3750000uaeth"}, c.mints(), "from the height: the share now, the rest at EndBlock")
}
