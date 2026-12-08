package pow_test

import (
	"testing"

	"cosmossdk.io/core/comet"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	pow "github.com/whoyoujoshin/aether/x/pow"
	"github.com/whoyoujoshin/aether/x/pow/testutil"
)

// A LastCommit as aether-1 saw them in December 2026: the validator over
// two-thirds commits, the other's precommit is nil, and a third validator
// is absent.
func commitWithNil(founder, nilVoter, absent []byte) testutil.FakeVoteInfos {
	return testutil.FakeVoteInfos{
		testutil.FakeVoteInfo{Voter: testutil.FakeValidator{Addr: founder}, Flag: comet.BlockIDFlagCommit},
		testutil.FakeVoteInfo{Voter: testutil.FakeValidator{Addr: nilVoter}, Flag: comet.BlockIDFlagNil},
		testutil.FakeVoteInfo{Voter: testutil.FakeValidator{Addr: absent}, Flag: comet.BlockIDFlagAbsent},
	}
}

// From NilSignedHeight on aether-1 a nil precommit counts as signed for
// the signing proof and the downtime check; an absent vote never does.
// Before it, and on the retired testnet, only commit votes count.
func TestNilSigned_CountsForProofAndLiveness(t *testing.T) {
	const h = 70_000
	pow.SetNilSignedHeightForTest(t, h)
	require.Equal(t, int64(66_240), pow.NilSignedHeight, "aether-1's height, chosen 2026-12-08")

	founderCons, nilCons, absentCons := []byte("cons_founder________"), []byte("cons_nil____________"), []byte("cons_absent_________")
	founder := sdk.AccAddress([]byte("founder_____________"))
	nilVoter := sdk.AccAddress([]byte("nil_voter___________"))
	absent := sdk.AccAddress([]byte("absent______________"))

	run := func(base sdk.Context, height int64) (pow.Keeper, sdk.Context) {
		k, ctx, _ := setupKeeper(t)
		ctx = base.WithMultiStore(ctx.MultiStore()).WithBlockHeight(height)
		for _, p := range []struct {
			cons []byte
			addr sdk.AccAddress
		}{{founderCons, founder}, {nilCons, nilVoter}, {absentCons, absent}} {
			k.SetConsensusToMiner(ctx, p.cons, p.addr)
			k.SetActiveValidator(ctx, p.addr)
		}
		vctx := setupLivenessCtx(ctx, commitWithNil(founderCons, nilCons, absentCons))
		// Enough blocks to remove anyone counted as missing (the window
		// is 1,440 blocks from SeatHardeningHeight).
		for i := 0; i < 1_500; i++ {
			k.CheckValidatorLiveness(vctx)
		}
		return k, ctx
	}

	_, base, _ := setupKeeper(t)
	mainnet := base.WithChainID(gates.MainnetChainID)

	// From the height: the nil voter signed every block and stays; the
	// absent one signed none (it is removed, or kept only by the removal
	// cap, but never credited).
	k, ctx := run(mainnet, h)
	epoch := k.CurrentEpoch(ctx)
	signed, blocks := k.ProofSignatures(ctx, epoch, nilVoter)
	require.Equal(t, blocks, signed, "every nil precommit counted")
	require.Positive(t, blocks)
	signed, _ = k.ProofSignatures(ctx, epoch, absent)
	require.Zero(t, signed, "an absent vote never counts")
	require.True(t, k.IsActiveValidator(ctx, nilVoter), "a validator voting nil is not removed for downtime")
	require.Empty(t, k.UnprovenSignersForTest(ctx, epoch, founder, nilVoter)[string(nilVoter)], "the nil voter is not held")

	// The block before the height: the nil voter is counted missing, as
	// before (held at the boundary, and on the way to removal).
	k, ctx = run(mainnet, h-1)
	epoch = k.CurrentEpoch(ctx)
	signed, _ = k.ProofSignatures(ctx, epoch, nilVoter)
	require.Zero(t, signed)
	require.True(t, k.UnprovenSignersForTest(ctx, epoch, founder, nilVoter)[string(nilVoter)], "held before the height")

	// The retired testnet and devnets never count nil (their signing
	// proof is off too, so check the downtime side: nil is missed).
	for _, id := range []string{gates.TestnetChainID, "aether-devnet-1"} {
		k, ctx = run(base.WithChainID(id), 50_000_000)
		missedNil := !k.IsActiveValidator(ctx, nilVoter)
		missedAbsent := !k.IsActiveValidator(ctx, absent)
		require.Equal(t, missedAbsent, missedNil, "%s: nil treated as absent", id)
	}

	// Rehearsal chains from block 1.
	k, ctx = run(base.WithChainID("aether-rc-dev"), 2)
	signed, blocks = k.ProofSignatures(ctx, k.CurrentEpoch(ctx), nilVoter)
	require.Equal(t, blocks, signed)
}
