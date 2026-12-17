package app_test

import (
	"encoding/json"
	"testing"
	"time"

	"cosmossdk.io/log"
	abci "github.com/cometbft/cometbft/abci/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/agentauth"
	"github.com/whoyoujoshin/aether/x/pow"
)

func addr32(b byte) sdk.AccAddress {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}

// startCappedChain is the agent-grant harness on chainID, with a funded
// human and an agent that holds nothing. Fresh chain IDs (aether-1,
// aether-rc-*) have authz from block 1; other IDs need the activation
// height pulled to 0 by the caller.
func startCappedChain(t *testing.T, chainID string) (c *e2eChain, human, agent string) {
	t.Helper()
	registry := codectypes.NewInterfaceRegistry()
	mldsa.RegisterInterfaces(registry)
	w, err := wallet.NewWallet("aetherd", "test", t.TempDir(), codec.NewProtoCodec(registry))
	require.NoError(t, err)
	humanAcc, _, err := w.CreateAccount("human")
	require.NoError(t, err)
	agentAcc, _, err := w.CreateAccount("agent")
	require.NoError(t, err)

	a := app.New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, nil, t.TempDir(), 0, noAppOptions{}, baseapp.SetChainID(chainID)).(*app.App)
	genesis, err := json.Marshal(app.ModuleBasics.DefaultGenesis(app.MakeEncodingConfig().Codec))
	require.NoError(t, err)
	_, err = a.InitChain(&abci.RequestInitChain{
		ChainId: chainID, Time: e2eGenesisTime, InitialHeight: 1,
		AppStateBytes: genesis, ConsensusParams: simtestutil.DefaultConsensusParams,
	})
	require.NoError(t, err)
	c = &e2eChain{t: t, app: a, w: w, chainID: chainID, gas: 1_000_000}
	c.height = 1
	_, err = a.FinalizeBlock(&abci.RequestFinalizeBlock{Height: 1, Time: c.blockTime(1)})
	require.NoError(t, err)
	_, err = a.Commit()
	require.NoError(t, err)

	ten := sdk.NewCoins(sdk.NewInt64Coin("uaeth", 20_000_000))
	require.NoError(t, a.BankKeeper.MintCoins(c.ctx(), pow.ModuleName, ten))
	require.NoError(t, a.BankKeeper.SendCoinsFromModuleToAccount(c.ctx(), pow.ModuleName, sdk.MustAccAddressFromBech32(humanAcc.Address), ten))
	return c, humanAcc.Address, agentAcc.Address
}

func (c *e2eChain) advanceTo(h int64) {
	c.t.Helper()
	for c.height < h {
		c.height++
		_, err := c.app.FinalizeBlock(&abci.RequestFinalizeBlock{Height: c.height, Time: c.blockTime(c.height)})
		require.NoError(c.t, err)
		_, err = c.app.Commit()
		require.NoError(c.t, err)
	}
}

func (c *e2eChain) cappedGrant() *agentauth.CappedSendAuthorization {
	c.t.Helper()
	human, err := c.w.GetAccount("human")
	require.NoError(c.t, err)
	agent, err := c.w.GetAccount("agent")
	require.NoError(c.t, err)
	q, err := c.app.AuthzKeeper.Grants(c.ctx(), &authz.QueryGrantsRequest{
		Granter: human.Address, Grantee: agent.Address, MsgTypeUrl: sdk.MsgTypeURL(&banktypes.MsgSend{}),
	})
	require.NoError(c.t, err)
	require.NotEmpty(c.t, q.Grants)
	var got agentauth.CappedSendAuthorization
	require.NoError(c.t, got.Unmarshal(q.Grants[0].Authorization.Value))
	return &got
}

