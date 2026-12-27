package inflowcap_test

import (
	"fmt"
	"testing"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	"github.com/stretchr/testify/require"
)

// The index of transfer channels by escrow address (audit pass 3,
// IBC-1): an entry is found by its escrow address in one read whose gas
// doesn't depend on how many entries there are, and the index shares no
// key with the allowlist or the in-flight records.
func TestAudit3_IBC1_EscrowIndex(t *testing.T) {
	k, ctx := newKeeper(t, supplyBank{})
	escrow := func(id string) sdk.AccAddress { return transfertypes.GetEscrowAddress("transfer", id) }

	_, ok := k.EscrowChannel(ctx, escrow("channel-0"))
	require.False(t, ok)
	require.False(t, k.EscrowChannelsIndexed(ctx))

	gasOf := func(to sdk.AccAddress) (uint64, string, bool) {
		c := ctx.WithGasMeter(storetypes.NewGasMeter(1 << 40))
		id, ok := k.EscrowChannel(c, to)
		return c.GasMeter().GasConsumed(), id, ok
	}
	k.SetEscrowChannel(ctx, "channel-0")
	hit1, id, ok := gasOf(escrow("channel-0"))
	require.True(t, ok)
	require.Equal(t, "channel-0", id)
	miss1, _, ok := gasOf(escrow("channel-7777777"))
	require.False(t, ok)

	for i := 1; i <= 500; i++ {
		k.SetEscrowChannel(ctx, fmt.Sprintf("channel-%d", i))
	}
	k.SetEscrowChannelsIndexed(ctx)
	require.True(t, k.EscrowChannelsIndexed(ctx))
	hit2, id, ok := gasOf(escrow("channel-0"))
	require.True(t, ok)
	require.Equal(t, "channel-0", id)
	miss2, _, ok := gasOf(escrow("channel-7777777"))
	require.False(t, ok)
	require.Equal(t, hit1, hit2, "a hit costs the same among 501 entries as alone")
	require.Equal(t, miss1, miss2, "and a miss")

	n := 0
	k.IterateEscrowChannels(ctx, func(addr sdk.AccAddress, id string) bool {
		require.Equal(t, escrow(id), addr)
		n++
		return false
	})
	require.Equal(t, 501, n, "the marker is not an entry")

	// Nothing of it leaks into the module's other records.
	require.Empty(t, k.InFlightSends(ctx))
	require.Empty(t, k.GetParams(ctx).Entries)
	require.False(t, k.HasParams(ctx))
}
