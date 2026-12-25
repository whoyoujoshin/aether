package accountauth

import (
	"math"
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/gates"
)

const guardianGasH int64 = 10

type guardianExecFix struct {
	ms      MsgServer
	keeper  Keeper
	ctx     sdk.Context
	account sdk.AccAddress
	relayer sdk.AccAddress
	id      uint64
	privs   []*mldsa.PrivKey
	pubs    [][]byte
	send    *banktypes.MsgSend
	msgs    []*codectypes.Any
}

func newGuardianExecFix(t *testing.T, chainID string, height int64, n, threshold int) *guardianExecFix {
	t.Helper()
	ms, keeper, ctx := setupMsgServer(t)
	ctx = ctx.WithChainID(chainID).WithBlockHeight(height).
		WithGasMeter(storetypes.NewGasMeter(1 << 40))

	account := sdk.AccAddress("account_____________")
	relayer := sdk.AccAddress("relayer_____________")
	f := &guardianExecFix{ms: ms, keeper: keeper, ctx: ctx, account: account, relayer: relayer}

	pubs := make([][]byte, n)
	for i := 0; i < n; i++ {
		priv, pub, _ := genSessionKey(t)
		f.privs = append(f.privs, priv)
		f.pubs = append(f.pubs, pub)
		pubs[i] = pub
	}
	reg, err := ms.RegisterAuthenticator(sdk.WrapSDKContext(ctx), &MsgRegisterAuthenticator{
		Account: account.String(),
		Authenticator: &Authenticator{Kind: &Authenticator_GuardianThreshold{GuardianThreshold: &GuardianThreshold{
			GuardianPubkeys: pubs,
			Threshold:       uint32(threshold),
		}}},
	})
	require.NoError(t, err)
	f.id = reg.Id
	f.send = &banktypes.MsgSend{FromAddress: account.String(), ToAddress: relayer.String(), Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 10))}
	f.msgs = []*codectypes.Any{anyOf(t, f.send)}
	return f
}

func (f *guardianExecFix) seq() uint64 {
	a, found := f.keeper.GetAuthenticator(f.ctx, f.account, f.id)
	if !found {
		return 0
	}
	return a.Kind.(*Authenticator_GuardianThreshold).GuardianThreshold.NextSequence
}

func (f *guardianExecFix) sign(t *testing.T, i int, sequence uint64) *GuardianSignature {
	t.Helper()
	bz := GuardianExecSigningBytes(f.ctx.ChainID(), f.account.String(), f.id, sequence, f.msgs)
	sig, err := f.privs[i].Sign(bz)
	require.NoError(t, err)
	return &GuardianSignature{Pubkey: f.pubs[i], Signature: sig}
}

func (f *guardianExecFix) exec(sigs []*GuardianSignature) (uint64, error) {
	ctx := f.ctx.WithGasMeter(storetypes.NewGasMeter(1 << 40))
	_, err := f.ms.ExecAuthenticated(sdk.WrapSDKContext(ctx), &MsgExecAuthenticated{
		Signer:             f.relayer.String(),
		Account:            f.account.String(),
		AuthenticatorId:    f.id,
		Msgs:               f.msgs,
		GuardianSignatures: sigs,
	})
	return ctx.GasMeter().GasConsumed(), err
}

func (f *guardianExecFix) execWithLimit(limit uint64, sigs []*GuardianSignature) (panicked bool, err error) {
	ctx := f.ctx.WithGasMeter(storetypes.NewGasMeter(limit))
	defer func() {
		if recover() != nil {
			panicked = true
		}
	}()
	_, err = f.ms.ExecAuthenticated(sdk.WrapSDKContext(ctx), &MsgExecAuthenticated{
		Signer:             f.relayer.String(),
		Account:            f.account.String(),
		AuthenticatorId:    f.id,
		Msgs:               f.msgs,
		GuardianSignatures: sigs,
	})
	return false, err
}

func TestGuardianExecGas_ShippedHeightUnset(t *testing.T) {
	require.Equal(t, int64(math.MaxInt64), GuardianExecGasHeight, "release-desk placeholder: unset until H is chosen")
	_, _, ctx := setupMsgServer(t)
	for _, id := range []string{gates.MainnetChainID, gates.RehearsalPrefix + "dev", gates.TestnetChainID, "aether-test", ""} {
		on := ctx.WithChainID(id).WithBlockHeight(1_000_000)
		require.False(t, GuardianExecGasOn(on), "%s at 1,000,000 with H unset", id)
	}
}

