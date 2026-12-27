package pow_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x/pow"
)

// GOV-2's upper bounds on MsgUpdateParams apply from the consensus
// hardening height, like the release's other rules, not from whenever a
// node happens to run the new binary: a value over a bound that a binary
// without them accepts (top_k_size 1,001 does nothing harmful there) must
// be accepted below the height by this one too, or the two disagree on
// the block that carries it while validators are still swapping.
func TestParamBounds_FromTheHeight(t *testing.T) {
	const h = int64(2_880)
	defer pow.SetParamBoundsHeightForTest(h)()

	over := func(chainID string, height int64) error {
		k, ctx, _ := setupKeeper(t)
		ctx = ctx.WithChainID(chainID).WithBlockHeight(height).WithBlockTime(time.Now())
		srv := pow.NewMsgServerImpl(k)
		_, err := srv.UpdateParams(ctx, &pow.MsgUpdateParams{
			Authority: k.GetAuthority(), EpochLength: 1440, TopKSize: pow.MaxTopKSize + 1,
			BondCooldown: 43_200, RecencyWindowK: 100, BeaconRoundsPerBlock: 0,
		})
		if err == nil {
			require.Equal(t, pow.MaxTopKSize+1, k.GetTopKSize(ctx))
		}
		return err
	}
	require.NoError(t, over("aether-1", h-1), "below the height: accepted, as every binary before did")
	require.ErrorContains(t, over("aether-1", h), "top_k_size is at most")
	require.ErrorContains(t, over("aether-rc-1", 1), "top_k_size is at most")
	require.NoError(t, over("", 50_000_000), "never off aether-1 and rehearsals")
	require.NoError(t, over("aether-testnet-1", 50_000_000))

}
