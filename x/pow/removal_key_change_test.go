package pow_test

import (
	"testing"
	"time"

	"cosmossdk.io/core/comet"
	storetypes "cosmossdk.io/store/types"
	cometed25519 "github.com/cometbft/cometbft/crypto/ed25519"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x/pow"
	"github.com/whoyoujoshin/aether/x/pow/testutil"
)

// A removal is scheduled in BeginBlock (evidence, or the liveness rule)
// and sent in the same block's EndBlock. Between the two the block's
// transactions run, and one of them can be the removed miner registering
// a new consensus key. The removal must still name the key CometBFT
// holds, the one the miner had when it was removed: a power-0 update for
// the new key, which CometBFT has never seen, is refused, and every node
// halts at that block for good.
//
// A validator can arrange this by itself: it proposes the block that
// carries the evidence of its own double-sign (or the block in which its
// own missed signatures cross the liveness threshold, which costs it
// nothing) and puts its key registration in that block.

type removalScene struct {
	k        pow.Keeper
	ctx      sdk.Context
	srv      pow.MsgServer
	am       pow.AppModule
	set      *cmttypes.ValidatorSet
	honest   []sdk.AccAddress
	attacker sdk.AccAddress
	old, new consensusKey
}

func newRemovalScene(t *testing.T, chainID string) *removalScene {
	t.Helper()
	k, ctx, _ := setupKeeper(t)
	ctx = ctx.WithChainID(chainID).WithBlockHeight(400_000).WithBlockTime(time.Now())
	k.SetEpochLength(ctx, 1440)
	s := &removalScene{k: k, ctx: ctx, srv: pow.NewMsgServerImpl(k),
		am:       pow.NewAppModule(codec.NewProtoCodec(codectypes.NewInterfaceRegistry()), k),
		honest:   []sdk.AccAddress{sdk.AccAddress("removal_honest_one__"), sdk.AccAddress("removal_honest_two__")},
		attacker: sdk.AccAddress("removal_attacker____"), old: newConsensusKey(t), new: newConsensusKey(t)}
	var vals []*cmttypes.Validator
	for _, m := range s.honest {
		key := newConsensusKey(t)
		require.NoError(t, register(s.srv, ctx, m, key))
		k.SetActiveValidator(ctx, m)
		k.SetValidatorPowerForTest(ctx, m, 45_000_000)
		vals = append(vals, cmttypes.NewValidator(cometed25519.PubKey(key.pub), 45_000_000))
	}
	require.NoError(t, register(s.srv, ctx, s.attacker, s.old))
	k.SetActiveValidator(ctx, s.attacker)
	k.SetValidatorPowerForTest(ctx, s.attacker, 10_000_000)
	vals = append(vals, cmttypes.NewValidator(cometed25519.PubKey(s.old.pub), 10_000_000))
	s.set = cmttypes.NewValidatorSet(vals)
	// A first block, so that with the guard on its record is started.
	require.NoError(t, s.block(t, nil, nil))
	return s
}

// block is one block: BeginBlock with info, the transactions (txs), then
// EndBlock, whose updates go to CometBFT's set. An error is CometBFT
// refusing them.
func (s *removalScene) block(t *testing.T, info comet.BlockInfo, txs func(sdk.Context)) error {
	t.Helper()
	if info == nil {
		info = testutil.FakeBlockInfo{Evidence: testutil.FakeEvidenceList{}, LastCommit: testutil.FakeCommitInfo{VoteList: testutil.FakeVoteInfos{}}}
	}
	ctx := s.ctx.WithCometInfo(info)
	require.NoError(t, s.am.BeginBlock(ctx))
	if txs != nil {
		txs(ctx)
	}
	updates, err := s.am.EndBlock(ctx)
	require.NoError(t, err)
	s.ctx = s.ctx.WithBlockHeight(s.ctx.BlockHeight() + 1)
	return applyToComet(t, s.set, updates)
}

func (s *removalScene) holds(key consensusKey) bool {
	return s.set.HasAddress(cometed25519.PubKey(key.pub).Address())
}

