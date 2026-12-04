package app

import (
	"strings"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	"cosmossdk.io/x/feegrant"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/accountauth"
	"github.com/whoyoujoshin/aether/x/escrow"
	"github.com/whoyoujoshin/aether/x/governance"
	"github.com/whoyoujoshin/aether/x/inflowcap"
	"github.com/whoyoujoshin/aether/x/pow"
)

// Gitty's review of the spread lock (2026-12-03) found two routes past
// it: a proposal could hand governance's authority to a key (an authz
// grant, or an authenticator on governance's own account), and the key
// could then list an inflow path without a vote. Now the inflow-cap
// handler checks the lock itself, whatever route reaches it, and on a
// fresh chain no proposal may hand governance's authority to anyone.

func spreadRouteFixture(t *testing.T) (*ligaseFixture, sdk.AccAddress, *inflowcap.MsgUpdateParams) {
	t.Helper()
	f := newLigaseFixtureOn(t, 0, gates.RehearsalPrefix+"test-a")
	gov := authtypes.NewModuleAddress(governance.ModuleName)
	update := &inflowcap.MsgUpdateParams{
		Authority: gov.String(),
		Params:    inflowcap.Params{Entries: []inflowcap.Entry{{ChannelId: f.path.EndpointA.ChannelID, Denom: "uaeth", Cap: sdkmath.NewInt(1000)}}},
	}
	return f, gov, update
}

func proposeParamChange(t *testing.T, f *ligaseFixture, msg sdk.Msg) error {
	t.Helper()
	anyMsg, err := codectypes.NewAnyWithValue(msg)
	require.NoError(t, err)
	_, err = governance.NewMsgServerImpl(f.appA.GovernanceKeeper).SubmitParamChangeProposal(f.a.GetContext(), &governance.MsgSubmitParamChangeProposal{
		Proposer: f.a.SenderAccount.GetAddress().String(), Deposit: "25000000", ExecuteMsg: anyMsg,
	})
	return err
}

func runMsg(t *testing.T, app *App, ctx sdk.Context, msg sdk.Msg) error {
	t.Helper()
	h := app.MsgServiceRouter().Handler(msg)
	require.NotNil(t, h, sdk.MsgTypeURL(msg))
	_, err := h(ctx, msg)
	return err
}

// Route 1: an authz grant of governance's authority.
func TestSpreadLock_AuthzGrantRoute(t *testing.T) {
	f, gov, update := spreadRouteFixture(t)
	grantee := sdk.AccAddress("spread_grantee______")
	exp := f.a.GetContext().BlockTime().Add(time.Hour)

	// A proposal to grant it is refused, locked or not.
	grant, err := authz.NewMsgGrant(gov, grantee, authz.NewGenericAuthorization(sdk.MsgTypeURL(update)), &exp)
	require.NoError(t, err)
	require.ErrorIs(t, proposeParamChange(t, f, grant), governance.ErrDelegatesAuthority)
	allowance, err := feegrant.NewMsgGrantAllowance(&feegrant.BasicAllowance{}, gov, grantee)
	require.NoError(t, err)
	require.ErrorIs(t, proposeParamChange(t, f, allowance), governance.ErrDelegatesAuthority)
	// Also when wrapped in a MsgExec governance signs for itself.
	wrapped := authz.NewMsgExec(gov, []sdk.Msg{grant})
	require.ErrorIs(t, proposeParamChange(t, f, &wrapped), governance.ErrDelegatesAuthority)

	// Had a grant existed anyway, the grantee's MsgExec is refused by the
	// inflow-cap handler while the lock holds.
	ctx := f.a.GetContext()
	require.NoError(t, f.appA.AuthzKeeper.SaveGrant(ctx, grantee, gov, authz.NewGenericAuthorization(sdk.MsgTypeURL(update)), &exp))
	exec := authz.NewMsgExec(grantee, []sdk.Msg{update})
	require.ErrorIs(t, runMsg(t, f.appA, ctx, &exec), governance.ErrSpreadLocked)
	require.Empty(t, f.appA.InflowCapKeeper.GetParams(ctx).Entries, "nothing listed")

	spreadTheSet(t, f.appA, ctx)
	require.ErrorIs(t, proposeParamChange(t, f, grant), governance.ErrDelegatesAuthority, "refused after the lock lifts too")
}