func TestGuardianExecGas_Gate(t *testing.T) {
	defer SetGuardianExecGasHeight(guardianGasH)()
	_, _, ctx := setupMsgServer(t)

	require.False(t, GuardianExecGasOn(ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(guardianGasH-1)), "aether-1 before H")
	require.True(t, GuardianExecGasOn(ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(guardianGasH)), "aether-1 at H")
	require.True(t, GuardianExecGasOn(ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(guardianGasH+1)), "aether-1 after H")
	require.True(t, GuardianExecGasOn(ctx.WithChainID(gates.RehearsalPrefix+"dev").WithBlockHeight(1)), "rehearsal from block 1")
	require.False(t, GuardianExecGasOn(ctx.WithChainID(gates.TestnetChainID).WithBlockHeight(1_000_000)), "retired testnet never")
	require.False(t, GuardianExecGasOn(ctx.WithChainID("aether-test").WithBlockHeight(1_000_000)), "other chain IDs never")
	require.False(t, GuardianExecGasOn(ctx.WithChainID("").WithBlockHeight(1_000_000)), "empty chain ID never")
}

// Before H, extra registered signatures (duplicates included) cost no
// handler gas: the unmetered loop still verifies every one of them.
func TestGuardianExecGas_BeforeHeight_GasIndependentOfSignatureCount(t *testing.T) {
	defer SetGuardianExecGasHeight(guardianGasH)()
	f := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH-1, 3, 2)
	require.False(t, GuardianExecGasOn(f.ctx))

	two := []*GuardianSignature{f.sign(t, 0, 0), f.sign(t, 1, 0)}
	usedTwo, err := f.exec(two)
	require.NoError(t, err)
	require.Equal(t, uint64(1), f.seq())

	f2 := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH-1, 3, 2)
	many := []*GuardianSignature{
		f2.sign(t, 0, 0), f2.sign(t, 0, 0), f2.sign(t, 0, 0),
		f2.sign(t, 1, 0), f2.sign(t, 2, 0),
	}
	usedMany, err := f2.exec(many)
	require.NoError(t, err)
	require.Equal(t, usedTwo, usedMany, "before H, extra signatures add no handler gas")
}

// The shipped unset height keeps aether-1 on the unmetered path even
// far above any plausible H.
func TestGuardianExecGas_UnsetHeight_MatchesPreActivationGas(t *testing.T) {
	require.Equal(t, int64(math.MaxInt64), guardianExecGasHeight)

	before := newGuardianExecFix(t, gates.MainnetChainID, 5, 3, 2)
	usedBefore, err := before.exec([]*GuardianSignature{before.sign(t, 0, 0), before.sign(t, 1, 0)})
	require.NoError(t, err)

	late := newGuardianExecFix(t, gates.MainnetChainID, 50_000_000, 3, 2)
	usedLate, err := late.exec([]*GuardianSignature{late.sign(t, 0, 0), late.sign(t, 1, 0)})
	require.NoError(t, err)
	require.Equal(t, usedBefore, usedLate, "with H unset, later aether-1 blocks keep pre-activation gas")
}

func TestGuardianExecGas_AfterHeight_ChargesPerVerify(t *testing.T) {
	defer SetGuardianExecGasHeight(guardianGasH)()
	f := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH, 3, 2)
	require.True(t, GuardianExecGasOn(f.ctx))

	g0, g1, g2 := f.sign(t, 0, 0), f.sign(t, 1, 0), f.sign(t, 2, 0)
	outsiderPriv, outsiderPub, _ := genSessionKey(t)
	obz := GuardianExecSigningBytes(f.ctx.ChainID(), f.account.String(), f.id, 0, f.msgs)
	osig, err := outsiderPriv.Sign(obz)
	require.NoError(t, err)
	outsider := &GuardianSignature{Pubkey: outsiderPub, Signature: osig}

	used, err := f.exec([]*GuardianSignature{g0, g0, g0, outsider, g1, g2})
	require.NoError(t, err)
	require.Equal(t, uint64(1), f.seq())

	// Same exec with only the two signatures the threshold needs: the
	// extra copies, the outsider and the third guardian past the
	// threshold must not add gas.
	f2 := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH, 3, 2)
	usedMin, err := f2.exec([]*GuardianSignature{f2.sign(t, 0, 0), f2.sign(t, 1, 0)})
	require.NoError(t, err)
	require.Equal(t, usedMin, used, "duplicates, outsiders and signatures past the threshold are not verified")
}

