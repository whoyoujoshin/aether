package app

import (
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	ibctransfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	ibctesting "github.com/cosmos/ibc-go/v8/testing"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/escrow"
	"github.com/whoyoujoshin/aether/x/treasury"
)

// On at RecipientGuardHeight on aether-1, from block 1 on rehearsal
// chains, never elsewhere.
func TestRecipientGuard_Heights(t *testing.T) {
	orig := recipientGuardHeight
	t.Cleanup(func() { recipientGuardHeight = orig })
	recipientGuardHeight = 60_000
	at := func(chainID string, h int64) sdk.Context {
		return sdk.Context{}.WithChainID(chainID).WithBlockHeight(h)
	}
	require.False(t, recipientGuardOn(at(gates.MainnetChainID, 59_999)))
	require.True(t, recipientGuardOn(at(gates.MainnetChainID, 60_000)))
	require.True(t, recipientGuardOn(at("aether-rc-1", 1)))
	require.False(t, recipientGuardOn(at("aether-testnet-1", 10_000_000)))
	require.False(t, recipientGuardOn(at("", 10_000_000)))

	// aether-1's height, chosen 2026-12-07.
	require.Equal(t, int64(63_360), RecipientGuardHeight)
	recipientGuardHeight = RecipientGuardHeight
	require.False(t, recipientGuardOn(at(gates.MainnetChainID, 63_359)))
	require.True(t, recipientGuardOn(at(gates.MainnetChainID, 63_360)))
}

// secpAddress is the address a secp256k1 wallet (Keplr, Leap) would show
// for Aether: 20 bytes, and no ML-DSA-44 key can ever sign for it.
func secpAddress() sdk.AccAddress {
	return sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address())
}

func newGuardPath(t *testing.T) (*ibctesting.Path, *ibctesting.TestChain, *ibctesting.TestChain) {
	t.Helper()
	coord := &ibctesting.Coordinator{T: t, CurrentTime: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)}
	a := newIBCTestChain(t, coord, "aether-rc-guard") // the guard on from block 1
	b := newIBCTestChain(t, coord, "aether-test-b")   // stands in for Osmosis: no guard
	coord.Chains = map[string]*ibctesting.TestChain{a.ChainID: a, b.ChainID: b}
	path := ibctesting.NewTransferPath(a, b)
	coord.Setup(path)
	return path, a, b
}

// Bank refuses a 20-byte address no one signs for, and still credits an
// ML-DSA-44 account, module accounts, the keyless service addresses and
// the transfer channel's escrow.
func TestRecipientGuard_Bank(t *testing.T) {
	path, a, b := newGuardPath(t)
	appA := a.App.(*App)
	ctx := a.GetContext()
	from := a.SenderAccount.GetAddress()
	one := sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))

	err := appA.BankKeeper.SendCoins(ctx, from, secpAddress(), one)
	require.ErrorIs(t, err, ErrUnsignableRecipient)
	err = appA.BankKeeper.InputOutputCoins(ctx, banktypes.NewInput(from, one), []banktypes.Output{banktypes.NewOutput(secpAddress(), one)})
	require.ErrorIs(t, err, ErrUnsignableRecipient, "a multi-send output too")

	mldsa := sdk.AccAddress(address.Hash("test", []byte("an ML-DSA-44 key")))
	require.Len(t, mldsa, 32)
	require.NoError(t, appA.BankKeeper.SendCoins(ctx, from, mldsa, one))
	require.NoError(t, appA.BankKeeper.SendCoins(ctx, from, appA.AccountKeeper.GetModuleAddress(treasury.ModuleName), one))
	require.NoError(t, appA.BankKeeper.SendCoinsFromAccountToModule(ctx, from, escrow.ModuleName, one))
	for _, name := range keylessServiceNames {
		require.NoError(t, appA.BankKeeper.SendCoins(ctx, from, sdk.AccAddress(address.Module(name)), one), name)
	}
	require.NoError(t, appA.BankKeeper.SendCoins(ctx, from, ibctransfertypes.GetEscrowAddress("transfer", path.EndpointA.ChannelID), one))
	require.ErrorIs(t, appA.BankKeeper.SendCoins(ctx, from, ibctransfertypes.GetEscrowAddress("transfer", "channel-99"), one), ErrUnsignableRecipient,
		"only escrows of channels that exist")

	// The chain standing in for Osmosis has no guard.
	appB := b.App.(*App)
	require.NoError(t, appB.BankKeeper.SendCoins(b.GetContext(), b.SenderAccount.GetAddress(), secpAddress(), one))
}

