package governance_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/governance"
)

// The spread lock (docs/SOLO-LAUNCH.md): on a fresh chain a treasury
// spend waits until at least four validators are active and none holds
// over a third of the power. The testnet is never locked.

func TestSpreadLock_WhenItHolds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		chainID string
		powers  []int64
		locked  bool
	}{
		{"fresh chain, the founder alone", gates.MainnetChainID, []int64{1_000_000}, true},
		{"fresh chain, three equal seats", gates.MainnetChainID, []int64{1, 1, 1}, true},
		{"fresh chain, four seats, one over a third", gates.MainnetChainID, []int64{40, 20, 20, 20}, true},
		{"fresh chain, four equal seats", gates.MainnetChainID, []int64{25, 25, 25, 25}, false},
		{"fresh chain, five seats, the largest at exactly a third", gates.RehearsalPrefix + "solo", []int64{30, 20, 20, 10, 10}, false},
		{"rehearsal chain, the founder alone", gates.RehearsalPrefix + "solo", []int64{1_000_000}, true},
		{"testnet, one validator", "aether-testnet-1", []int64{1_000_000}, false},
		{"testnet, none", "aether-testnet-1", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k, ctx, _, mockPow, _ := setupKeeperWithTreasury(t)
			ctx = ctx.WithChainID(tc.chainID).WithBlockHeight(1)
			var vals []govValidator
			for i, a := range govAddrs("spread", len(tc.powers)) {
				vals = append(vals, govValidator{a, tc.powers[i], "1"})
			}
			seatValidators(mockPow, vals)
			locked, why := k.SpreadLocked(ctx)
			require.Equal(t, tc.locked, locked, why)
		})
	}
}

func TestSpreadLock_TreasurySpendRefusedWhenProposed(t *testing.T) {
	k, ctx, _, mockPow, _ := setupKeeperWithTreasury(t)
	ctx = ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(1)
	founder := govAddrs("founder", 1)[0]
	seatValidators(mockPow, []govValidator{{founder, 1_000_000, "1"}})

	_, err := governance.NewMsgServerImpl(k).SubmitProposal(ctx, &governance.MsgSubmitProposal{
		Proposer: founder.String(), Recipient: founder.String(), Amount: "1000000", Deposit: "0",
	})
	require.ErrorIs(t, err, governance.ErrSpreadLocked)
	require.ErrorContains(t, err, "1 active validators, 4 needed")
}

// A spend proposed once the set is spread, whose set narrows again before
// it passes, fails to execute and the treasury pays nothing.
func TestSpreadLock_CheckedAgainWhenItPasses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		spread bool
		want   governance.ProposalStatus
	}{
		{"still spread: paid", true, governance.ProposalStatus_PROPOSAL_STATUS_PASSED},
		{"no longer spread: not paid", false, governance.ProposalStatus_PROPOSAL_STATUS_EXECUTION_FAILED},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k, ctx, _, mockPow, treasury := setupKeeperWithTreasury(t)
			ctx = ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(1)
			vals := govAddrs("spreadvote", 4)
			seatValidators(mockPow, []govValidator{{vals[0], 25, "1"}, {vals[1], 25, "1"}, {vals[2], 25, "1"}, {vals[3], 25, "1"}})
			p := spendProposal(t, k, ctx)
			for _, v := range vals {
				castVote(t, k, ctx, v, governance.VoteOption_VOTE_OPTION_YES)
			}
			if !tc.spread {
				delete(mockPow.ActiveValidators, vals[3].String())
			}
			require.Equal(t, tc.want, resolveStatus(t, k, ctx, p, 3))
			if tc.spread {
				require.Len(t, treasury.SpendCalls, 1)
			} else {
				require.Empty(t, treasury.SpendCalls, "the treasury must not pay")
			}
		})
	}
}
