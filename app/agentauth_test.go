package app

import (
	"reflect"
	"testing"
	"time"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/accountauth"
	"github.com/whoyoujoshin/aether/x/agentauth"
	"github.com/whoyoujoshin/aether/x/governance"
)

func TestCappedSendAuthzOn(t *testing.T) {
	at := func(id string, h int64) sdk.Context {
		return sdk.Context{}.WithChainID(id).WithBlockHeight(h)
	}
	// The shipped height: mainnet from 331,200, a rehearsal chain from
	// block 1, and every other chain never.
	require.False(t, cappedSendAuthzOn(at(gates.MainnetChainID, 331_199)))
	require.True(t, cappedSendAuthzOn(at(gates.MainnetChainID, 331_200)))
	require.False(t, cappedSendAuthzOn(at("aether-testnet-1", 50_000_000)))
	require.False(t, cappedSendAuthzOn(at("", 1)))
	require.False(t, cappedSendAuthzOn(at("devnet", 1)))
	require.True(t, cappedSendAuthzOn(at(gates.RehearsalPrefix+"caps", 1)))

	orig := cappedSendAuthzHeight
	cappedSendAuthzHeight = 20
	t.Cleanup(func() { cappedSendAuthzHeight = orig })
	require.False(t, cappedSendAuthzOn(at(gates.MainnetChainID, 19)))
	require.True(t, cappedSendAuthzOn(at(gates.MainnetChainID, 20)))
	require.True(t, cappedSendAuthzOn(at(gates.RehearsalPrefix+"caps", 1)))
	require.False(t, cappedSendAuthzOn(at("devnet", 100)))
}

func TestCheckCappedGrants_Nested(t *testing.T) {
	a := newChainApp(t, dbm.NewMemDB(), gates.MainnetChainID)
	owner, agent := sdk.AccAddress(bytes32(1)), sdk.AccAddress(bytes32(2))
	exp := time.Now().Add(time.Hour)
	capped, err := authz.NewMsgGrant(owner, agent, &agentauth.CappedSendAuthorization{
		SpendLimit: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 5)), PerPaymentLimit: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)),
	}, &exp)
	require.NoError(t, err)
	plain, err := authz.NewMsgGrant(owner, agent, banktypes.NewSendAuthorization(sdk.NewCoins(sdk.NewInt64Coin("uaeth", 5)), nil), &exp)
	require.NoError(t, err)
	exec := func(msgs ...sdk.Msg) sdk.Msg {
		m := authz.NewMsgExec(agent, msgs)
		return &m
	}
	anys := func(msgs ...sdk.Msg) []*codectypes.Any {
		out := make([]*codectypes.Any, len(msgs))
		for i, m := range msgs {
			packed, err := codectypes.NewAnyWithValue(m)
			require.NoError(t, err)
			out[i] = packed
		}
		return out
	}

	off := a.NewUncachedContext(false, cmtproto.Header{ChainID: gates.MainnetChainID, Height: 10})
	on := off.WithBlockHeight(cappedSendAuthzHeight) // unset: still off on mainnet at any real height
	lowered := off
	orig := cappedSendAuthzHeight
	cappedSendAuthzHeight = 10
	t.Cleanup(func() { cappedSendAuthzHeight = orig })
	// Re-read after the var moves. off is height 10, so it is now on.
	// Use a lower height for the refusal.
	off = off.WithBlockHeight(9)
	rc := off.WithChainID(gates.RehearsalPrefix + "caps").WithBlockHeight(1)
	other := off.WithChainID("devnet").WithBlockHeight(1_000_000)

	for _, c := range []struct {
		name string
		msg  sdk.Msg
		fail bool
	}{
		{"plain send grant", plain, false},
		{"capped grant", capped, true},
		{"capped grant under authz", exec(capped), true},
		{"capped grant under an authenticator", &accountauth.MsgExecAuthenticated{Signer: agent.String(), Account: owner.String(), Msgs: anys(capped)}, true},
		{"capped grant in a proposal", &governance.MsgSubmitParamChangeProposal{Proposer: owner.String(), Deposit: "1", ExecuteMsg: anys(capped)[0]}, true},
		{"plain grant under authz", exec(plain), false},
	} {
		err := a.checkCappedGrants(off, msgsTx{c.msg})
		if c.fail {
			require.ErrorIs(t, err, agentauth.ErrNotActive, c.name)
		} else {
			require.NoError(t, err, c.name)
		}
		require.NoError(t, a.checkCappedGrants(lowered, msgsTx{c.msg}), "%s once the height has passed", c.name)
		require.NoError(t, a.checkCappedGrants(rc, msgsTx{c.msg}), "%s on a rehearsal chain", c.name)
		if c.fail {
			require.ErrorIs(t, a.checkCappedGrants(other, msgsTx{c.msg}), agentauth.ErrNotActive, c.name)
		}
		require.NoError(t, a.checkCappedGrants(on.WithBlockHeight(orig), msgsTx{plain}), "a plain grant is never refused")
	}
}

func TestCappedGrantRouter_RefusesWhileOff(t *testing.T) {
	const chainID = gates.RehearsalPrefix + "router"
	a := newChainApp(t, dbm.NewMemDB(), chainID)
	f := reflect.ValueOf(a.AuthzKeeper).FieldByName("router")
	require.Equal(t, reflect.TypeOf(cappedGrantRouter{}), f.Elem().Type())

	owner, agent := sdk.AccAddress(bytes32(3)), sdk.AccAddress(bytes32(4))
	exp := time.Now().Add(time.Hour)
	capped, err := authz.NewMsgGrant(owner, agent, &agentauth.CappedSendAuthorization{
		PerPaymentLimit: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)),
	}, &exp)
	require.NoError(t, err)
	plain, err := authz.NewMsgGrant(owner, agent, banktypes.NewSendAuthorization(sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)), nil), &exp)
	require.NoError(t, err)

	r := newMsgRouter(a.MsgServiceRouter())
	off := a.NewUncachedContext(false, cmtproto.Header{ChainID: gates.MainnetChainID, Height: 3, Time: testGenesisTime})
	_, err = r.Handler(capped)(off, capped)
	require.ErrorIs(t, err, agentauth.ErrNotActive)
	_, err = r.HandlerByTypeURL(sdk.MsgTypeURL(&authz.MsgGrant{}))(off, capped)
	require.ErrorIs(t, err, agentauth.ErrNotActive)

	// A plain grant is not stopped by the cap gate. It may still fail
	// later (no account); it must not be ErrNotActive.
	h := r.Handler(plain)
	require.NotNil(t, h)
	_, err = h(off, plain)
	require.NotErrorIs(t, err, agentauth.ErrNotActive)

	on := off.WithChainID(chainID).WithBlockHeight(1)
	_, err = r.Handler(capped)(on, capped)
	require.NotErrorIs(t, err, agentauth.ErrNotActive)
}

func bytes32(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}
