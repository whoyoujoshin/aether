package pow_test

import (
	"testing"
	"time"

	"cosmossdk.io/core/comet"
	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	cometed25519 "github.com/cometbft/cometbft/crypto/ed25519"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x/pow"
	"github.com/whoyoujoshin/aether/x/pow/testutil"
)

// Evidence can name a key whose miner CometBFT no longer holds; a power-0
// update for such a key is refused by CometBFT, which halts every node.
// applyToComet does what CometBFT's state.updateState does with a block's
// validator updates. An error there fails ApplyBlock on every node.
func applyToComet(t *testing.T, set *cmttypes.ValidatorSet, updates []abci.ValidatorUpdate) error {
	t.Helper()
	changes, err := cmttypes.PB2TM.ValidatorUpdates(updates)
	require.NoError(t, err)
	if len(changes) == 0 {
		return nil
	}
	return set.UpdateWithChangeSet(changes)
}

func evidenceBlock(t *testing.T, am pow.AppModule, ctx sdk.Context, set *cmttypes.ValidatorSet, ev ...comet.Evidence) error {
	t.Helper()
	ctx = ctx.WithCometInfo(testutil.FakeBlockInfo{Evidence: testutil.FakeEvidenceList(ev), LastCommit: testutil.FakeCommitInfo{VoteList: testutil.FakeVoteInfos{}}})
	require.NoError(t, am.BeginBlock(ctx))
	updates, err := am.EndBlock(ctx)
	require.NoError(t, err)
	return applyToComet(t, set, updates)
}

// evidence for a key the miner has since rotated away from.
func TestEvidence_AfterKeyRotationKeepsTheSetValid(t *testing.T) {
	k, ctx, _ := setupKeeper(t)
	ctx = ctx.WithChainID("aether-rc-evidence").WithBlockHeight(100).WithBlockTime(time.Now())
	k.SetEpochLength(ctx, 1440)
	srv := pow.NewMsgServerImpl(k)
	am := pow.NewAppModule(codec.NewProtoCodec(codectypes.NewInterfaceRegistry()), k)

	honest, honest2, attacker := sdk.AccAddress("audit_honest_miner__"), sdk.AccAddress("audit_honest_miner_2"), sdk.AccAddress("audit_attacker_miner")
	hk, hk2, ak1, ak2 := newConsensusKey(t), newConsensusKey(t), newConsensusKey(t), newConsensusKey(t)
	require.NoError(t, register(srv, ctx, honest, hk))
	require.NoError(t, register(srv, ctx, honest2, hk2))
	k.SetActiveValidator(ctx, honest2)
	require.NoError(t, register(srv, ctx, attacker, ak1))
	k.SetActiveValidator(ctx, honest)
	k.SetActiveValidator(ctx, attacker)
	set := cmttypes.NewValidatorSet([]*cmttypes.Validator{
		cmttypes.NewValidator(cometed25519.PubKey(hk.pub), 50_000_000),
		cmttypes.NewValidator(cometed25519.PubKey(hk2.pub), 40_000_000),
		cmttypes.NewValidator(cometed25519.PubKey(ak1.pub), 10_000_000),
	})

	// Block 100: the attacker registers a new key. Its old key is revoked.
	require.NoError(t, register(srv, ctx, attacker, ak2))
	require.NoError(t, evidenceBlock(t, am, ctx, set), "the rotation itself commits")
	require.Equal(t, 2, set.Size())

	// Block 101: evidence of the old key's double-sign arrives.
	ctx = ctx.WithBlockHeight(101)
	ev := testutil.FakeEvidence{
		MisbehaviorType:    comet.MisbehaviorType(1),
		OffendingValidator: testutil.FakeValidator{Addr: cometed25519.PubKey(ak1.pub).Address(), Pow: 10_000_000},
		AtHeight:           90, AtTime: time.Now(), VotingPowerTotal: 100_000_000,
	}
	err := evidenceBlock(t, am, ctx, set, ev)
	require.NoError(t, err, "CometBFT refuses this block's validator updates: every node halts here")
}

// the double-signer has left the set when the evidence lands.
func TestEvidence_AfterLeavingTheSetKeepsTheSetValid(t *testing.T) {
	k, ctx, _ := setupKeeper(t)
	ctx = ctx.WithChainID("aether-rc-evidence").WithBlockHeight(1439).WithBlockTime(time.Now())
	k.SetEpochLength(ctx, 1440)
	srv := pow.NewMsgServerImpl(k)
	am := pow.NewAppModule(codec.NewProtoCodec(codectypes.NewInterfaceRegistry()), k)

	honest, attacker := sdk.AccAddress("audit_honest_miner__"), sdk.AccAddress("audit_attacker_miner")
	hk, ak := newConsensusKey(t), newConsensusKey(t)
	require.NoError(t, register(srv, ctx, honest, hk))
	require.NoError(t, register(srv, ctx, attacker, ak))
	k.SetActiveValidator(ctx, honest)
	k.SetActiveValidator(ctx, attacker)
	set := cmttypes.NewValidatorSet([]*cmttypes.Validator{
		cmttypes.NewValidator(cometed25519.PubKey(hk.pub), 90_000_000),
		cmttypes.NewValidator(cometed25519.PubKey(ak.pub), 10_000_000),
	})

	// Boundaries at which only the honest miner has work (and signs): the
	// attacker's share falls 10 points each until it is unseated.
	for i := 0; i < 12 && k.IsActiveValidator(ctx, attacker); i++ {
		ctx = ctx.WithBlockHeight(int64(i+1)*1440 - 1)
		k.AddSeatWork(ctx, k.CurrentEpoch(ctx), honest, math.NewInt(1_000_000))
		k.RecordProofSignatureForTest(ctx, honest)
		require.NoError(t, evidenceBlock(t, am, ctx, set), "each boundary commits")
	}
	require.Equal(t, 1, set.Size())
	require.False(t, k.IsActiveValidator(ctx, attacker), "the attacker is unseated, by the rule")

	ctx = ctx.WithBlockHeight(ctx.BlockHeight() + 5)
	ev := testutil.FakeEvidence{
		MisbehaviorType:    comet.MisbehaviorType(1),
		OffendingValidator: testutil.FakeValidator{Addr: cometed25519.PubKey(ak.pub).Address(), Pow: 10_000_000},
		AtHeight:           ctx.BlockHeight() - 100, AtTime: time.Now(), VotingPowerTotal: 100_000_000,
	}
	err := evidenceBlock(t, am, ctx, set, ev)
	require.NoError(t, err, "CometBFT refuses this block's validator updates: every node halts here")
}
