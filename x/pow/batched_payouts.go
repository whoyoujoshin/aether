package pow

import (
	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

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

// PayoutBatchHeight is the aether-1 height payouts are batched from
// (chosen 2026-12-19 at tip 233,348 with the
// other agent rules and the key heir: the start of epoch 230, about
// 1:20 PM CST on Fri 2026-12-25 at 5.88 s blocks; abort line 330,600;
// docs/UPGRADE-AGENT-RULES.md). Every node runs a
// binary with it before then.
const PayoutBatchHeight int64 = 331_200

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

// EventTypePayout records, in the transaction that earned it, a payout
// owed to recipient and paid by this block's EndBlock. The bank transfer
// itself happens in EndBlock, where a transaction search can't find it,
// so wallets find the payout by this event (wallet.historyLine). It has
// the attributes of a bank transfer: sender (pow's module account),
// recipient and amount.
//
// An event is not part of the app hash or of CometBFT's results hash
// (only a transaction's code, data and gas are), and emitting one costs
// no gas, so a node with this and one without agree on every block.
const EventTypePayout = "pow_payout"

func (k Keeper) addOwed(ctx sdk.Context, addr sdk.AccAddress, amount math.Int) {
	bz, _ := k.GetOwed(ctx, addr).Add(amount).Marshal()
	ctx.KVStore(k.storeKey).Set(owedKey(addr), bz)
	ctx.EventManager().EmitEvent(sdk.NewEvent(EventTypePayout,
		sdk.NewAttribute("sender", authtypes.NewModuleAddress(ModuleName).String()),
		sdk.NewAttribute("recipient", addr.String()),
		sdk.NewAttribute("amount", sdk.NewCoin("uaeth", amount).String()),
	))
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
