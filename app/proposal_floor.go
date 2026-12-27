package app

import (
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"

	"github.com/whoyoujoshin/aether/x/accountauth"
	"github.com/whoyoujoshin/aether/x/governance"
)

// Mempool limits on new governance proposals.
//
// x/governance accepts a proposal with no deposit, keeps every proposal
// it is given for good, and reads all of them at the end of every block,
// so a flood of free proposals would slow every later block on every
// node. A node refuses such a proposal into its mempool: its first
// deposit must be at least MinDeposit / proposalFloorDivisor, a treasury
// spend's amount at most proposalMaxAmountLen characters, and a param
// change's message at most proposalMaxExecuteMsgBytes.
//
// This is CheckTx only (new transactions and rechecks), never a block's
// execution, so it changes no consensus rule: a node with it and one
// without agree on every block. It keeps such proposals out of the
// blocks this node proposes, not out of blocks other proposers build. The
// consensus rule comes later, behind an activation height.
const (
	proposalFloorDivisor       = 5
	proposalMaxAmountLen       = 256
	proposalMaxExecuteMsgBytes = 64 << 10
	proposalWalkDepth          = 6
)

// checkProposalFloor refuses, in CheckTx, a transaction submitting a
// governance proposal below the limits above, at the top level or nested
// in an authz MsgExec or an x/accountauth MsgExecAuthenticated.
func (app *App) checkProposalFloor(ctx sdk.Context, tx sdk.Tx) error {
	if !ctx.IsCheckTx() && !ctx.IsReCheckTx() {
		return nil
	}
	floor := math.NewInt(app.GovernanceKeeper.GetMinDeposit(ctx) / proposalFloorDivisor)
	for _, m := range tx.GetMsgs() {
		if err := app.walkProposalFloor(m, floor, 1); err != nil {
			return err
		}
	}
	return nil
}

func (app *App) walkProposalFloor(m sdk.Msg, floor math.Int, depth int) error {
	var inner []sdk.Msg
	switch msg := m.(type) {
	case *governance.MsgSubmitProposal:
		if len(msg.Amount) > proposalMaxAmountLen {
			return errorsmod.Wrapf(sdkerrors.ErrInvalidRequest, "a treasury spend's amount is %d characters, at most %d", len(msg.Amount), proposalMaxAmountLen)
		}
		return depositAtLeast(msg.Deposit, floor)
	case *governance.MsgSubmitParamChangeProposal:
		if msg.ExecuteMsg != nil && msg.ExecuteMsg.Size() > proposalMaxExecuteMsgBytes {
			return errorsmod.Wrapf(sdkerrors.ErrInvalidRequest, "a param change's message is %d bytes, at most %d", msg.ExecuteMsg.Size(), proposalMaxExecuteMsgBytes)
		}
		return depositAtLeast(msg.Deposit, floor)
	case *authz.MsgExec:
		msgs, err := msg.GetMessages()
		if err != nil {
			return nil // the authz handler refuses it
		}
		inner = msgs
	case *accountauth.MsgExecAuthenticated:
		inner = app.unpackMsgs(msg.Msgs)
	default:
		return nil
	}
	if depth > proposalWalkDepth {
		return errorsmod.Wrapf(sdkerrors.ErrInvalidRequest, "messages nested more than %d deep", proposalWalkDepth)
	}
	for _, im := range inner {
		if err := app.walkProposalFloor(im, floor, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// depositAtLeast accepts a deposit written as a plain decimal number of
// uaeth that is at least floor.
func depositAtLeast(deposit string, floor math.Int) error {
	if deposit == "" || len(deposit) > 40 {
		return errorsmod.Wrapf(sdkerrors.ErrInvalidRequest, "a proposal's deposit must be a decimal number of uaeth")
	}
	for _, c := range deposit {
		if c < '0' || c > '9' {
			return errorsmod.Wrapf(sdkerrors.ErrInvalidRequest, "a proposal's deposit must be a decimal number of uaeth, got %q", deposit)
		}
	}
	d, ok := math.NewIntFromString(deposit)
	if !ok || d.LT(floor) {
		return errorsmod.Wrapf(sdkerrors.ErrInvalidRequest, "a new proposal's deposit must be at least %suaeth (a fifth of the minimum deposit), got %suaeth", floor, deposit)
	}
	return nil
}
