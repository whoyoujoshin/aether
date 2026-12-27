package pow_test

import (
	"testing"
	"time"

	"cosmossdk.io/core/comet"
	cometed25519 "github.com/cometbft/cometbft/crypto/ed25519"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x/pow"
	"github.com/whoyoujoshin/aether/x/pow/testutil"
)

// REVIEW FINDING 2: the `wasActive` check in ProcessMisbehavior (no
// height) lets a double-signing genesis validator keep its power.
//
// On a fresh chain a genesis validator is active under the address made
// from its consensus key (BootstrapValidator). The operator's miner then
// registers that key (the takeover, docs/OPERATOR.md): from that moment
// the key -> miner index names the miner, which is NOT in the active set
// until a boundary seats it; the bootstrap address stays active
// meanwhile. Evidence against the key in that window finds the miner,
// `wasActive` is false, and no removal is scheduled: the miner is banned
// but its key keeps all of its power in CometBFT's set. At the next
// boundary the bootstrap address leaves the active set with no update
// (the heir rule), so nothing ever removes the key.
//
// a634b0b, without `wasActive`, removed the key in the evidence block
// (this test passes there). It is also a block the two binaries execute
// differently (validator updates differ): not reachable on aether-1 today
// (its one bootstrap address left the active set at 5,759), but it is on
// every later fresh chain, and for any genesis validator whose miner
// registers the key and is then outworked before it is seated.
func TestReview_EvidenceAgainstATakenOverGenesisKeyRemovesIt(t *testing.T) {
	for _, chainID := range []string{"aether-1", "aether-rc-review"} {
		t.Run(chainID, func(t *testing.T) {
			k, ctx, _ := setupKeeper(t)
			ctx = ctx.WithChainID(chainID).WithBlockHeight(100).WithBlockTime(time.Now())
			k.SetEpochLength(ctx, 1440)
			srv := pow.NewMsgServerImpl(k)
			am := pow.NewAppModule(codec.NewProtoCodec(codectypes.NewInterfaceRegistry()), k)

			// Two genesis validators, as cmd/rcgenesis makes them.
			g1, g2 := newConsensusKey(t), newConsensusKey(t)
			require.NoError(t, k.BootstrapValidator(ctx, g1.proto(t).PubKey))
			require.NoError(t, k.BootstrapValidator(ctx, g2.proto(t).PubKey))
			set := cmttypes.NewValidatorSet([]*cmttypes.Validator{
				cmttypes.NewValidator(cometed25519.PubKey(g1.pub), 1_000_000),
				cmttypes.NewValidator(cometed25519.PubKey(g2.pub), 1_000_000),
			})
			// A block, so the guard's record (where it is on) is started.
			require.NoError(t, evidenceBlock(t, am, ctx, set))

			// Operator 1's miner takes its genesis validator over.
			ctx = ctx.WithBlockHeight(101)
			miner := sdk.AccAddress("review_heir_miner____________one")
			require.NoError(t, register(srv, ctx, miner, g1))
			require.NoError(t, evidenceBlock(t, am, ctx, set))
			require.False(t, k.IsActiveValidator(ctx, miner), "the miner is seated only at a boundary")

			// Before the boundary, evidence that key g1 double-signed.
			ctx = ctx.WithBlockHeight(102)
			ev := testutil.FakeEvidence{MisbehaviorType: comet.MisbehaviorType(1),
				OffendingValidator: testutil.FakeValidator{Addr: cometed25519.PubKey(g1.pub).Address(), Pow: 1_000_000},
				AtHeight:           100, AtTime: time.Now(), VotingPowerTotal: 2_000_000}
			require.NoError(t, evidenceBlock(t, am, ctx, set, ev), "the evidence block commits")
			require.True(t, k.IsBanned(ctx, miner), "the double-signer is banned")

			// Through the next boundary and a few blocks more.
			for h := int64(103); h <= 1445; h++ {
				if h > 110 && h < 1438 {
					continue
				}
				ctx = ctx.WithBlockHeight(h)
				require.NoError(t, evidenceBlock(t, am, ctx, set), "block %d commits", h)
			}
			held := set.HasAddress(cometed25519.PubKey(g1.pub).Address())
			if chainID == "aether-1" {
				// Below the hardening height nothing changes (the fix is gated:
				// it changes a block's validator updates). aether-1 can't reach
				// this state: its one genesis address left the active set at
				// 5,759, long before the height.
				require.True(t, held, "below the height the block is executed as before")
				return
			}
			require.False(t, held,
				"a banned double-signer's key still holds power in CometBFT's set, and nothing is left that removes it")
			require.False(t, k.IsActiveValidator(ctx, sdk.AccAddress(cometed25519.PubKey(g1.pub).Address())),
				"its genesis address is no longer active either")
		})
	}
}
