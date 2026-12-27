package app_test

import (
	"strings"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x/governance"
)

// A node keeps proposals with no real deposit out of its mempool (each
// would be read by every later block for good), and keeps admitting ones
// with a real deposit. Only CheckTx changes: a block carrying such a
// proposal executes exactly as before.
func TestProposalFloor_MempoolRefusesFreeProposals(t *testing.T) {
	c := newPricedChain(t, "0.0001uaeth", "proposer", "grantee")
	c.fund("proposer")
	c.fund("grantee")
	proposer, grantee := c.addr("proposer"), c.addr("grantee")
	spend := func(deposit, amount string) *governance.MsgSubmitProposal {
		return &governance.MsgSubmitProposal{Proposer: proposer.String(), Recipient: proposer.String(), Amount: amount, Deposit: deposit}
	}
	const fee = 400 // 400,000 gas at 0.0001uaeth, rounded up
	refused := func(msg sdk.Msg, key string, want string) *abci.ResponseCheckTx {
		t.Helper()
		res := checkTx(t, c, c.signWithFee(key, msg, fee))
		require.NotZero(t, res.Code, "refused into the mempool")
		require.Contains(t, res.Log, want)
		return res
	}

	// MinDeposit is 25 AETH by default, so the floor is 5 AETH.
	refused(spend("0", "1"), "proposer", "at least 5000000uaeth")
	refused(spend("4999999", "1"), "proposer", "at least 5000000uaeth")
	refused(spend("0x500000", "1"), "proposer", "decimal number")
	refused(spend("1_000_000_000", "1"), "proposer", "decimal number")
	refused(spend("5000000", "1"+strings.Repeat("0", 300)), "proposer", "at most 256")

	// Nested in an authz MsgExec: still a new proposal.
	exec := authz.NewMsgExec(grantee, []sdk.Msg{spend("0", "1")})
	refused(&exec, "grantee", "at least 5000000uaeth")

	// A param change with no deposit.
	inner, err := codectypes.NewAnyWithValue(&governance.MsgDeposit{Depositor: proposer.String(), ProposalId: 1, Amount: "1"})
	require.NoError(t, err)
	refused(&governance.MsgSubmitParamChangeProposal{Proposer: proposer.String(), Deposit: "0", ExecuteMsg: inner}, "proposer", "at least 5000000uaeth")

	// A real deposit is admitted.
	ok := c.signWithFee("proposer", spend("5000000", "1"), fee)
	require.Zero(t, checkTx(t, c, ok).Code)

	// Block execution is untouched: the free proposal, put in a block
	// directly, runs the handler as before (on this fresh chain the
	// spread lock refuses it; the floor plays no part).
	free := c.signWithFee("proposer", spend("0", "1"), fee)
	res := c.block(free)
	require.Len(t, res, 1)
	require.NotContains(t, res[0].Log, "fifth of the minimum deposit")
	require.Contains(t, res[0].Log, "spread")
}
