package pow

import (
	"testing"

	cometed25519 "github.com/cometbft/cometbft/crypto/ed25519"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
)

func TestParseRescue(t *testing.T) {
	r, ok := parseRescue("aether-1:134249:32487CC2D4E5F60718293A4B5C6D7E8F90ACD02A")
	require.True(t, ok)
	require.Equal(t, "aether-1", r.chainID)
	require.Equal(t, int64(134_249), r.height)
	require.Len(t, r.drop, 1)

	r, ok = parseRescue("aether-rc-x:13:AA00000000000000000000000000000000000000,BB00000000000000000000000000000000000000")
	require.True(t, ok)
	require.Len(t, r.drop, 2)

	for _, bad := range []string{"", "aether-1", "aether-1:134249", "aether-1:x:32487CC2D4E5F60718293A4B5C6D7E8F90ACD02A",
		"aether-1:1:32487CC2D4E5F60718293A4B5C6D7E8F90ACD02A", "aether-1:134249:nothex", "aether-1:134249:ABCD", ":134249:32487CC2D4E5F60718293A4B5C6D7E8F90ACD02A"} {
		_, ok := parseRescue(bad)
		require.False(t, ok, bad)
	}
}

// The rescue drops its validators from the active set at its chain and
// height only, and forgives evidence at that height only.
func TestApplyRescue(t *testing.T) {
	defer func(s string) { rescueSpec = s }(rescueSpec)
	k, ctx, _ := newKeyHeirKeeper(t)
	pub := cometed25519.GenPrivKey().PubKey()
	cons := pub.Address()
	miner := sdk.AccAddress([]byte("an_offline_validators_miner_32by"))
	k.SetValidatorPubkey(ctx, miner, pub.Bytes())
	k.SetConsensusToMiner(ctx, cons, miner)
	k.SetActiveValidator(ctx, miner)
	other := sdk.AccAddress([]byte("a_validator_still_online_32bytes"))
	k.SetActiveValidator(ctx, other)

	rescueSpec = "aether-1:134249:" + cons.String()
	for _, c := range []struct {
		chain  string
		height int64
	}{{gates.TestnetChainID, 134_249}, {"aether-1", 134_248}, {"aether-1", 134_250}} {
		k.applyRescue(ctx.WithChainID(c.chain).WithBlockHeight(c.height))
		require.True(t, k.IsActiveValidator(ctx, miner), "%s %d", c.chain, c.height)
	}
	at := ctx.WithChainID("aether-1").WithBlockHeight(134_249)
	k.applyRescue(at)
	require.False(t, k.IsActiveValidator(ctx, miner))
	require.True(t, k.IsActiveValidator(ctx, other))

	require.True(t, rescueForgives(at, 134_249))
	require.False(t, rescueForgives(at, 134_248))
	require.False(t, rescueForgives(at.WithChainID(gates.TestnetChainID), 134_249))

	rescueSpec = ""
	require.False(t, rescueForgives(at, 134_249), "no rescue, nothing forgiven")
}