// Evidence lands and, in the same block, the double-signer registers a
// new key.
func TestRemoval_EvidenceThenANewKeyInTheSameBlock(t *testing.T) {
	for _, chainID := range []string{"aether-1", "aether-rc-removal"} {
		t.Run(chainID, func(t *testing.T) {
			s := newRemovalScene(t, chainID)
			ev := testutil.FakeEvidence{MisbehaviorType: comet.MisbehaviorType(1),
				OffendingValidator: testutil.FakeValidator{Addr: cometed25519.PubKey(s.old.pub).Address(), Pow: 10_000_000},
				AtHeight:           s.ctx.BlockHeight() - 3, AtTime: time.Now(), VotingPowerTotal: 100_000_000}
			err := s.block(t, testutil.FakeBlockInfo{Evidence: testutil.FakeEvidenceList{ev}, LastCommit: testutil.FakeCommitInfo{VoteList: testutil.FakeVoteInfos{}}},
				func(ctx sdk.Context) {
					// Whatever the handler answers, the block must commit.
					_ = register(s.srv, ctx, s.attacker, s.new)
				})
			require.NoError(t, err, "CometBFT refuses this block's validator updates: every node halts here")
			require.True(t, s.k.IsBanned(s.ctx, s.attacker))
			require.False(t, s.holds(s.old), "the double-signer's key has left CometBFT's set")
			require.False(t, s.holds(s.new))
			require.Equal(t, 2, s.set.Size())
			for i := 0; i < 3; i++ {
				require.NoError(t, s.block(t, nil, nil), "and later blocks commit")
			}
		})
	}
}

// The same with a downtime removal, which costs the validator nothing:
// its own missed signatures cross the liveness threshold in a block that
// also carries its key registration.
func TestRemoval_DowntimeThenANewKeyInTheSameBlock(t *testing.T) {
	for _, chainID := range []string{"aether-1", "aether-rc-removal"} {
		t.Run(chainID, func(t *testing.T) {
			s := newRemovalScene(t, chainID)
			absent := testutil.FakeBlockInfo{Evidence: testutil.FakeEvidenceList{}, LastCommit: testutil.FakeCommitInfo{VoteList: testutil.FakeVoteInfos{
				testutil.FakeVoteInfo{Voter: testutil.FakeValidator{Addr: cometed25519.PubKey(s.old.pub).Address(), Pow: 10_000_000}, Flag: 1},
			}}}
			removed := false
			for i := 0; i < 3_000 && !removed; i++ {
				err := s.block(t, absent, func(ctx sdk.Context) {
					if !s.k.IsActiveValidator(ctx, s.attacker) {
						// This block's BeginBlock removed it for downtime.
						removed = true
						_ = register(s.srv, ctx, s.attacker, s.new)
					}
				})
				require.NoError(t, err, "CometBFT refuses this block's validator updates: every node halts here (block %d of the outage)", i)
			}
			require.True(t, removed, "the liveness rule removed it")
			require.False(t, s.holds(s.old), "the removed validator's key has left CometBFT's set")
			require.False(t, s.holds(s.new))
			require.Equal(t, 2, s.set.Size())
			for i := 0; i < 3; i++ {
				require.NoError(t, s.block(t, nil, nil), "and later blocks commit")
			}
		})
	}
}

// An ordinary registration, with no removal pending, is charged exactly
// what it was before the check existed: nothing for the check. gas_used
// is in every block's results hash, so one unit of difference would
// split nodes with the fix from nodes without it.
func TestRemoval_TheCheckChargesAnOrdinaryRegistrationNothing(t *testing.T) {
	for _, chainID := range []string{"aether-1", "aether-rc-removal", ""} {
		s := newRemovalScene(t, chainID)
		ctx := s.ctx.WithGasMeter(storetypes.NewGasMeter(10_000_000)).WithKVGasConfig(storetypes.KVGasConfig())
		s.k.KeepRemovalOnOldKeyForTest(ctx, s.attacker, s.new.pub)
		require.Zero(t, ctx.GasMeter().GasConsumed(), chainID)
		s.k.KeepRemovalOnOldKeyForTest(ctx, sdk.AccAddress("removal_never_seen__"), s.new.pub)
		require.Zero(t, ctx.GasMeter().GasConsumed(), chainID)
		// The meter does charge a lookup made the ordinary way.
		ctx.KVStore(s.k.StoreKeyForTest()).Has([]byte("pending_removal/x"))
		require.NotZero(t, ctx.GasMeter().GasConsumed(), chainID)
	}
}
