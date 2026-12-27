package app

import (
	"testing"
	"time"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/whoyoujoshin/aether/x/governance"
	"github.com/whoyoujoshin/aether/x/pow"
)

// A param-change proposal sets x/pow's beacon_rounds_per_block to 2^50.
// x/pow's EndBlock runs that many SHA-256 rounds in every block
// (AdvanceBeacon), so the block after it passes would never finish on any
// node, and no later proposal could undo it. The same message takes a
// bond_cooldown of 2^63-1, which overflows every escrow's unlock height.
// x/pow must refuse values like these, so the proposal can't be
// submitted, or fails when it runs.
func TestGOV2_PowParamsHaveNoUpperBounds(t *testing.T) {
	w := newMoneyWorld(t)
	router := w.app.MsgServiceRouter()
	run := func(ctx sdk.Context, msg sdk.Msg) error {
		_, err := router.Handler(msg)(ctx, msg)
		return err
	}
	gov := authtypes.NewModuleAddress(governance.ModuleName).String()

	for name, change := range map[string]func(m *pow.MsgUpdateParams){
		"beacon_rounds_per_block 2^50": func(m *pow.MsgUpdateParams) { m.BeaconRoundsPerBlock = 1 << 50 },
		"bond_cooldown 2^63-1":         func(m *pow.MsgUpdateParams) { m.BondCooldown = 1<<63 - 1 },
	} {
		t.Run(name, func(t *testing.T) {
			ctx, _ := w.base.CacheContext()
			// A month on: the four validators are through the tenure ramp.
			ctx = ctx.WithBlockHeight(ctx.BlockHeight() + 1).WithBlockTime(ctx.BlockTime().Add(31 * 24 * time.Hour))
			k := w.app.PowKeeper
			before := [2]int64{k.GetBeaconRoundsPerBlock(ctx), k.GetBondCooldown(ctx)}
			msg := &pow.MsgUpdateParams{
				Authority: gov, EpochLength: k.GetEpochLength(ctx), TopKSize: k.GetTopKSize(ctx),
				BondCooldown: before[1], RecencyWindowK: k.GetRecencyWindowK(ctx), BeaconRoundsPerBlock: before[0],
			}
			change(msg)
			packed, err := codectypes.NewAnyWithValue(msg)
			if err != nil {
				t.Fatal(err)
			}
			if err := run(ctx, &governance.MsgSubmitParamChangeProposal{Proposer: w.people[0].String(), Deposit: "25000000", ExecuteMsg: packed}); err != nil {
				return // refused at submission: fine
			}
			for _, p := range w.people {
				if err := run(ctx, &governance.MsgVote{ProposalId: 1, Voter: p.String(), Option: governance.VoteOption_VOTE_OPTION_YES}); err != nil {
					t.Fatal(err)
				}
			}
			// The voting period ends. Only x/governance's EndBlock runs
			// here: the whole EndBlocker would include x/pow's, which is
			// what never returns.
			ctx = ctx.WithBlockHeight(ctx.BlockHeight() + 1).WithBlockTime(ctx.BlockTime().Add(8 * 24 * time.Hour))
			w.app.GovernanceKeeper.ProcessProposalLifecycle(ctx)
			p, _ := w.app.GovernanceKeeper.GetProposal(ctx, 1)
			after := [2]int64{k.GetBeaconRoundsPerBlock(ctx), k.GetBondCooldown(ctx)}
			if after != before {
				t.Fatalf("proposal %s: x/pow took beacon_rounds_per_block %d -> %d, bond_cooldown %d -> %d", p.Status, before[0], after[0], before[1], after[1])
			}
		})
	}
}
