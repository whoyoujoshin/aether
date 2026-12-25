package app_test

import (
	"math"
	"testing"

	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/accountauth"
)

const guardianExecGasH int64 = 8

func (c *rotChain) deliverGas(keyName string, account sdk.AccAddress, gas uint64, msg sdk.Msg) *abci.ExecTxResult {
	c.t.Helper()
	info := c.app.AccountKeeper.GetAccount(c.ctx(), account)
	require.NotNil(c.t, info)
	signed, err := c.w.BuildAndSignMsgTx(keyName, msg, wallet.TxParams{
		ChainID: c.chainID, AccountNumber: info.GetAccountNumber(), Sequence: info.GetSequence(),
		GasLimit: gas, Fees: sdk.NewCoins(sdk.NewCoin("uaeth", sdkmath.ZeroInt())),
	})
	require.NoError(c.t, err)
	res := c.block(signed.Bytes)
	require.Len(c.t, res, 1)
	return res[0]
}

type guardianChain struct {
	c         *rotChain
	owner     sdk.AccAddress
	relayer   sdk.AccAddress
	id        uint64
	recipient sdk.AccAddress
}

func startGuardianChain(t *testing.T, chainID string) *guardianChain {
	t.Helper()
	c := newRotChain(t, chainID, "owner", "relayer", "g1", "g2")
	c.fund("owner")
	c.fund("relayer")
	owner, relayer := c.addr("owner"), c.addr("relayer")
	require.Zero(t, c.deliver("owner", owner, send(owner, 1)).Code)
	require.Zero(t, c.deliver("relayer", relayer, send(relayer, 1)).Code)

	g1, err := c.w.GetAccount("g1")
	require.NoError(t, err)
	g2, err := c.w.GetAccount("g2")
	require.NoError(t, err)
	reg := &accountauth.MsgRegisterAuthenticator{Account: owner.String(), Authenticator: &accountauth.Authenticator{
		Kind: &accountauth.Authenticator_GuardianThreshold{GuardianThreshold: &accountauth.GuardianThreshold{
			GuardianPubkeys: [][]byte{g1.PubKey, g2.PubKey}, Threshold: 2,
		}}}}
	res := c.deliver("owner", owner, reg)
	require.Zero(t, res.Code, res.Log)
	var txData sdk.TxMsgData
	require.NoError(t, txData.Unmarshal(res.Data))
	var regResp accountauth.MsgRegisterAuthenticatorResponse
	require.NoError(t, regResp.Unmarshal(txData.MsgResponses[0].Value))

	return &guardianChain{
		c: c, owner: owner, relayer: relayer, id: regResp.Id,
		recipient: sdk.AccAddress("guardian_e2e_payee_______________"),
	}
}

func (g *guardianChain) seq() uint64 {
	a, found := g.c.app.AccountAuthKeeper.GetAuthenticator(g.c.ctx(), g.owner, g.id)
	require.True(g.c.t, found)
	return a.GetGuardianThreshold().NextSequence
}

func (g *guardianChain) execMsg(amount int64) *accountauth.MsgExecAuthenticated {
	g.c.t.Helper()
	sendMsg := banktypes.NewMsgSend(g.owner, g.recipient, sdk.NewCoins(sdk.NewInt64Coin("uaeth", amount)))
	any, err := codectypes.NewAnyWithValue(sendMsg)
	require.NoError(g.c.t, err)
	msgs := []*codectypes.Any{any}
	bz := accountauth.GuardianExecSigningBytes(g.c.chainID, g.owner.String(), g.id, g.seq(), msgs)
	sig := func(name string) *accountauth.GuardianSignature {
		raw, pub, err := g.c.w.SignBytes(name, bz)
		require.NoError(g.c.t, err)
		return &accountauth.GuardianSignature{Pubkey: pub, Signature: raw}
	}
	return &accountauth.MsgExecAuthenticated{
		Signer: g.relayer.String(), Account: g.owner.String(), AuthenticatorId: g.id,
		Msgs: msgs, GuardianSignatures: []*accountauth.GuardianSignature{sig("g1"), sig("g2")},
	}
}

