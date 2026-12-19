package pow

import (
	stdmath "math"

	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

// Batched payouts: from PayoutBatchHeight the part of a reward above a
// validator's bond floor (escrowReward) is owed in the store instead of
// sent at once, and EndBlock pays each validator what it is owed in the
// block with one bank send.
//
// Why: a find pays a share of its reward to every active validator, each
// with its own bank send (about 35,000 gas), inside the find's own
// transaction. With six validators a find already needed about 400,000
// gas (found 2026-12-17), and it would pass the 1,000,000 fee-free
// ceiling (app/mining_fee.go) at about 21, the seat rule's limit: past
// that every find fails and miners can't earn seats. Owing a share is a
// store write; the sends move to EndBlock, which no transaction pays for.
// Every validator is still paid in the same block as before.
//
// It writes state (the owed entries, cleared by the block's own EndBlock)
// from the height, so a binary without it splits at the first reward
// above a floor at or after the height: every node runs this binary
// before then. Rehearsal chains (aether-rc-*) have it from block 1; the
// retired testnet, other devnets and an empty chain ID never do.

// PayoutBatchHeight is the aether-1 height payouts are batched from. It
// is unset on purpose: math.MaxInt64 keeps it off on mainnet until its
// release picks a height. Record the date, the tip and the abort line
// here when one is chosen, as NilSignedHeight does.
const PayoutBatchHeight int64 = stdmath.MaxInt64

// payoutBatchHeight is what the gate reads, so tests can move it.
var payoutBatchHeight = PayoutBatchHeight

// SetPayoutBatchHeightForTest moves the gate and returns a function that
// puts it back.
func SetPayoutBatchHeightForTest(h int64) (restore func()) {
	orig := payoutBatchHeight
	payoutBatchHeight = h
	return func() { payoutBatchHeight = orig }
}

func payoutsBatched(ctx sdk.Context) bool { return gates.AfterLaunch(ctx, payoutBatchHeight) }

// KeyOwedPrefix: payee address -> uaeth owed to it this block (math.Int).
var KeyOwedPrefix = []byte("owed/")

func owedKey(addr sdk.AccAddress) []byte {
	return append(append([]byte{}, KeyOwedPrefix...), addr.Bytes()...)
}

// GetOwed is what addr is owed this block.
func (k Keeper) GetOwed(ctx sdk.Context, addr sdk.AccAddress) math.Int {
	bz := ctx.KVStore(k.storeKey).Get(owedKey(addr))
	if bz == nil {
		return math.ZeroInt()
	}
	var amount math.Int
	if err := amount.Unmarshal(bz); err != nil {
		return math.ZeroInt()
	}
	return amount
}

func (k Keeper) addOwed(ctx sdk.Context, addr sdk.AccAddress, amount math.Int) {
	bz, _ := k.GetOwed(ctx, addr).Add(amount).Marshal()
	ctx.KVStore(k.storeKey).Set(owedKey(addr), bz)
}

// OwedTotal is everything owed this block (the pow module holds it).
func (k Keeper) OwedTotal(ctx sdk.Context) math.Int {
	total := math.ZeroInt()
	it := storetypes.KVStorePrefixIterator(ctx.KVStore(k.storeKey), KeyOwedPrefix)
	defer it.Close()
	for ; it.Valid(); it.Next() {
		var amount math.Int
		if err := amount.Unmarshal(it.Value()); err == nil {
			total = total.Add(amount)
		}
	}
	return total
}

// PayOwed pays every payee what it is owed, one send each, and clears
// the entries. A send that fails is escrowed instead, as escrowReward
// did when it paid at once.
func (k Keeper) PayOwed(ctx sdk.Context) {
	store := ctx.KVStore(k.storeKey)
	type owed struct {
		addr   sdk.AccAddress
		amount math.Int
	}
	var all []owed
	it := storetypes.KVStorePrefixIterator(store, KeyOwedPrefix)
	for ; it.Valid(); it.Next() {
		var amount math.Int
		if err := amount.Unmarshal(it.Value()); err != nil {
			continue
		}
		all = append(all, owed{sdk.AccAddress(append([]byte{}, it.Key()[len(KeyOwedPrefix):]...)), amount})
	}
	it.Close()
	for _, o := range all {
		store.Delete(owedKey(o.addr))
		if !o.amount.IsPositive() {
			continue
		}
		if err := k.bankKeeper.SendCoinsFromModuleToAccount(ctx, ModuleName, o.addr, sdk.NewCoins(sdk.NewCoin("uaeth", o.amount))); err != nil {
			k.logger.Error("failed to pay a validator's reward above the bond floor; escrowed it", "validator", o.addr.String(), "error", err)
			k.AddEscrow(ctx, o.addr, o.amount)
		}
	}
}
