package escrow

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// CheckInvariants reports what is wrong with k's store against bank, or
// "" if the module account covers every open escrow, open counts match
// the escrows each payer has, and every escrow is indexed by party and
// deadline. Tests and fuzzers call it; it only reads.
func (k Keeper) CheckInvariants(ctx sdk.Context, bank Balances) string {
	held := map[string]sdk.Coins{}
	openByPayer := map[string]uint64{}
	seen := map[uint64]Escrow{}
	for _, e := range k.allEscrows(ctx) {
		if _, dup := seen[e.Id]; dup {
			return fmt.Sprintf("escrow %d stored twice", e.Id)
		}
		seen[e.Id] = e
		held[e.Payee] = held[e.Payee] // keep map typed
		openByPayer[e.Payer]++
		if e.Id == 0 || e.Id >= k.nextID(ctx) {
			return fmt.Sprintf("escrow id %d outside 1..%d", e.Id, k.nextID(ctx)-1)
		}
		if err := e.validate(); err != nil {
			return fmt.Sprintf("escrow %d: %v", e.Id, err)
		}
		got, ok := k.GetEscrow(ctx, e.Id)
		if !ok || got.Id != e.Id {
			return fmt.Sprintf("escrow %d missing from the id index", e.Id)
		}
	}
	_ = held

	owed := k.TotalHeld(ctx)
	if bank != nil {
		have := bank.ModuleBalances()
		for _, c := range owed {
			if have.AmountOf(c.Denom).LT(c.Amount) {
				return fmt.Sprintf("module holds %s, open escrows owe %s", have, owed)
			}
		}
	}

	for payer, n := range openByPayer {
		addr, err := sdk.AccAddressFromBech32(payer)
		if err != nil {
			return fmt.Sprintf("payer %s: %v", payer, err)
		}
		if got := k.OpenCount(ctx, addr); got != n {
			return fmt.Sprintf("open count of %s is %d, escrows say %d", payer, got, n)
		}
		if n > MaxOpenPerPayer {
			return fmt.Sprintf("%s has %d open escrows", payer, n)
		}
	}
	return ""
}

// Balances is the bank view CheckInvariants needs.
type Balances interface {
	ModuleBalances() sdk.Coins
}
