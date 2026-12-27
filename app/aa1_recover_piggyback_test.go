package app_test

import (
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/accountauth"
)

// AA-1. A guardian recovery is meant to end everything the stolen key set
// up (GHSA-cgcr-f6g2-ch5v, x/accountauth/keygen.go). The recovery message
// is public once it is broadcast, and its guardian signatures don't cover
// the submitter. A thief who still holds the stolen key copies it into a
// transaction of its own, signed by the account with the stolen key, and
// puts an authz grant and a session key after it. The ante handler checks
// the stolen key (still the stored one), MsgRecoverKey then changes the
// key and the generation, and the grant and the authenticator that follow
// in the same transaction are recorded under the NEW generation. They
// outlive the recovery.
func TestAA1_RecoveryPiggyback_PlantsSurviveTheKeyChange(t *testing.T) {
	c := newRotChain(t, gates.RehearsalPrefix+"aa1", "owner", "next", "thief", "g1", "g2", "relayer")
	for _, n := range []string{"owner", "thief", "relayer"} {
		c.fund(n)
		require.Zero(t, c.deliver(n, c.addr(n), send(c.addr(n), 1)).Code)
	}
	owner, thief := c.addr("owner"), c.addr("thief")

	// The owner has a 2-of-2 recovery set (scheduled, then applied at its
	// height as the EndBlocker does).
	g1, err := c.w.GetAccount("g1")
	require.NoError(t, err)
	g2, err := c.w.GetAccount("g2")
	require.NoError(t, err)
	res := c.deliver("owner", owner, &accountauth.MsgSetRecovery{Account: owner.String(), GuardianPubkeys: [][]byte{g1.PubKey, g2.PubKey}, Threshold: 2})
	require.Zero(t, res.Code, res.Log)
	c.app.AccountAuthKeeper.ApplyDueRotations(c.ctx().WithBlockHeight(c.height + accountauth.RotationDelayBlocks).WithEventManager(sdk.NewEventManager()))
	c.block()
	st := c.app.AccountAuthKeeper.GetRotationState(c.ctx(), owner)
	require.NotNil(t, st.Recovery)

	// The owner's key leaks. The guardians sign a recovery onto "next",
	// and a relayer is about to submit it: this is the message everyone
	// sees in the mempool.
	nextAcc, err := c.w.GetAccount("next")
	require.NoError(t, err)
	signing := accountauth.RecoverKeySigningBytes(c.chainID, owner.String(), st.RecoveryNonce, nextAcc.PubKey)
	s1, err := c.w.GuardianSign("g1", signing)
	require.NoError(t, err)
	s2, err := c.w.GuardianSign("g2", signing)
	require.NoError(t, err)
	honest, err := c.w.RecoverKeyMsg(c.chainID, c.addr("relayer").String(), owner.String(), "next", st.RecoveryNonce, []*accountauth.GuardianSignature{s1, s2})
	require.NoError(t, err)

	// The thief copies it, names the owner as submitter (nothing signs
	// that field), and adds its plants after it, in one transaction
	// signed with the stolen key.
	stolen := *honest
	stolen.Submitter = owner.String()
	exp := e2eGenesisTime.Add(1000 * time.Hour)
	grant, err := authz.NewMsgGrant(owner, thief, authz.NewGenericAuthorization(sdk.MsgTypeURL(&banktypes.MsgSend{})), &exp)
	require.NoError(t, err)
	thiefAcc, err := c.w.GetAccount("thief")
	require.NoError(t, err)
	reg := &accountauth.MsgRegisterAuthenticator{Account: owner.String(), Authenticator: &accountauth.Authenticator{
		Kind: &accountauth.Authenticator_SessionKey{SessionKey: &accountauth.SessionKey{
			Pubkey: thiefAcc.PubKey, ExpiresAtUnix: e2eGenesisTime.Add(1000 * time.Hour).Unix(),
			AllowedMsgTypes: []string{sdk.MsgTypeURL(&banktypes.MsgSend{})}, SpendLimitUaeth: "1000000000000"}}}}
	info := c.app.AccountKeeper.GetAccount(c.ctx(), owner)
	signed, err := c.w.BuildAndSignMsgsTx("owner", []sdk.Msg{&stolen, grant, reg}, wallet.TxParams{
		ChainID: c.chainID, AccountNumber: info.GetAccountNumber(), Sequence: info.GetSequence(),
		GasLimit: 2_000_000, Fees: sdk.NewCoins(sdk.NewCoin("uaeth", sdkmath.ZeroInt())),
	})
	require.NoError(t, err)
	results := c.block(signed.Bytes)
	require.Len(t, results, 1)
	if results[0].Code != 0 {
		// With the fix the thief's transaction is refused as a whole, and
		// the relayer's own recovery goes through.
		require.Equal(t, uint32(24), results[0].Code, results[0].Log) // accountauth code 24, added by the fix
		rinfo := c.app.AccountKeeper.GetAccount(c.ctx(), c.addr("relayer"))
		rs, err := c.w.BuildAndSignMsgsTx("relayer", []sdk.Msg{honest}, wallet.TxParams{
			ChainID: c.chainID, AccountNumber: rinfo.GetAccountNumber(), Sequence: rinfo.GetSequence(),
			GasLimit: 2_000_000, Fees: sdk.NewCoins(sdk.NewCoin("uaeth", sdkmath.ZeroInt())),
		})
		require.NoError(t, err)
		rr := c.block(rs.Bytes)
		require.Zero(t, rr[0].Code, rr[0].Log)
	}

	// The account is on the key the guardians chose, so to the owner the
	// recovery looks done; the stolen key no longer signs.
	require.Equal(t, nextAcc.PubKey, c.app.AccountKeeper.GetAccount(c.ctx(), owner).GetPubKey().Bytes())
	require.NotZero(t, c.deliver("owner", owner, send(owner, 1)).Code, "the stolen key is refused")
	require.Equal(t, uint64(1), c.app.AccountAuthKeeper.KeyGeneration(c.ctx(), owner))

	// Everything the stolen key set up must be dead now.
	before := c.balance(owner)
	exec := authz.NewMsgExec(thief, []sdk.Msg{banktypes.NewMsgSend(owner, thief, sdk.NewCoins(sdk.NewInt64Coin("uaeth", before/2)))})
	res = c.deliver("thief", thief, &exec)
	require.NotZero(t, res.Code, "an authz grant signed for by the stolen key still spends after the recovery")
	require.Equal(t, before, c.balance(owner))

	for _, a := range c.app.AccountAuthKeeper.GetAuthenticators(c.ctx(), owner) {
		drain, err := codectypes.NewAnyWithValue(banktypes.NewMsgSend(owner, thief, sdk.NewCoins(sdk.NewInt64Coin("uaeth", before/2))))
		require.NoError(t, err)
		res = c.deliver("thief", thief, &accountauth.MsgExecAuthenticated{Signer: thief.String(), Account: owner.String(),
			AuthenticatorId: a.Id, Msgs: []*codectypes.Any{drain}})
		require.NotZero(t, res.Code, "a session key registered by the stolen key still spends after the recovery")
		require.Equal(t, before, c.balance(owner))
	}
}