func TestCappedGrant_RefusedBeforeHeightThenAccepted(t *testing.T) {
	defer app.SetCappedSendAuthzHeight(5)()
	c, human, agent := startCappedChain(t, gates.MainnetChainID)
	c.clock = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	humanAddr, agentAddr := sdk.MustAccAddressFromBech32(human), sdk.MustAccAddressFromBech32(agent)
	shop := addr32(7)
	expires := c.clock.Add(48 * time.Hour)

	// A plain grant works below the height, and still works after it.
	plain, err := authz.NewMsgGrant(humanAddr, agentAddr, banktypes.NewSendAuthorization(sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000)), nil), &expires)
	require.NoError(t, err)
	res := c.deliver("human", plain, nil)
	require.Zero(t, res.Code, res.Log)
	send := banktypes.NewMsgSend(humanAddr, shop, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)))
	exec := authz.NewMsgExec(agentAddr, []sdk.Msg{send})
	res = c.deliver("agent", &exec, nil)
	require.Zero(t, res.Code, res.Log)
	require.Equal(t, int64(1), c.balance(shop.String()))

	capped, err := wallet.CappedSendGrantMsg(human, agent, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 5_000_000)), sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000)), sdk.NewCoins(sdk.NewInt64Coin("uaeth", 2_000_000)), nil, expires)
	require.NoError(t, err)
	res = c.deliver("human", capped, nil)
	require.Equal(t, agentauth.ModuleName, res.Codespace, res.Log)
	require.Equal(t, agentauth.CodeNotActive, res.Code, res.Log)

	c.advanceTo(4)
	res = c.deliver("human", capped, nil) // height 5, the gate opens
	require.Zero(t, res.Code, res.Log)

	// The plain allowance was replaced. A payment under the new caps works,
	// and the old grant's type is gone.
	got := c.cappedGrant()
	require.Equal(t, "5000000uaeth", got.SpendLimit.String())
	require.Empty(t, got.SpentToday)
	pay := authz.NewMsgExec(agentAddr, []sdk.Msg{banktypes.NewMsgSend(humanAddr, shop, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000)))})
	res = c.deliver("agent", &pay, nil)
	require.Zero(t, res.Code, res.Log)
	require.Equal(t, "1000000uaeth", c.cappedGrant().SpentToday.String())
}

