package pow_test

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	pow "github.com/whoyoujoshin/aether/x/pow"
)

// From NativeCapRaiseHeight on aether-1 a fast find takes native
// difficulty past the stored max_difficulty (100,000,000 at genesis);
// below it, and on chains it doesn't apply to, it stops there, as every
// node replaying aether-1's first blocks computed it.
func TestAdjustDifficulty_NativeCapRaise(t *testing.T) {
	k, ctx, _ := setupKeeper(t)
	stored := math.NewInt(100_000_000)
	k.SetMaxDifficulty(ctx, stored.Int64())
	last := time.Unix(1_900_000_000, 0)
	fastFind := func(chainID string, height int64) math.Int {
		c := ctx.WithChainID(chainID).WithBlockHeight(height).WithBlockTime(last.Add(5 * time.Second))
		k.SetDifficulty(c, math.NewInt(99_000_000))
		k.SetLastBlockTime(c, last.Unix())
		return k.AdjustDifficulty(c)
	}

	// aether-1: clamped below the height, past 100M from it.
	require.Equal(t, stored, fastFind(gates.MainnetChainID, pow.NativeCapRaiseHeight-1))
	raised := fastFind(gates.MainnetChainID, pow.NativeCapRaiseHeight)
	require.True(t, raised.GT(stored), "got %s", raised)
	require.True(t, raised.LT(math.NewInt(110_000_000)), "one fast find moves it by ASERT's step, not to the new cap: got %s", raised)

	// Rehearsals from block 1; the retired testnet and devnets never.
	require.True(t, fastFind("aether-rc-dev", 2).GT(stored))
	for _, id := range []string{gates.TestnetChainID, "", "aether-devnet-1"} {
		require.Equal(t, stored, fastFind(id, 50_000_000), id)
	}

	// The new cap still binds.
	c := ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(pow.NativeCapRaiseHeight).WithBlockTime(last.Add(time.Second))
	k.SetDifficulty(c, math.NewInt(pow.NativeMaxDifficulty))
	k.SetLastBlockTime(c, last.Unix())
	require.Equal(t, math.NewInt(pow.NativeMaxDifficulty), k.AdjustDifficulty(c))

	// The AuxPoW track's cap is unchanged and equal to the new native one.
	require.Equal(t, pow.AuxMaxDifficulty, pow.NativeMaxDifficulty)

	// Below the height the cap in force is the stored one; from it, the new one.
	require.Equal(t, stored, k.NativeMaxDifficultyAt(ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(pow.NativeCapRaiseHeight-1)))
	require.Equal(t, math.NewInt(pow.NativeMaxDifficulty), k.NativeMaxDifficultyAt(ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(pow.NativeCapRaiseHeight)))
}
