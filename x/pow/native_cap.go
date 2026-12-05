package pow

import (
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

// The native track's difficulty cap (docs/UPGRADE-NATIVE-CAP.md).
//
// aether-1's genesis caps native difficulty at max_difficulty,
// 100,000,000: about 1.67 MH/s at one find a minute. Native hash passed a
// third of that within a day of launch, and the cap can't move by a
// param change while the spread lock holds. Past it, finds come faster
// than one a minute (up to one a block, since one native find is accepted
// per block) and each pays a full reward, so issuance would run up to
// about twelve times the schedule at 5-second blocks.
//
// From NativeCapRaiseHeight the native track's cap is
// NativeMaxDifficulty, as the AuxPoW track's has always been
// (AuxMaxDifficulty). Nothing is written to state: the stored
// max_difficulty stays, and a binary without this change agrees on every
// block until the retarget would take difficulty past 100,000,000 at or
// after the height, where it splits.

// NativeCapRaiseHeight is the aether-1 height the raise applies from.
// Rehearsal chains (aether-rc-*) have it from block 1; the retired
// testnet and other devnets never do.
const NativeCapRaiseHeight int64 = 20_880

// NativeMaxDifficulty is the native track's cap from NativeCapRaiseHeight.
const NativeMaxDifficulty int64 = 1 << 62

// NativeMaxDifficultyAt is the native track's cap in ctx's block.
func (k Keeper) NativeMaxDifficultyAt(ctx sdk.Context) math.Int {
	if gates.AfterLaunch(ctx, NativeCapRaiseHeight) {
		return math.NewInt(NativeMaxDifficulty)
	}
	return k.GetMaxDifficulty(ctx)
}