// Route 2: a key put on governance's own account through x/accountauth.
func TestSpreadLock_AccountAuthRoute(t *testing.T) {
	f, gov, update := spreadRouteFixture(t)
	guardian := sdk.AccAddress("spread_guardian_____")
	reg := &accountauth.MsgRegisterAuthenticator{Account: gov.String(), Authenticator: &accountauth.Authenticator{
		Kind: &accountauth.Authenticator_SessionKey{SessionKey: &accountauth.SessionKey{
			Pubkey: make([]byte, 1312), ExpiresAtUnix: f.a.GetContext().BlockTime().Add(time.Hour).Unix(),
			AllowedMsgTypes: []string{sdk.MsgTypeURL(update)}, SpendLimitUaeth: "0"}}}}
	require.ErrorIs(t, proposeParamChange(t, f, reg), governance.ErrDelegatesAuthority)
	recovery := &accountauth.MsgSetRecovery{Account: gov.String(), GuardianPubkeys: [][]byte{make([]byte, 1312)}, Threshold: 1}
	require.ErrorIs(t, proposeParamChange(t, f, recovery), governance.ErrDelegatesAuthority)

	// Inside MsgExecAuthenticated (now readable through GetMessages), inside
	// a MsgExec governance signs: still found.
	inner, err := codectypes.NewAnyWithValue(reg)
	require.NoError(t, err)
	authed := &accountauth.MsgExecAuthenticated{Signer: guardian.String(), Account: guardian.String(), Msgs: []*codectypes.Any{inner}}
	wrapped := authz.NewMsgExec(gov, []sdk.Msg{authed})
	require.ErrorIs(t, proposeParamChange(t, f, &wrapped), governance.ErrDelegatesAuthority)

	// And an inflow-cap change carried by MsgExecAuthenticated is seen too.
	up, err := codectypes.NewAnyWithValue(update)
	require.NoError(t, err)
	carried := authz.NewMsgExec(gov, []sdk.Msg{&accountauth.MsgExecAuthenticated{Signer: guardian.String(), Account: guardian.String(), Msgs: []*codectypes.Any{up}}})
	require.ErrorIs(t, proposeParamChange(t, f, &carried), governance.ErrSpreadLocked)
}

// The inflow-cap handler checks the lock on its own, so even a message
// that reaches it with governance's authority some other way is refused
// while the set isn't spread, and accepted once it is.
func TestSpreadLock_InflowCapHandlerChecksItself(t *testing.T) {
	f, _, update := spreadRouteFixture(t)
	ctx := f.a.GetContext()
	require.ErrorIs(t, runMsg(t, f.appA, ctx, update), governance.ErrSpreadLocked)
	spreadTheSet(t, f.appA, ctx)
	require.NoError(t, runMsg(t, f.appA, ctx, update))
	require.Equal(t, update.Params.Entries, f.appA.InflowCapKeeper.GetParams(ctx).Entries)
}

// Gitty's re-review (2026-12-03): bech32 also accepts an address written
// all in upper case, which decodes to the same account, so a granter or
// account compared as a string got past the delegation check. Every form
// is refused now, at the top level and nested, locked or not.
func TestSpreadLock_UpperCaseGovernanceAddress(t *testing.T) {
	f, gov, update := spreadRouteFixture(t)
	upper := strings.ToUpper(gov.String())
	grantee := sdk.AccAddress("spread_grantee______")
	exp := f.a.GetContext().BlockTime().Add(time.Hour)

	grant, err := authz.NewMsgGrant(gov, grantee, authz.NewGenericAuthorization(sdk.MsgTypeURL(update)), &exp)
	require.NoError(t, err)
	grant.Granter = upper
	allowance, err := feegrant.NewMsgGrantAllowance(&feegrant.BasicAllowance{}, gov, grantee)
	require.NoError(t, err)
	allowance.Granter = upper
	reg := &accountauth.MsgRegisterAuthenticator{Account: upper, Authenticator: &accountauth.Authenticator{
		Kind: &accountauth.Authenticator_SessionKey{SessionKey: &accountauth.SessionKey{
			Pubkey: make([]byte, 1312), ExpiresAtUnix: exp.Unix(),
			AllowedMsgTypes: []string{sdk.MsgTypeURL(update)}, SpendLimitUaeth: "0"}}}}

	check := func(t *testing.T) {
		for _, m := range []sdk.Msg{grant, allowance, reg} {
			require.ErrorIs(t, proposeParamChange(t, f, m), governance.ErrDelegatesAuthority, sdk.MsgTypeURL(m))
			wrapped := authz.NewMsgExec(gov, []sdk.Msg{m})
			require.ErrorIs(t, proposeParamChange(t, f, &wrapped), governance.ErrDelegatesAuthority, "nested "+sdk.MsgTypeURL(m))
		}
	}
	t.Run("locked", check)
	spreadTheSet(t, f.appA, f.a.GetContext())
	t.Run("after the lock lifts", check)
}

