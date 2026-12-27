package pow

import (
	"encoding/hex"
	"strconv"
	"strings"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// Halt recovery (docs/HALT-RECOVERY.md).
//
// CometBFT needs validators holding more than two-thirds of the voting
// power to make a block. When validators over a third are offline the
// chain stops, and nothing inside the chain can fix it: every rule runs
// in a block, and the validator set for the next block was fixed before
// the halt. The way out, agreed by the operators of the validators still
// online, is two changes made by every node:
//
//  1. With the node stopped, `aetherd rescue-drop-validators` rewrites
//     CometBFT's stored validator set for the next block without the
//     offline validators, so the ones online hold all of it.
//  2. The binary they restart on carries a rescue for that chain and
//     height: at that block, before anything else in EndBlock, x/pow
//     drops the same validators from its active set. CometBFT no longer
//     has them, so no validator update is sent. Without this the next
//     epoch boundary would seat them again at their old power and the
//     chain would stop again; with it they can come back only as a
//     newcomer does, at up to 10% a boundary while their nodes sign.
//
// A node that doesn't make both changes disagrees from that block on.
//
// The validators still online had voted at the rescue height before the
// halt (prevotes for the old proposer's block), and their signers refuse
// to vote again there for a different one, so blocks can't resume until
// each rewinds its last-signed state to the halt height
// (rescue-drop-validators --reset-sign-state). The old votes still exist
// on other nodes, and a pair of them would be evidence of double-signing:
// the rescue binary doesn't punish evidence at the rescue height.

type rescue struct {
	chainID string
	height  int64
	drop    [][]byte // consensus addresses
}

// rescueSpec is the rescue this binary carries, as
// "<chain-id>:<height>:<consensus address hex>[,<consensus address hex>...]",
// or "" for none. A release for a real halt sets it in source; a
// rehearsal sets it with -ldflags "-X github.com/whoyoujoshin/aether/x/pow.rescueSpec=...".
var rescueSpec = ""

// parseRescue reads a rescue spec; ok is false for "" or anything malformed.
func parseRescue(spec string) (rescue, bool) {
	parts := strings.Split(spec, ":")
	if len(parts) != 3 || parts[0] == "" {
		return rescue{}, false
	}
	h, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || h < 2 {
		return rescue{}, false
	}
	r := rescue{chainID: parts[0], height: h}
	for _, a := range strings.Split(parts[2], ",") {
		bz, err := hex.DecodeString(strings.TrimSpace(a))
		if err != nil || len(bz) != 20 {
			return rescue{}, false
		}
		r.drop = append(r.drop, bz)
	}
	return r, len(r.drop) > 0
}

// applyRescue drops the rescue's validators from the active set at its
// chain and height. It sends no validator update: the operators have
// already removed them from CometBFT's set (rescue-drop-validators).
func (k Keeper) applyRescue(ctx sdk.Context) {
	r, ok := parseRescue(rescueSpec)
	if !ok || ctx.ChainID() != r.chainID || ctx.BlockHeight() != r.height {
		return
	}
	for _, cons := range r.drop {
		miner, ok := k.GetMinerByConsensusAddr(ctx, cons)
		if !ok {
			k.logger.Error("halt rescue: no miner for consensus address; nothing dropped", "consensus", strings.ToUpper(hex.EncodeToString(cons)))
			continue
		}
		k.RemoveActiveValidator(ctx, miner)
		k.forgetCometKey(ctx, miner) // the operators took it out of CometBFT's set themselves
		ctx.EventManager().EmitEvent(sdk.NewEvent("halt_rescue_dropped",
			sdk.NewAttribute("consensus", strings.ToUpper(hex.EncodeToString(cons))),
			sdk.NewAttribute("miner", miner.String()),
		))
		k.logger.Info("halt rescue: dropped a validator from the active set", "consensus", strings.ToUpper(hex.EncodeToString(cons)), "miner", miner.String())
	}
}

// rescueForgives reports whether evidence from evidenceHeight is the
// rescue's own re-vote: on the rescue's chain, at its height.
func rescueForgives(ctx sdk.Context, evidenceHeight int64) bool {
	r, ok := parseRescue(rescueSpec)
	return ok && ctx.ChainID() == r.chainID && evidenceHeight == r.height
}