func TestGuardianExecGas_AfterHeight_ScalesLinearly(t *testing.T) {
	defer SetGuardianExecGasHeight(guardianGasH)()

	// Same 3-guardian authenticator, threshold 3: one and two valid
	// signatures both fail the threshold (no inner dispatch), so the
	// only extra work is one more ML-DSA verify.
	measureFail := func(nValid int) uint64 {
		f := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH, 3, 3)
		sigs := make([]*GuardianSignature, nValid)
		for i := 0; i < nValid; i++ {
			sigs[i] = f.sign(t, i, 0)
		}
		used, err := f.exec(sigs)
		require.ErrorIs(t, err, ErrThresholdNotMet)
		return used
	}

	one := measureFail(1)
	two := measureFail(2)
	require.Equal(t, one+SignatureVerifyGas, two, "gas scales linearly with each guardian ML-DSA verification")

	f := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH, 3, 3)
	usedThree, err := f.exec([]*GuardianSignature{f.sign(t, 0, 0), f.sign(t, 1, 0), f.sign(t, 2, 0)})
	require.NoError(t, err)
	fDup := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH, 3, 3)
	usedDup, err := fDup.exec([]*GuardianSignature{
		fDup.sign(t, 0, 0), fDup.sign(t, 0, 0), fDup.sign(t, 1, 0),
		fDup.sign(t, 1, 0), fDup.sign(t, 2, 0), fDup.sign(t, 2, 0),
	})
	require.NoError(t, err)
	require.Equal(t, usedThree, usedDup, "duplicates past a counted guardian add no gas")
}

func TestGuardianExecGas_AfterHeight_FailedVerifyStillCharged(t *testing.T) {
	defer SetGuardianExecGasHeight(guardianGasH)()
	f := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH, 2, 2)

	good := f.sign(t, 0, 0)
	bad := f.sign(t, 1, 0)
	bad.Signature = append([]byte{}, bad.Signature...)
	bad.Signature[0] ^= 0xff

	usedBad, err := f.exec([]*GuardianSignature{good, bad})
	require.ErrorIs(t, err, ErrThresholdNotMet)
	require.Equal(t, uint64(0), f.seq(), "a failed threshold does not advance next_sequence")

	f2 := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH, 2, 2)
	usedOne, err := f2.exec([]*GuardianSignature{f2.sign(t, 0, 0)})
	require.ErrorIs(t, err, ErrThresholdNotMet)
	require.Equal(t, usedOne+SignatureVerifyGas, usedBad, "a registered guardian's failed verify is still charged")
}

func TestGuardianExecGas_AfterHeight_OutOfGasDoesNotMutate(t *testing.T) {
	defer SetGuardianExecGasHeight(guardianGasH)()
	f := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH, 2, 2)
	sigs := []*GuardianSignature{f.sign(t, 0, 0), f.sign(t, 1, 0)}

	cache, _ := f.ctx.CacheContext()
	cache = cache.WithGasMeter(storetypes.NewGasMeter(SignatureVerifyGas - 1))
	var err error
	panicked := false
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		_, err = f.ms.ExecAuthenticated(sdk.WrapSDKContext(cache), &MsgExecAuthenticated{
			Signer:             f.relayer.String(),
			Account:            f.account.String(),
			AuthenticatorId:    f.id,
			Msgs:               f.msgs,
			GuardianSignatures: sigs,
		})
	}()
	require.True(t, panicked || err != nil, "out of gas must fail the exec")
	require.Equal(t, uint64(0), f.seq(), "next_sequence stays put when verification runs out of gas")

	// Enough gas for the two verifies and the rest of the handler: the
	// same signatures still succeed, so the failed attempt left them valid.
	_, err = f.ms.ExecAuthenticated(sdk.WrapSDKContext(f.ctx.WithGasMeter(storetypes.NewGasMeter(1<<40))), &MsgExecAuthenticated{
		Signer:             f.relayer.String(),
		Account:            f.account.String(),
		AuthenticatorId:    f.id,
		Msgs:               f.msgs,
		GuardianSignatures: sigs,
	})
	require.NoError(t, err)
	require.Equal(t, uint64(1), f.seq())
}

