package inflowcap

import (
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
)

// The index of transfer channels by escrow address.
//
// An ICS-20 escrow address is a hash of "transfer/<channel ID>", so the
// channel can't be worked out from the address: without an index, the
// only way to tell whether an address is some channel's escrow is to
// read every channel (what the recipient guard did, on the sender's
// gas; app/escrow_lookup.go). The index is one key per transfer
// channel, escrow address -> channel ID, written in the transaction
// that creates the channel, so it is part of state like the channel
// itself: a transaction that fails takes its entry with it.
//
// The keeper only stores it. The app decides from which height it is
// written and read, writes the channels that existed before, and checks
// an entry against the channel itself before trusting it.

// SetEscrowChannel records channelID's escrow address on the transfer port.
func (k Keeper) SetEscrowChannel(ctx sdk.Context, channelID string) {
	ctx.KVStore(k.storeKey).Set(EscrowChannelKey(transfertypes.GetEscrowAddress(PortID, channelID)), []byte(channelID))
}

// EscrowChannel is the ID of the transfer channel recorded for escrow:
// one read, whatever the number of channels.
func (k Keeper) EscrowChannel(ctx sdk.Context, escrow sdk.AccAddress) (string, bool) {
	bz := ctx.KVStore(k.storeKey).Get(EscrowChannelKey(escrow))
	if bz == nil {
		return "", false
	}
	return string(bz), true
}

// EscrowChannelsIndexed reports whether the channels older than the index
// have been written into it.
func (k Keeper) EscrowChannelsIndexed(ctx sdk.Context) bool {
	return ctx.KVStore(k.storeKey).Has(KeyEscrowChannelsIndexed)
}

// SetEscrowChannelsIndexed marks the older channels as written.
func (k Keeper) SetEscrowChannelsIndexed(ctx sdk.Context) {
	ctx.KVStore(k.storeKey).Set(KeyEscrowChannelsIndexed, []byte{1})
}

// EscrowBackfillCursor is the ID of the last older channel written into
// the index, "" before the first and once they all are.
func (k Keeper) EscrowBackfillCursor(ctx sdk.Context) string {
	return string(ctx.KVStore(k.storeKey).Get(KeyEscrowBackfillCursor))
}

// SetEscrowBackfillCursor records how far the older channels have been
// written; "" removes the record.
func (k Keeper) SetEscrowBackfillCursor(ctx sdk.Context, channelID string) {
	if channelID == "" {
		ctx.KVStore(k.storeKey).Delete(KeyEscrowBackfillCursor)
		return
	}
	ctx.KVStore(k.storeKey).Set(KeyEscrowBackfillCursor, []byte(channelID))
}

// IterateEscrowChannels calls cb for every entry, in key order, until it
// returns true.
func (k Keeper) IterateEscrowChannels(ctx sdk.Context, cb func(escrow sdk.AccAddress, channelID string) bool) {
	it := storetypes.KVStorePrefixIterator(ctx.KVStore(k.storeKey), KeyEscrowChannelPrefix)
	defer it.Close()
	for ; it.Valid(); it.Next() {
		if cb(sdk.AccAddress(it.Key()[len(KeyEscrowChannelPrefix):]), string(it.Value())) {
			return
		}
	}
}
