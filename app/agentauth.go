package app

import (
	"math"

	errorsmod "cosmossdk.io/errors"
	"github.com/cosmos/cosmos-sdk/baseapp"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/accountauth"
	"github.com/whoyoujoshin/aether/x/agentauth"
	"github.com/whoyoujoshin/aether/x/governance"
)

// Capped send grants (docs/AGENT-SPEND-CAPS.md).
//
// A CappedSendAuthorization is an authz grant for bank MsgSend with
// optional per-payment and daily caps. An old binary cannot unpack that
// Any. If a block carried one, an old node and a new one would not
// agree, so the type is refused until every node is running a binary
// that understands it.
//
// Nothing is written to state until a grant is accepted, and no store
// is added, so the height needs no halt and no restart. Rehearsal
// chains (aether-rc-*) allow the grant from block 1. The retired
// testnet, other devnets and an empty chain ID never do.

// CappedSendAuthzHeight is the aether-1 height capped send grants are
// allowed from. It is unset on purpose: math.MaxInt64 keeps the feature
// off on mainnet until a height is chosen. Pick it only after every
// node has this binary, with an abort line before it (earlier upgrades
// used the height minus 600), and record the date, the tip and the abort
// line here the way RecipientGuardHeight does.
const CappedSendAuthzHeight int64 = math.MaxInt64

// cappedSendAuthzHeight is what the gate reads, so tests can move it
// and restore it afterwards.
var cappedSendAuthzHeight = CappedSendAuthzHeight

func cappedSendAuthzOn(ctx sdk.Context) bool {
	return gates.AfterLaunch(ctx, cappedSendAuthzHeight)
}

// newMsgRouter is the message router keepers use to run inner messages:
// rotation messages removed, and a capped send grant refused while the
// gate is off. Top-level transactions are also checked in the ante
// (checkCappedGrants), which keeps a refused grant out of the mempool.
// Paths with no ante (a proposal executing at the end of a block, an ICA
// packet, an authz MsgExec) go through this router.
func newMsgRouter(base baseapp.MessageRouter) baseapp.MessageRouter {
	return cappedGrantRouter{rotationFilteredRouter{base}}
}

type cappedGrantRouter struct {
	rotationFilteredRouter
}

func (r cappedGrantRouter) Handler(msg sdk.Msg) baseapp.MsgServiceHandler {
	h := r.rotationFilteredRouter.Handler(msg)
	if h == nil || !isCappedGrant(msg) {
		return h
	}
	return func(ctx sdk.Context, msg sdk.Msg) (*sdk.Result, error) {
		if err := refuseCappedGrant(ctx); err != nil {
			return nil, err
		}
		return h(ctx, msg)
	}
}

func (r cappedGrantRouter) HandlerByTypeURL(typeURL string) baseapp.MsgServiceHandler {
	h := r.rotationFilteredRouter.HandlerByTypeURL(typeURL)
	if h == nil || typeURL != sdk.MsgTypeURL(&authz.MsgGrant{}) {
		return h
	}
	return func(ctx sdk.Context, msg sdk.Msg) (*sdk.Result, error) {
		if isCappedGrant(msg) {
			if err := refuseCappedGrant(ctx); err != nil {
				return nil, err
			}
		}
		return h(ctx, msg)
	}
}

func isCappedGrant(msg sdk.Msg) bool {
	g, ok := msg.(*authz.MsgGrant)
	return ok && g != nil && g.Grant.Authorization != nil &&
		g.Grant.Authorization.TypeUrl == agentauth.AuthorizationURL
}

func refuseCappedGrant(ctx sdk.Context) error {
	if cappedSendAuthzOn(ctx) {
		return nil
	}
	if ctx.ChainID() == gates.MainnetChainID && cappedSendAuthzHeight != math.MaxInt64 {
		return errorsmod.Wrapf(agentauth.ErrNotActive, "capped send grants are not active until height %d", cappedSendAuthzHeight)
	}
	return errorsmod.Wrap(agentauth.ErrNotActive, "capped send grants are not active on this chain yet")
}

// checkCappedGrants refuses a CappedSendAuthorization at any nesting
// depth while the gate is off. A plain SendAuthorization is left alone,
// so grants that already exist keep working. Past maxRotationWalkDepth
// the walk stops, as the rotation check does: a grant nested deeper
// than that is still refused when a keeper dispatches it, because
// newMsgRouter sees the MsgGrant itself.
func (app *App) checkCappedGrants(ctx sdk.Context, tx sdk.Tx) error {
	if cappedSendAuthzOn(ctx) {
		return nil
	}
	for _, m := range tx.GetMsgs() {
		if err := app.walkCappedGrant(ctx, m, 0); err != nil {
			return err
		}
	}
	return nil
}

func (app *App) walkCappedGrant(ctx sdk.Context, m sdk.Msg, depth int) error {
	if isCappedGrant(m) {
		return refuseCappedGrant(ctx)
	}
	if depth >= maxRotationWalkDepth {
		return nil
	}
	var inner []sdk.Msg
	switch msg := m.(type) {
	case *authz.MsgExec:
		msgs, err := msg.GetMessages()
		if err != nil {
			return nil // the authz handler refuses it
		}
		inner = msgs
	case *accountauth.MsgExecAuthenticated:
		inner = app.unpackMsgs(msg.Msgs)
	case *governance.MsgSubmitParamChangeProposal:
		if msg.ExecuteMsg != nil {
			inner = app.unpackMsgs([]*codectypes.Any{msg.ExecuteMsg})
		}
	default:
		return nil
	}
	for _, im := range inner {
		if err := app.walkCappedGrant(ctx, im, depth+1); err != nil {
			return err
		}
	}
	return nil
}