func TestCappedGrant_RehearsalFromBlockOne(t *testing.T) {
	// The height stays at its unset constant. aether-rc-* is on from block 1.
	c, human, agent := startCappedChain(t, gates.RehearsalPrefix+"caps")
	c.clock = time.Date(2026, 12, 16, 23, 0, 0, 0, time.UTC)
	humanAddr, agentAddr := sdk.MustAccAddressFromBech32(human), sdk.MustAccAddressFromBech32(agent)
	shop := addr32(8)
	other := addr32(9)
	expires := c.clock.Add(48 * time.Hour)

	grant, err := wallet.CappedSendGrantMsg(human, agent,
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 5_000_000)),
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000)),
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 2_000_000)),
		[]string{shop.String()}, expires)
	require.NoError(t, err)
	res := c.deliver("human", grant, nil)
	require.Zero(t, res.Code, res.Log)

	pay := func(to sdk.AccAddress, uaeth int64, extra ...sdk.Msg) *abci.ExecTxResult {
		msgs := []sdk.Msg{banktypes.NewMsgSend(humanAddr, to, sdk.NewCoins(sdk.NewInt64Coin("uaeth", uaeth)))}
		msgs = append(msgs, extra...)
		exec := authz.NewMsgExec(agentAddr, msgs)
		return c.deliver("agent", &exec, nil)
	}

	// Under every cap.
	res = pay(shop, 1_000_000)
	require.Zero(t, res.Code, res.Log)
	require.Equal(t, int64(1_000_000), c.balance(shop.String()))
	var saw bool
	for _, e := range res.Events {
		if e.Type == "capped_send_accepted" {
			saw = true
		}
	}
	require.True(t, saw, "missing capped_send_accepted: %v", res.Events)
	require.Equal(t, "1000000uaeth", c.cappedGrant().SpentToday.String())
	require.Equal(t, "4000000uaeth", c.cappedGrant().SpendLimit.String())

	// Over the per-payment cap: nothing moves, the counter is unchanged.
	before := c.balance(shop.String())
	res = pay(shop, 1_000_001)
	require.Equal(t, agentauth.ModuleName, res.Codespace, res.Log)
	require.Equal(t, agentauth.CodePerPaymentExceeded, res.Code, res.Log)
	require.Equal(t, before, c.balance(shop.String()))
	require.Equal(t, "1000000uaeth", c.cappedGrant().SpentToday.String())

	// Allow-list miss keeps the existing mapping text.
	res = pay(other, 1)
	require.Equal(t, "sdk", res.Codespace, res.Log)
	require.Equal(t, uint32(4), res.Code, res.Log)
	require.Contains(t, res.Log, "cannot send to")

	// Two sends in one MsgExec add up against the daily cap.
	two := authz.NewMsgExec(agentAddr, []sdk.Msg{
		banktypes.NewMsgSend(humanAddr, shop, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500_000))),
		banktypes.NewMsgSend(humanAddr, shop, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500_000))),
	})
	res = c.deliver("agent", &two, nil)
	require.Zero(t, res.Code, res.Log)
	require.Equal(t, "2000000uaeth", c.cappedGrant().SpentToday.String())

	// The daily cap is now full.
	res = pay(shop, 1)
	require.Equal(t, agentauth.CodeDailyLimitExceeded, res.Code, res.Log)
	require.Contains(t, res.Log, "resets at")

	// 00:00 UTC rolls the day. The total does not.
	c.clock = time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	res = pay(shop, 1_000_000)
	require.Zero(t, res.Code, res.Log)
	require.Equal(t, "1000000uaeth", c.cappedGrant().SpentToday.String())
	require.Equal(t, "2000000uaeth", c.cappedGrant().SpendLimit.String())

	// Replacing the grant resets spent-today without reading the old one.
	again, err := wallet.CappedSendGrantMsg(human, agent,
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 5_000_000)),
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000)),
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 2_000_000)),
		[]string{shop.String()}, expires)
	require.NoError(t, err)
	res = c.deliver("human", again, nil)
	require.Zero(t, res.Code, res.Log)
	require.Empty(t, c.cappedGrant().SpentToday)
	res = pay(shop, 1_000_000)
	require.Zero(t, res.Code, res.Log)
	require.Equal(t, "1000000uaeth", c.cappedGrant().SpentToday.String())

	// A nested MsgExec still runs Accept on the inner send.
	inner := authz.NewMsgExec(agentAddr, []sdk.Msg{banktypes.NewMsgSend(humanAddr, shop, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500_000)))})
	outer := authz.NewMsgExec(agentAddr, []sdk.Msg{&inner})
	res = c.deliver("agent", &outer, nil)
	require.Zero(t, res.Code, res.Log)
	require.Equal(t, "1500000uaeth", c.cappedGrant().SpentToday.String())

	// Past the expiry the agent cannot spend. Authz prunes the grant at the
	// start of the first block whose time is after it, so the payment is
	// "authorization not found" (authz 2) rather than a still-stored grant
	// that fails the expiry check (authz 6). Either way nothing is paid.
	c.clock = expires.Add(time.Second)
	res = pay(shop, 1)
	require.Equal(t, "authz", res.Codespace, res.Log)
	require.Equal(t, uint32(2), res.Code, res.Log)
	require.Equal(t, int64(0), c.balance(agent))
}

