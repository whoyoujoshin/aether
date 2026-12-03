package governance

import (
	"fmt"

	sdkerrors "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

// The spread lock (docs/SOLO-LAUNCH.md). A fresh chain may start with
// one validator, its founder's, and fill its seats as miners join. While
// it does, governance is whoever holds the seats, so on a fresh chain
// (aether-1, aether-rc-*) two kinds of proposal wait until the set is
// spread out:
//
//   - a treasury spend, of any denom;
//   - a change to x/inflowcap's params, which is what lists a token
//     another chain may send in (genesis lists none, so IBC inflow stays
//     closed).
//
// The set is spread when at least SpreadMinValidators validators are
// active and none holds more than 1/SpreadMaxShareDenom of the total
// voting power. Both are checked when such a proposal is submitted and
// again when it passes, since the set can change during the vote.
//
// The lock is in the code, not in a param, so no proposal can lift it.
// A validator that ran a build without it would compute a different
// state from every other node's, and any full node would see that. It
// counts seats; it can't see who controls them, so one person mining
// into four accounts would lift it. It is a public, checkable
// commitment by the founder, not a proof of independence.
//
// The testnet is never locked: its history replays unchanged.
const (
	SpreadMinValidators = 4
	SpreadMaxShareDenom = 3
)

// inflowCapUpdateParams is x/inflowcap's MsgUpdateParams, named by type
// URL so governance needn't import x/inflowcap.
const inflowCapUpdateParams = "/aether.inflowcap.v1.MsgUpdateParams"

// SpreadLocked reports whether the spread lock holds in ctx's block,
// and if it does, why.
func (k Keeper) SpreadLocked(ctx sdk.Context) (bool, string) {
	if !gates.Fresh(ctx.ChainID()) {
		return false, ""
	}
	active := k.powKeeper.IterateActiveValidators(ctx)
	if len(active) < SpreadMinValidators {
		return true, fmt.Sprintf("%d active validators, %d needed", len(active), SpreadMinValidators)
	}
	var total, top int64
	for _, addr := range active {
		p := k.powKeeper.GetValidatorVotingPower(ctx, addr)
		total += p
		if p > top {
			top = p
		}
	}
	if total <= 0 || top*SpreadMaxShareDenom > total {
		return true, fmt.Sprintf("one validator holds %d of %d voting power, over 1/%d", top, total, SpreadMaxShareDenom)
	}
	return false, ""
}

// checkSpread refuses with ErrSpreadLocked, naming what is locked, while
// the spread lock holds.
func (k Keeper) checkSpread(ctx sdk.Context, what string) error {
	if locked, why := k.SpreadLocked(ctx); locked {
		return sdkerrors.Wrapf(ErrSpreadLocked, "%s waits until the validator set is spread out: %s", what, why)
	}
	return nil
}

// nestedMsgs is a message that carries others, as authz's MsgExec does.
// Governance may sign a MsgExec for itself (no grant is needed when the
// inner messages' signer is the grantee), so the lock looks inside it.
type nestedMsgs interface {
	GetMessages() ([]sdk.Msg, error)
}

// spreadLockedMsg reports whether a param-change proposal's message is,
// or carries, one the spread lock holds back. A carrier whose messages
// can't be read is held back too.
func spreadLockedMsg(msg sdk.Msg) bool {
	if sdk.MsgTypeURL(msg) == inflowCapUpdateParams {
		return true
	}
	n, ok := msg.(nestedMsgs)
	if !ok {
		return false
	}
	inner, err := n.GetMessages()
	if err != nil {
		return true
	}
	for _, m := range inner {
		if spreadLockedMsg(m) {
			return true
		}
	}
	return false
}