// AETH leaves for the other chain (its escrow is a 20-byte address) and
// comes back to an ML-DSA-44 account; sent back to a 20-byte address, it
// is refused with an error acknowledgement and refunded on the other chain.
func TestRecipientGuard_IBC(t *testing.T) {
	path, a, b := newGuardPath(t)
	appA, appB := a.App.(*App), b.App.(*App)
	aSender, bSender := a.SenderAccount.GetAddress(), b.SenderAccount.GetAddress()
	timeout := clienttypes.NewHeight(0, 1_000_000)

	relay := func(chain *ibctesting.TestChain, msg *ibctransfertypes.MsgTransfer) {
		t.Helper()
		res, err := chain.SendMsgs(msg)
		require.NoError(t, err)
		packet, err := ibctesting.ParsePacketFromEvents(res.Events)
		require.NoError(t, err)
		require.NoError(t, path.RelayPacket(packet))
	}

	start := appA.BankKeeper.GetBalance(a.GetContext(), aSender, "uaeth").Amount
	relay(a, ibctransfertypes.NewMsgTransfer("transfer", path.EndpointA.ChannelID, sdk.NewInt64Coin("uaeth", 5000),
		aSender.String(), bSender.String(), timeout, 0, ""))
	onB := ibctransfertypes.ParseDenomTrace(ibctransfertypes.GetPrefixedDenom("transfer", path.EndpointB.ChannelID, "uaeth")).IBCDenom()
	require.Equal(t, int64(5000), appB.BankKeeper.GetBalance(b.GetContext(), bSender, onB).Amount.Int64(), "AETH left: the escrow took it")

	stuck := secpAddress()
	relay(b, ibctransfertypes.NewMsgTransfer("transfer", path.EndpointB.ChannelID, sdk.NewInt64Coin(onB, 2000),
		bSender.String(), stuck.String(), timeout, 0, ""))
	require.True(t, appA.BankKeeper.GetAllBalances(a.GetContext(), stuck).IsZero(), "nothing reached the 20-byte address")
	require.Equal(t, int64(5000), appB.BankKeeper.GetBalance(b.GetContext(), bSender, onB).Amount.Int64(), "refunded on the other chain")

	relay(b, ibctransfertypes.NewMsgTransfer("transfer", path.EndpointB.ChannelID, sdk.NewInt64Coin(onB, 5000),
		bSender.String(), aSender.String(), timeout, 0, ""))
	require.Equal(t, start, appA.BankKeeper.GetBalance(a.GetContext(), aSender, "uaeth").Amount, "home again")

	// A voucher arriving for a 20-byte address is refused the same way.
	before := appB.BankKeeper.GetBalance(b.GetContext(), bSender, "uaeth").Amount
	relay(b, ibctransfertypes.NewMsgTransfer("transfer", path.EndpointB.ChannelID, sdk.NewInt64Coin("uaeth", 700),
		bSender.String(), stuck.String(), timeout, 0, ""))
	require.True(t, appA.BankKeeper.GetAllBalances(a.GetContext(), stuck).IsZero())
	require.Equal(t, before, appB.BankKeeper.GetBalance(b.GetContext(), bSender, "uaeth").Amount, "refunded")
}

// An escrow the guard couldn't pay out is refused when it's made, so none
// is left at its deadline to be retried every block.
func TestRecipientGuard_EscrowPayee(t *testing.T) {
	_, a, _ := newGuardPath(t)
	appA := a.App.(*App)
	ctx := a.GetContext()
	srv := escrow.NewMsgServerImpl(appA.EscrowKeeper)
	msg := func(payee sdk.AccAddress) *escrow.MsgCreateEscrow {
		return &escrow.MsgCreateEscrow{
			Payer: a.SenderAccount.GetAddress().String(), Payee: payee.String(),
			Amount: sdk.NewCoins(sdk.NewCoin("uaeth", sdkmath.NewInt(1000))), ExpiresAt: ctx.BlockTime().Add(48 * time.Hour).Unix(),
			OnExpiry: escrow.ON_EXPIRY_RELEASE,
		}
	}
	_, err := srv.CreateEscrow(ctx, msg(secpAddress()))
	require.ErrorIs(t, err, ErrUnsignableRecipient)
	_, err = srv.CreateEscrow(ctx, msg(sdk.AccAddress(address.Hash("test", []byte("payee")))))
	require.NoError(t, err)
}