func TestGuardianExecGas_BeforeHeight_LimitThatFailsAfterHStillSucceeds(t *testing.T) {
	defer SetGuardianExecGasHeight(guardianGasH)()

	before := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH-1, 2, 2)
	usedBefore, err := before.exec([]*GuardianSignature{before.sign(t, 0, 0), before.sign(t, 1, 0)})
	require.NoError(t, err)

	after := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH, 2, 2)
	usedAfter, err := after.exec([]*GuardianSignature{after.sign(t, 0, 0), after.sign(t, 1, 0)})
	require.NoError(t, err)
	require.Equal(t, usedBefore+2*SignatureVerifyGas, usedAfter, "at H the two verifies add 2*SignatureVerifyGas")

	// The pre-H gas cost is enough before H and not enough at H.
	pre := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH-1, 2, 2)
	panicked, err := pre.execWithLimit(usedBefore, []*GuardianSignature{pre.sign(t, 0, 0), pre.sign(t, 1, 0)})
	require.False(t, panicked)
	require.NoError(t, err)

	post := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH, 2, 2)
	panicked, err = post.execWithLimit(usedBefore, []*GuardianSignature{post.sign(t, 0, 0), post.sign(t, 1, 0)})
	require.True(t, panicked || err != nil, "at H the pre-activation gas limit cannot cover the verifies")
	require.Equal(t, uint64(0), post.seq())
}

func TestGuardianExecGas_SessionKeyUnchanged(t *testing.T) {
	defer SetGuardianExecGasHeight(guardianGasH)()

	run := func(height int64) uint64 {
		_, keeper, ctx := setupMsgServer(t)
		bank := &fakeBank{coins: map[string]sdk.Coins{}}
		keeper.router = fakeSpendRouter{bank: bank}
		keeper = keeper.WithBankKeeper(bank)
		ms := NewMsgServerImpl(keeper)
		ctx = ctx.WithChainID(gates.MainnetChainID).WithBlockHeight(height)
		account := sdk.AccAddress("account_____________")
		bank.coins[account.String()] = sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1_000_000))
		_, pub, signerAddr := genSessionKey(t)
		id := registerSessionKey(t, ms, ctx, account, pub, []string{sdk.MsgTypeURL(&banktypes.MsgSend{})}, "1000", time.Hour)
		send := &banktypes.MsgSend{FromAddress: account.String(), ToAddress: signerAddr.String(), Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 10))}
		metered := ctx.WithGasMeter(storetypes.NewGasMeter(1 << 40))
		_, err := ms.ExecAuthenticated(sdk.WrapSDKContext(metered), &MsgExecAuthenticated{
			Signer: signerAddr.String(), Account: account.String(), AuthenticatorId: id,
			Msgs: []*codectypes.Any{anyOf(t, send)},
		})
		require.NoError(t, err)
		return metered.GasMeter().GasConsumed()
	}

	before := run(guardianGasH - 1)
	after := run(guardianGasH)
	require.Equal(t, before, after, "session-key exec does not pick up guardian verify gas")
}

func TestGuardianExecGas_RehearsalOnFromBlock1(t *testing.T) {
	defer SetGuardianExecGasHeight(guardianGasH)()
	f := newGuardianExecFix(t, gates.RehearsalPrefix+"guardian", 1, 2, 2)
	require.True(t, GuardianExecGasOn(f.ctx))

	usedOne, err := f.exec([]*GuardianSignature{f.sign(t, 0, 0)})
	require.ErrorIs(t, err, ErrThresholdNotMet)

	f2 := newGuardianExecFix(t, gates.RehearsalPrefix+"guardian", 1, 2, 2)
	usedTwo, err := f2.exec([]*GuardianSignature{f2.sign(t, 0, 0)})
	require.ErrorIs(t, err, ErrThresholdNotMet)
	require.Equal(t, usedOne, usedTwo)

	f3 := newGuardianExecFix(t, gates.RehearsalPrefix+"guardian", 1, 2, 2)
	usedBoth, err := f3.exec([]*GuardianSignature{f3.sign(t, 0, 0), f3.sign(t, 1, 0)})
	require.NoError(t, err)
	require.Greater(t, usedBoth, usedOne+SignatureVerifyGas, "the second verify is charged, and a successful exec also dispatches")
}

func TestGuardianExecGas_ThresholdStillRequired(t *testing.T) {
	defer SetGuardianExecGasHeight(guardianGasH)()
	f := newGuardianExecFix(t, gates.MainnetChainID, guardianGasH, 3, 2)
	_, err := f.exec([]*GuardianSignature{f.sign(t, 0, 0)})
	require.ErrorIs(t, err, ErrThresholdNotMet)
	require.Equal(t, uint64(0), f.seq())

	_, err = f.exec([]*GuardianSignature{f.sign(t, 0, 0), f.sign(t, 1, 0)})
	require.NoError(t, err)
	require.Equal(t, uint64(1), f.seq())
}