func TestGuardianExecGas_E2E_BeforeHeightUnmetered(t *testing.T) {
	defer accountauth.SetGuardianExecGasHeight(guardianExecGasH)()
	g := startGuardianChain(t, gates.MainnetChainID)
	require.Less(t, g.c.height, guardianExecGasH)

	before := g.c.app.BankKeeper.GetBalance(g.c.ctx(), g.owner, "uaeth").Amount
	res := g.c.deliver("relayer", g.relayer, g.execMsg(100))
	require.Zero(t, res.Code, res.Log)
	require.Equal(t, uint64(1), g.seq())
	require.Equal(t, before.Sub(sdkmath.NewInt(100)), g.c.app.BankKeeper.GetBalance(g.c.ctx(), g.owner, "uaeth").Amount)
}

func TestGuardianExecGas_E2E_AtHeightChargesAndOutOfGasRollsBack(t *testing.T) {
	defer accountauth.SetGuardianExecGasHeight(guardianExecGasH)()
	g := startGuardianChain(t, gates.MainnetChainID)

	for g.c.height < guardianExecGasH-1 {
		g.c.block()
	}
	require.Equal(t, guardianExecGasH-1, g.c.height)

	res := g.c.deliver("relayer", g.relayer, g.execMsg(50))
	require.Zero(t, res.Code, res.Log)
	require.Equal(t, uint64(1), g.seq())
	require.Greater(t, res.GasUsed, int64(2*accountauth.SignatureVerifyGas), "the two guardian verifies are in the gas used")

	seq := g.seq()
	ownerBal := g.c.app.BankKeeper.GetBalance(g.c.ctx(), g.owner, "uaeth").Amount
	payeeBal := g.c.app.BankKeeper.GetBalance(g.c.ctx(), g.recipient, "uaeth").Amount

	low := g.c.deliverGas("relayer", g.relayer, 1, g.execMsg(50))
	require.Equal(t, sdkerrors.ErrOutOfGas.ABCICode(), low.Code, low.Log)
	require.Equal(t, seq, g.seq(), "next_sequence unchanged after out of gas")
	require.Equal(t, ownerBal, g.c.app.BankKeeper.GetBalance(g.c.ctx(), g.owner, "uaeth").Amount)
	require.Equal(t, payeeBal, g.c.app.BankKeeper.GetBalance(g.c.ctx(), g.recipient, "uaeth").Amount)

	ok := g.c.deliver("relayer", g.relayer, g.execMsg(50))
	require.Zero(t, ok.Code, ok.Log)
	require.Equal(t, seq+1, g.seq())
}

func TestGuardianExecGas_E2E_UnsetHeightNeverMetersMainnet(t *testing.T) {
	require.Equal(t, int64(math.MaxInt64), accountauth.GuardianExecGasHeight)
	g := startGuardianChain(t, gates.MainnetChainID)
	res := g.c.deliver("relayer", g.relayer, g.execMsg(25))
	require.Zero(t, res.Code, res.Log)
	require.Equal(t, uint64(1), g.seq())
}

func TestGuardianExecGas_E2E_RehearsalMetersFromBlock1(t *testing.T) {
	defer accountauth.SetGuardianExecGasHeight(guardianExecGasH)()
	g := startGuardianChain(t, gates.RehearsalPrefix+"guardian-gas")
	res := g.c.deliver("relayer", g.relayer, g.execMsg(10))
	require.Zero(t, res.Code, res.Log)

	seq := g.seq()
	low := g.c.deliverGas("relayer", g.relayer, 1, g.execMsg(10))
	require.Equal(t, sdkerrors.ErrOutOfGas.ABCICode(), low.Code, low.Log)
	require.Equal(t, seq, g.seq())
}