func TestCappedGrant_FailedSendDoesNotSpendTheCap(t *testing.T) {
	c, human, agent := startCappedChain(t, gates.RehearsalPrefix+"fail")
	c.clock = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	humanAddr, agentAddr := sdk.MustAccAddressFromBech32(human), sdk.MustAccAddressFromBech32(agent)
	// Leave the human with 1 AETH. A 2 AETH send is inside the caps and
	// outside the balance.
	shop := addr32(4)
	require.NoError(t, c.app.BankKeeper.SendCoins(c.ctx(), humanAddr, shop, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 19_000_000))))
	require.Equal(t, int64(1_000_000), c.balance(human))

	expires := c.clock.Add(time.Hour)
	grant, err := wallet.CappedSendGrantMsg(human, agent,
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 10_000_000)),
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 10_000_000)),
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 10_000_000)),
		nil, expires)
	require.NoError(t, err)
	res := c.deliver("human", grant, nil)
	require.Zero(t, res.Code, res.Log)

	exec := authz.NewMsgExec(agentAddr, []sdk.Msg{banktypes.NewMsgSend(humanAddr, addr32(5), sdk.NewCoins(sdk.NewInt64Coin("uaeth", 2_000_000)))})
	res = c.deliver("agent", &exec, nil)
	require.NotZero(t, res.Code, res.Log)
	require.Contains(t, res.Log, "insufficient funds")
	got := c.cappedGrant()
	require.Empty(t, got.SpentToday)
	require.Equal(t, "10000000uaeth", got.SpendLimit.String())
	require.Equal(t, int64(1_000_000), c.balance(human))
}

func TestCappedGrant_TotalDeletesAndRevoke(t *testing.T) {
	c, human, agent := startCappedChain(t, gates.RehearsalPrefix+"revoke")
	c.clock = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	humanAddr, agentAddr := sdk.MustAccAddressFromBech32(human), sdk.MustAccAddressFromBech32(agent)
	shop := addr32(6)
	expires := c.clock.Add(time.Hour)
	grant, err := wallet.CappedSendGrantMsg(human, agent,
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000)),
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000)),
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000)),
		nil, expires)
	require.NoError(t, err)
	require.Zero(t, c.deliver("human", grant, nil).Code)

	exec := authz.NewMsgExec(agentAddr, []sdk.Msg{banktypes.NewMsgSend(humanAddr, shop, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000)))})
	require.Zero(t, c.deliver("agent", &exec, nil).Code)
	_, err = c.app.AuthzKeeper.Grants(c.ctx(), &authz.QueryGrantsRequest{
		Granter: human, Grantee: agent, MsgTypeUrl: sdk.MsgTypeURL(&banktypes.MsgSend{}),
	})
	require.ErrorContains(t, err, authz.ErrNoAuthorizationFound.Error())

	// A fresh grant, then revoke, which is the same message type as a plain one.
	require.Zero(t, c.deliver("human", grant, nil).Code)
	revoke := authz.NewMsgRevoke(humanAddr, agentAddr, sdk.MsgTypeURL(&banktypes.MsgSend{}))
	require.Zero(t, c.deliver("human", &revoke, nil).Code)
	res := c.deliver("agent", &exec, nil)
	require.Equal(t, "authz", res.Codespace, res.Log)
	require.Equal(t, uint32(2), res.Code)
}

func TestCappedGrant_OtherChainsNever(t *testing.T) {
	defer app.SetAuthzFeegrantActivationHeight(0)()
	c, human, agent := startCappedChain(t, "devnet-caps")
	c.clock = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	grant, err := wallet.CappedSendGrantMsg(human, agent,
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)),
		sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)),
		nil, nil, c.clock.Add(time.Hour))
	require.NoError(t, err)
	res := c.deliver("human", grant, nil)
	require.Equal(t, agentauth.CodeNotActive, res.Code, res.Log)
	c.advanceTo(50)
	res = c.deliver("human", grant, nil)
	require.Equal(t, agentauth.CodeNotActive, res.Code, res.Log)

	// A plain grant on the same chain is unchanged.
	plain, err := authz.NewMsgGrant(sdk.MustAccAddressFromBech32(human), sdk.MustAccAddressFromBech32(agent),
		banktypes.NewSendAuthorization(sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000)), nil), timePtr(c.clock.Add(time.Hour)))
	require.NoError(t, err)
	require.Zero(t, c.deliver("human", plain, nil).Code, "a plain SendAuthorization is not gated")
}

func timePtr(t time.Time) *time.Time { return &t }
