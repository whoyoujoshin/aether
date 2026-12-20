package pow

import (
	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

// Find settlement: from FindSettleHeight what a find earns no longer
// depends on the order of the block's transactions.
//
// The bug (reported by Venci, #aether-signers, 2026-12-19): a block takes
// one native and one AuxPoW find (one slot each). NativeReward and
// AuxReward each read whether the *other* track is mining when their own
// transaction runs, and an accepted find marks its track as mining at
// once. So in a block where a quiet track resumes, the earlier find reads
// the other track as quiet and is paid the full reward, and the later one
// reads it as mining and is paid its share as well: aux then native paid
// 100% + 75% = 175% of a reward, native then aux 100% + 25% = 125%. The
// proposer picks the order.
//
// The fix: a find is paid in its own transaction only what it earns
// whatever else lands in the block: its share (native the reward less the
// merged share, AuxPoW the merged share). That is final whenever the
// other track is already mining. When the other track is quiet, the rest
// of the full reward is a top-up held for this block's EndBlock, which
// pays it only if the other track is still quiet then (it found nothing
// later in the block). By EndBlock every find of the block is known, so
// both orders pay the same: 75% and 25% when both tracks find, the full
// reward to a track finding alone.
//
// A find alone with the other track quiet is paid in two parts (its
// share, then the top-up), each with its own 15% treasury cut, so the
// split can differ by 1 uaeth from one payment of the full reward.
//
// It writes state (the held top-up, cleared by the block's own EndBlock)
// and changes what finds pay, so a binary without it splits at the first
// find at or after the height: every node runs this binary before then.
// Rehearsal chains (aether-rc-*) have it from block 1; the retired
// testnet, other devnets and an empty chain ID never do.

// FindSettleHeight is the aether-1 height finds are settled from. Unset
// ("never") until a release chooses it.
const FindSettleHeight int64 = 1<<63 - 1

// findSettleHeight is what the gate reads, so tests can move it.
var findSettleHeight = FindSettleHeight

// SetFindSettleHeightForTest moves the gate and returns a function that
// puts it back.
func SetFindSettleHeightForTest(h int64) (restore func()) {
	orig := findSettleHeight
	findSettleHeight = h
	return func() { findSettleHeight = orig }
}

func findSettleOn(ctx sdk.Context) bool { return gates.AfterLaunch(ctx, findSettleHeight) }

// KeyFindTopUpPrefix: track byte ('n' native, 'a' AuxPoW) | recipient ->
// the top-up (math.Int) its find earns if the other track stays quiet for
// the rest of the block. Cleared by the block's own EndBlock.
var KeyFindTopUpPrefix = []byte("find_topup/")

const (
	trackNative byte = 'n'
	trackAux    byte = 'a'
)

func findTopUpKey(track byte, addr sdk.AccAddress) []byte {
	return append(append(append([]byte{}, KeyFindTopUpPrefix...), track), addr.Bytes()...)
}

// EventTypeFind records, in a find's transaction from FindSettleHeight,
// which track it was found on and who it pays. topup_if_alone (present
// only when the other track is quiet) is what this block's EndBlock adds
// if no find on the other track lands later in the block; wallets read it
// with the other track's pow_find events at that height
// (wallet.historyLine). An event is not part of the app hash.
const EventTypeFind = "pow_find"

// EventTypeFindTopUp records, in EndBlock, a top-up paid to a find's
// recipient.
const EventTypeFindTopUp = "pow_find_topup"

func trackName(track byte) string {
	if track == trackAux {
		return "aux"
	}
	return "native"
}

// settleFind pays a find on track its share now and holds the rest of
// the full reward as a top-up while the other track is quiet. It returns
// the error of the payment it makes now.
func (k Keeper) settleFind(ctx sdk.Context, track byte, recipient sdk.AccAddress) error {
	reward := k.GetBlockReward(ctx)
	share := k.mergedShare(ctx, reward)
	now, rest := reward.Sub(share), share // native
	otherLast, otherOK := k.GetAuxLastBlockTime(ctx)
	if track == trackAux {
		now, rest = share, reward.Sub(share)
		otherLast, otherOK = k.GetLastBlockTime(ctx)
	}
	if err := k.DistributeReward(ctx, recipient, now); err != nil {
		return err
	}
	attrs := []sdk.Attribute{
		sdk.NewAttribute("track", trackName(track)),
		sdk.NewAttribute("recipient", recipient.String()),
		sdk.NewAttribute("amount", sdk.NewCoin("uaeth", now).String()),
	}
	if !k.trackMining(ctx, otherLast, otherOK) && rest.IsPositive() {
		bz, err := rest.Marshal()
		if err != nil {
			return err
		}
		ctx.KVStore(k.storeKey).Set(findTopUpKey(track, recipient), bz)
		attrs = append(attrs, sdk.NewAttribute("topup_if_alone", sdk.NewCoin("uaeth", rest).String()))
	}
	ctx.EventManager().EmitEvent(sdk.NewEvent(EventTypeFind, attrs...))
	return nil
}

// SettleFinds pays each held top-up whose other track is still quiet at
// the end of the block and clears them all. A payment that fails is
// logged and dropped (nothing is minted for it), so EndBlock never fails.
func (k Keeper) SettleFinds(ctx sdk.Context) {
	store := ctx.KVStore(k.storeKey)
	type held struct {
		key       []byte
		track     byte
		recipient sdk.AccAddress
		amount    math.Int
	}
	var all []held
	it := storetypes.KVStorePrefixIterator(store, KeyFindTopUpPrefix)
	for ; it.Valid(); it.Next() {
		key := append([]byte{}, it.Key()...)
		rest := key[len(KeyFindTopUpPrefix):]
		h := held{key: key}
		var amount math.Int
		if len(rest) > 1 && amount.Unmarshal(it.Value()) == nil {
			h.track, h.recipient, h.amount = rest[0], sdk.AccAddress(rest[1:]), amount
		}
		all = append(all, h)
	}
	it.Close()
	for _, h := range all {
		store.Delete(h.key)
		if h.recipient == nil || !h.amount.IsPositive() {
			continue
		}
		otherLast, otherOK := k.GetAuxLastBlockTime(ctx)
		if h.track == trackAux {
			otherLast, otherOK = k.GetLastBlockTime(ctx)
		}
		if k.trackMining(ctx, otherLast, otherOK) {
			continue // the other track found later in this block: shares stand
		}
		cache, write := ctx.CacheContext()
		if err := k.DistributeReward(cache, h.recipient, h.amount); err != nil {
			k.logger.Error("failed to pay a find's top-up; dropped", "recipient", h.recipient.String(),
				"amount", h.amount.String(), "height", ctx.BlockHeight(), "error", err)
			continue
		}
		write()
		ctx.EventManager().EmitEvent(sdk.NewEvent(EventTypeFindTopUp,
			sdk.NewAttribute("track", trackName(h.track)),
			sdk.NewAttribute("recipient", h.recipient.String()),
			sdk.NewAttribute("amount", sdk.NewCoin("uaeth", h.amount).String()),
		))
	}
}

// FindTopUpsHeld is how many top-ups are held (zero outside a block).
func (k Keeper) FindTopUpsHeld(ctx sdk.Context) int {
	n := 0
	it := storetypes.KVStorePrefixIterator(ctx.KVStore(k.storeKey), KeyFindTopUpPrefix)
	defer it.Close()
	for ; it.Valid(); it.Next() {
		n++
	}
	return n
}
