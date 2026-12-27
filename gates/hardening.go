package gates

import (
	"strconv"
	"strings"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// ConsensusHardeningHeight is the one aether-1 height of the consensus
// hardening release (docs/UPGRADE-CONSENSUS-HARDENING.md). Every rule of
// that release reads it through its own named constant, each defined as
// this one, so a release sets the height in one place and a test in app
// (TestConsensusHardening_OneHeight) holds them equal:
//
//   - pow.ValidatorSetGuardHeight: exact seat totals, the record of
//     consensus keys holding power and its backstop, and the only active
//     validator may not change its key (x/pow/set_guard.go);
//   - app.BondAddressCompareHeight: a bond's seller and arbiters are
//     compared as addresses (x/escrow/bonds.go);
//   - accountauth.RecoverKeyAloneHeight: a recovered account signs nothing
//     else in its recovery's transaction (x/accountauth/recover_alone.go);
//   - accountauth.KeyChangeDropsPendingHeight: a rotation that applies
//     drops the old key's pending recovery-set change
//     (x/accountauth/stale_pending.go);
//   - governance.ProposalQueueHeight: the index of open proposals, the
//     first-deposit floor and the size limits (x/governance/types.go);
//   - pow.ParamBoundsHeight: upper bounds on x/pow's MsgUpdateParams
//     (x/pow/msg_server.go);
//   - app.EscrowLookupHeight: the recipient guard finds a transfer
//     channel's escrow address in an index instead of reading every
//     channel (app/escrow_lookup.go).
//
// 521,280 (epoch 362), chosen by Joshua on 2026-12-27: about 11:30 AM CST
// on Thursday 2027-01-07 at 5.86 s blocks; abort line 520,680.
// Each rule reads it through Hardening (AfterLaunch, but for a
// rehearsal build: see rehearsalHardeningHeight), so on rehearsal chains
// (aether-rc-*) all of them apply from block 1, and on the retired
// testnet, other devnets and an empty chain ID none ever does.
const ConsensusHardeningHeight int64 = 521_280

// rehearsalHardeningHeight moves the consensus hardening release's rules
// on rehearsal chains (aether-rc-*) from block 1 to this height, so that
// a devnet can cross the height the way aether-1 will: nodes on the
// previous release and nodes on this one agree below it and part at it
// (scripts/rc/hardening-crossing.sh). It is empty in every release and
// set only by a rehearsal's own build, with
//
//	-ldflags "-X github.com/whoyoujoshin/aether/gates.rehearsalHardeningHeight=60"
//
// as x/pow's rescueSpec is. It never applies on aether-1, whose height
// is the constant above, nor on any other chain.
var rehearsalHardeningHeight = ""

// rehearsalHeight is rehearsalHardeningHeight as a height: 0 when unset.
// A value that isn't a positive height stops the binary at once rather
// than run a rehearsal on rules nobody asked for.
var rehearsalHeight = func() int64 {
	if rehearsalHardeningHeight == "" {
		return 0
	}
	h, err := strconv.ParseInt(rehearsalHardeningHeight, 10, 64)
	if err != nil || h < 1 {
		panic("gates: rehearsalHardeningHeight must be a positive block height, got " + strconv.Quote(rehearsalHardeningHeight))
	}
	return h
}()

// Hardening reports whether a rule of the consensus hardening release
// applies to ctx's block: AfterLaunch(ctx, mainnetHeight), except that a
// rehearsal build (rehearsalHardeningHeight) applies it on rehearsal
// chains from its own height instead of from block 1.
func Hardening(ctx sdk.Context, mainnetHeight int64) bool {
	return HardeningAt(ctx.ChainID(), ctx.BlockHeight(), mainnetHeight)
}

// HardeningAt is Hardening for a block named by chain ID and height.
func HardeningAt(chainID string, height, mainnetHeight int64) bool {
	if rehearsalHeight > 0 && strings.HasPrefix(chainID, RehearsalPrefix) {
		return height >= rehearsalHeight
	}
	return AfterLaunchAt(chainID, height, mainnetHeight)
}
