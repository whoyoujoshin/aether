package pow_test

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	pow "github.com/whoyoujoshin/aether/x/pow"
)

// The keeper counts an epoch's blocks and each miner's signatures from
// SigningProofHeight on aether-1 (block 1 on rehearsals, never elsewhere),
// holds at the boundary every validator under SigningProofBps of the
// blocks, and clears the epoch's counts.
func TestSigningProof_CountsAndHolds(t *testing.T) {
	k, ctx, _ := setupKeeper(t)
	signer := sdk.AccAddress([]byte("signer______________"))
	sloppy := sdk.AccAddress([]byte("sloppy______________"))
	silent := sdk.AccAddress([]byte("silent______________"))

	run := func(ctx sdk.Context, blocks int) {
		for i := 0; i < blocks; i++ {
			k.RecordProofBlockForTest(ctx)
			k.RecordProofSignatureForTest(ctx, signer)
			if i%5 != 0 { // signs 80%
				k.RecordProofSignatureForTest(ctx, sloppy)
			}
		}
	}

	// aether-1, from the height: counted.
	c := ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(pow.SigningProofHeight)
	epoch := k.CurrentEpoch(c)
	run(c, 100)
	signed, blocks := k.ProofSignatures(c, epoch, signer)
	require.Equal(t, int64(100), signed)
	require.Equal(t, int64(100), blocks)
	held := k.UnprovenSignersForTest(c, epoch, signer, sloppy, silent)
	require.Equal(t, map[string]bool{string(sloppy): true, string(silent): true}, held)
	signed, blocks = k.ProofSignatures(c, epoch, signer)
	require.Zero(t, signed+blocks, "the epoch's counts are cleared")

	// No blocks counted: everyone is held.
	require.Len(t, k.UnprovenSignersForTest(c, epoch, signer), 1)

	// aether-1 below the height, the retired testnet, devnets: nothing
	// counted and nobody held.
	for _, c := range []sdk.Context{
		ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(pow.SigningProofHeight - 1),
		ctx.WithChainID(gates.TestnetChainID).WithBlockHeight(50_000_000),
		ctx.WithChainID("aether-devnet-1").WithBlockHeight(50_000_000),
	} {
		run(c, 10)
		_, blocks := k.ProofSignatures(c, k.CurrentEpoch(c), signer)
		require.Zero(t, blocks, c.ChainID())
		require.Nil(t, k.UnprovenSignersForTest(c, k.CurrentEpoch(c), signer), c.ChainID())
	}

	// Rehearsals from block 1.
	c = ctx.WithChainID("aether-rc-dev").WithBlockHeight(2)
	run(c, 10)
	_, blocks = k.ProofSignatures(c, k.CurrentEpoch(c), signer)
	require.Equal(t, int64(10), blocks)
}