// Joshua's call on Gitty's review (2026-12-03): while the lock holds, a
// proposal may not send from governance's own account (it holds other
// proposals' pending deposits) or carry any IBC message (client recovery,
// IBC params), so a client behind a channel listed later can't be
// swapped by the founder alone. Once the set is spread they pass.
func TestSpreadLock_GovernanceSendsAndIBC(t *testing.T) {
	f, gov, _ := spreadRouteFixture(t)
	someone := sdk.AccAddress("spread_recipient____")
	coins := sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))
	send := banktypes.NewMsgSend(gov, someone, coins)
	upperSend := banktypes.NewMsgSend(gov, someone, coins)
	upperSend.FromAddress = strings.ToUpper(gov.String())
	multi := banktypes.NewMsgMultiSend(banktypes.NewInput(gov, coins), []banktypes.Output{banktypes.NewOutput(someone, coins)})
	clientParams := clienttypes.NewMsgUpdateParams(gov.String(), clienttypes.DefaultParams())
	recover := clienttypes.NewMsgRecoverClient(gov.String(), "07-tendermint-0", "07-tendermint-1")
	transferParams := transfertypes.NewMsgUpdateParams(gov.String(), transfertypes.DefaultParams())

	held := []sdk.Msg{send, upperSend, multi, clientParams, recover, transferParams}
	for _, m := range held {
		require.ErrorIs(t, proposeParamChange(t, f, m), governance.ErrSpreadLocked, sdk.MsgTypeURL(m))
		wrapped := authz.NewMsgExec(gov, []sdk.Msg{m})
		require.ErrorIs(t, proposeParamChange(t, f, &wrapped), governance.ErrSpreadLocked, "nested "+sdk.MsgTypeURL(m))
	}

	spreadTheSet(t, f.appA, f.a.GetContext())
	for _, m := range []sdk.Msg{send, clientParams, transferParams} {
		require.NoError(t, proposeParamChange(t, f, m), sdk.MsgTypeURL(m))
	}
}

// Gitty's review of #248 (2026-12-04): an escrow paid from governance's
// account got past the list of held message types, and a pow top-K below
// four would keep the lock from ever lifting. Now, while the lock holds,
// no param change passes at all, and no proposal may ever set top-K
// below SpreadMinValidators.
func TestSpreadLock_EveryParamChangeWhileLocked(t *testing.T) {
	f, gov, _ := spreadRouteFixture(t)
	ctx := f.a.GetContext()
	pk := f.appA.PowKeeper
	powParams := func(topK int64) *pow.MsgUpdateParams {
		return &pow.MsgUpdateParams{
			Authority: gov.String(), EpochLength: pk.GetEpochLength(ctx), TopKSize: topK,
			BondCooldown: pk.GetBondCooldown(ctx), RecencyWindowK: pk.GetRecencyWindowK(ctx),
			BeaconRoundsPerBlock: 1,
		}
	}
	coins := sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1000))
	payee := sdk.AccAddress("spread_escrow_payee_")
	escrowFromGov := &escrow.MsgCreateEscrow{Payer: gov.String(), Payee: payee.String(), Amount: coins, Terms: "t", ExpiresAt: ctx.BlockTime().Add(time.Hour).Unix(), OnExpiry: escrow.ON_EXPIRY_RELEASE}
	upperEscrow := *escrowFromGov
	upperEscrow.Payer = strings.ToUpper(gov.String())

	locked := []sdk.Msg{escrowFromGov, &upperEscrow, powParams(21)}
	for _, m := range locked {
		require.ErrorIs(t, proposeParamChange(t, f, m), governance.ErrSpreadLocked, sdk.MsgTypeURL(m))
		wrapped := authz.NewMsgExec(gov, []sdk.Msg{m})
		require.ErrorIs(t, proposeParamChange(t, f, &wrapped), governance.ErrSpreadLocked, "nested "+sdk.MsgTypeURL(m))
	}

	lowTopK := func(t *testing.T) {
		err := proposeParamChange(t, f, powParams(governance.SpreadMinValidators-1))
		require.ErrorIs(t, err, governance.ErrSpreadLocked)
		require.ErrorContains(t, err, "ever spreading out")
		wrapped := authz.NewMsgExec(gov, []sdk.Msg{powParams(1)})
		require.ErrorIs(t, proposeParamChange(t, f, &wrapped), governance.ErrSpreadLocked)
	}
	t.Run("top-K below four, locked", lowTopK)

	spreadTheSet(t, f.appA, f.a.GetContext())
	for _, m := range []sdk.Msg{escrowFromGov, powParams(21), powParams(governance.SpreadMinValidators)} {
		require.NoError(t, proposeParamChange(t, f, m), sdk.MsgTypeURL(m))
	}
	t.Run("top-K below four, after the lock lifts", lowTopK)
}
