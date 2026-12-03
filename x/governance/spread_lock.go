package governance

import (
	"fmt"
	"strings"

	sdkerrors "cosmossdk.io/errors"
	"cosmossdk.io/x/feegrant"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"

	"github.com/whoyoujoshin/aether/gates"
)

// The spread lock (docs/SOLO-LAUNCH.md). A fresh chain may start with
// one validator, its founder's, and fill its seats as miners join. While
// it does, governance is whoever holds the seats, so on a fresh chain
// (aether-1, aether-rc-*) these proposals wait until the set is spread
// out:
//
//   - a treasury spend, of any denom;
//   - a change to x/inflowcap's params, which is what lists a token
//     another chain may send in (genesis lists none, so IBC inflow stays
//     closed);
//   - any IBC message, and a send from governance's own account
//     (spreadLockedMsg).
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
// or carries, one the spread lock holds back, and if so what it is. A
// carrier whose messages can't be read is held back too. Held back:
//
//   - a change to x/inflowcap's params (it lists inflow paths);
//   - any IBC message: client recovery, IBC software upgrades, and the
//     params of IBC clients, connections, channels, transfer and
//     interchain accounts (Joshua's call on Gitty's review, 2026-12-03:
//     these could swap the client behind a channel listed later);
//   - a send from governance's own account, which holds other
//     proposals' pending deposits (the same review).
func spreadLockedMsg(msg sdk.Msg, gov sdk.AccAddress) (string, bool) {
	url := sdk.MsgTypeURL(msg)
	switch {
	case url == inflowCapUpdateParams:
		return "a change to the inflow caps", true
	case strings.HasPrefix(url, ibcPrefix):
		return "an IBC message (" + url + ")", true
	}
	switch m := msg.(type) {
	case *banktypes.MsgSend:
		if isGov(m.FromAddress, gov) {
			return "a send from governance's own account", true
		}
	case *banktypes.MsgMultiSend:
		for _, in := range m.Inputs {
			if isGov(in.Address, gov) {
				return "a send from governance's own account", true
			}
		}
	}
	n, ok := msg.(nestedMsgs)
	if !ok {
		return "", false
	}
	inner, err := n.GetMessages()
	if err != nil {
		return "a message whose contents can't be read", true
	}
	for _, m := range inner {
		if what, locked := spreadLockedMsg(m, gov); locked {
			return what, true
		}
	}
	return "", false
}

// ibcPrefix is the type URL prefix of every ibc-go message.
const ibcPrefix = "/ibc."

// checkSpreadMsg refuses a param-change proposal's message the spread
// lock holds back, while it holds.
func (k Keeper) checkSpreadMsg(ctx sdk.Context, msg sdk.Msg) error {
	if what, locked := spreadLockedMsg(msg, authtypes.NewModuleAddress(ModuleName)); locked {
		return k.checkSpread(ctx, what)
	}
	return nil
}

// CheckSpreadInflowCap is checkSpread for x/inflowcap's own handler, so a
// list change is refused on every route that reaches it.
func (k Keeper) CheckSpreadInflowCap(ctx sdk.Context) error {
	return k.checkSpread(ctx, "a change to the inflow caps")
}

// Governance's authority can't be handed to a key on a fresh chain
// (Gitty's review of the spread lock, 2026-12-03). A proposal that
// granted governance's authority (an authz grant or fee allowance with
// governance as granter) or put a key on governance's own account (any
// x/accountauth message naming it: an authenticator, a recovery set, a
// rotation) would let that key act for governance without a vote: past
// the spread lock while it holds, and for good after it lifts. Such a
// proposal is refused when submitted and when it passes, at any depth of
// nesting. The testnet is unchanged.

// accountAuthPrefix is x/accountauth's message type URL prefix, so
// governance needn't import x/accountauth.
const accountAuthPrefix = "/aether.accountauth."

type accountMsg interface{ GetAccount() string }

// delegatesGovernance reports whether msg, or a message it carries,
// hands governance's authority to someone. A carrier whose messages
// can't be read counts as one that does.
func delegatesGovernance(msg sdk.Msg, gov sdk.AccAddress) bool {
	// authz's messages have no generated getters, so these are matched
	// by type.
	switch m := msg.(type) {
	case *authz.MsgGrant:
		if isGov(m.Granter, gov) {
			return true
		}
	case *feegrant.MsgGrantAllowance:
		if isGov(m.Granter, gov) {
			return true
		}
	}
	if strings.HasPrefix(sdk.MsgTypeURL(msg), accountAuthPrefix) {
		if a, ok := msg.(accountMsg); ok && isGov(a.GetAccount(), gov) {
			return true
		}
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
		if delegatesGovernance(m, gov) {
			return true
		}
	}
	return false
}

// checkDelegation refuses, on a fresh chain, a param-change proposal's
// message that hands governance's authority to someone.
func (k Keeper) checkDelegation(ctx sdk.Context, msg sdk.Msg) error {
	if !gates.Fresh(ctx.ChainID()) {
		return nil
	}
	if delegatesGovernance(msg, authtypes.NewModuleAddress(ModuleName)) {
		return sdkerrors.Wrapf(ErrDelegatesAuthority, "%s", sdk.MsgTypeURL(msg))
	}
	return nil
}

// isGov reports whether addr names governance's account. Bech32 also
// accepts an address written all in upper case, and the SDK decodes it to
// the same account, so this compares decoded bytes, never the string
// (Gitty's re-review, 2026-12-03: an upper-case granter passed a string
// compare). An address that doesn't decode names no account here; its
// own handler refuses it.
func isGov(addr string, gov sdk.AccAddress) bool {
	a, err := sdk.AccAddressFromBech32(addr)
	return err == nil && a.Equals(gov)
}
