package app

import (
	"context"

	sdkerrors "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"

	"github.com/whoyoujoshin/aether/gates"
)

// The recipient guard (docs/UPGRADE-RECIPIENT-GUARD.md).
//
// Every Aether account signs with ML-DSA-44, and an ML-DSA-44 account's
// address is 32 bytes (address.Hash of the key). A 20-byte address is
// what a secp256k1 key (Keplr, Leap, MetaMask's Cosmos snaps) or a
// module makes. The chain refuses every signature but ML-DSA-44
// (PostQuantumDecorator), so funds sent to a secp256k1-derived aether1…
// address can never move again. A wallet that doesn't know Aether's key
// type (the chain registry has no value for it yet, registry/README.md)
// could show people exactly such an address.
//
// From RecipientGuardHeight, bank refuses to credit a 20-byte address
// that no one can sign for and nothing on chain spends from. It allows:
//   - module accounts (fees, rewards, the treasury, governance, transfer,
//     escrow, ICA);
//   - ICS-20 escrow addresses of this chain's transfer channels, where
//     AETH sent to another chain waits;
//   - the keyless addresses Aether's services read memos from (the
//     service directory, the job board, the agent quest), where what's
//     sent stays by design.
//
// It runs as a bank send restriction, so it covers every way coins move
// to an account: MsgSend, MsgMultiSend, an IBC transfer arriving (it
// fails with an error acknowledgement and the other chain refunds the
// sender), a treasury spend, a module paying out. x/escrow refuses at
// creation an escrow whose payee it would refuse, so no escrow can be
// left unpayable at its deadline.
//
// Nothing is written to state. A binary without it agrees on every block
// until the first transfer it refuses at or after the height, where it
// splits. Rehearsal chains (aether-rc-*) have it from block 1; the
// retired testnet and other devnets never do.

// RecipientGuardHeight is the aether-1 height the guard is on from
// (chosen 2026-12-07 at tip 33,130: 44 epochs of 1,440, about 4:25 PM
// CST on Tue 2026-12-08 at 5.05 s blocks; abort line 62,760). Every node
// runs a binary with it before then (the runbook).
const RecipientGuardHeight int64 = 63_360

var recipientGuardHeight = RecipientGuardHeight

// ErrUnsignableRecipient is a credit to a 20-byte address the guard refuses.
var ErrUnsignableRecipient = sdkerrors.Register("app", 4, "no Aether key can sign for this address")

// keylessServiceNames are the names Aether's keyless service addresses
// are derived from (address.Module(name)): directory.Address,
// jobs.Address and quest.Address, held equal by a test.
var keylessServiceNames = []string{"aether-x402-directory", "aether-job-board", "aether-agent-quest"}

// KeylessServiceAddresses are the addresses of keylessServiceNames.
func KeylessServiceAddresses() []sdk.AccAddress {
	out := make([]sdk.AccAddress, len(keylessServiceNames))
	for i, name := range keylessServiceNames {
		out[i] = address.Module(name)
	}
	return out
}

func recipientGuardOn(ctx sdk.Context) bool { return gates.AfterLaunch(ctx, recipientGuardHeight) }

// checkRecipient is nil for an address the guard lets be credited in
// ctx's block, and ErrUnsignableRecipient otherwise.
func (app *App) checkRecipient(ctx sdk.Context, to sdk.AccAddress) error {
	if !recipientGuardOn(ctx) || len(to) != 20 {
		return nil
	}
	if acc := app.AccountKeeper.GetAccount(ctx, to); acc != nil {
		if _, ok := acc.(sdk.ModuleAccountI); ok {
			return nil
		}
	}
	for _, a := range KeylessServiceAddresses() {
		if to.Equals(a) {
			return nil
		}
	}
	if app.IBCKeeper != nil {
		for _, ch := range app.IBCKeeper.ChannelKeeper.GetAllChannelsWithPortPrefix(ctx, transfertypes.PortID) {
			if ch.PortId == transfertypes.PortID && to.Equals(transfertypes.GetEscrowAddress(ch.PortId, ch.ChannelId)) {
				return nil
			}
		}
	}
	return ErrUnsignableRecipient.Wrapf("%s is a 20-byte address, the kind a secp256k1 key makes: Aether accepts only ML-DSA-44 keys, whose addresses are 32 bytes, so nothing sent there could ever move", to)
}

// recipientGuardRestriction is checkRecipient as a bank send restriction.
func (app *App) recipientGuardRestriction(ctx context.Context, _, to sdk.AccAddress, _ sdk.Coins) (sdk.AccAddress, error) {
	return to, app.checkRecipient(sdk.UnwrapSDKContext(ctx), to)
}
