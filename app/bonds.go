package app

import (
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"

	"github.com/whoyoujoshin/aether/gates"
)

// Seller bonds, version B (x/escrow/bonds.go, docs/JOBS.md "Bonds"):
// from BondTakeHeight a refund of a hire ("job:" terms) by its arbiter
// takes the hire's amount from the seller's bonds that name that
// arbiter, and pays it to the buyer. Version A bonds (terms naming no
// arbiter) are never taken from.
//
// From the height x/escrow keeps an index of each seller's bonds by the
// arbiters they name, so a refund reads only those (not every escrow the
// seller is party to, which anyone could inflate), and in the first block
// at the height indexes the bonds already open. It adds no store, so the
// height needs no halt and no restart, but that first block writes state:
// a binary without it splits at the height itself, so every node runs
// this binary before then. Rehearsal chains (aether-rc-*) have it from
// block 1; the retired testnet, other devnets and an empty chain ID
// never do.

// BondTakeHeight is the aether-1 height bonds can be taken from
// (chosen 2026-12-19 at tip 233,348 with the
// other agent rules and the key heir: the start of epoch 230, about
// 1:20 PM CST on Fri 2026-12-25 at 5.88 s blocks; abort line 330,600;
// docs/UPGRADE-AGENT-RULES.md). Every node runs a
// binary with it before then.
const BondTakeHeight int64 = 331_200

// bondTakeHeight is what the gate reads, so tests can move it.
var bondTakeHeight = BondTakeHeight

func bondTakeOn(ctx sdk.Context) bool { return gates.AfterLaunch(ctx, bondTakeHeight) }

// jobBoardAddress is every bond's payee: the job board's keyless address
// (jobs.Address, held equal by a test).
func jobBoardAddress() sdk.AccAddress { return address.Module("aether-job-board") }

// BondAddressCompareHeight is the aether-1 height from which a refund
// compares a bond's seller and arbiters with the hire's as addresses, not
// as strings (x/escrow/bonds.go, WithBondAddressCompare): never, until a
// release sets it, and the same height as x/pow's validator-set guard
// (pow.ValidatorSetGuardHeight; a test holds them equal). A refund that
// takes from a bond under one comparison and not the other pays the
// buyer differently, so a binary without it splits at the first such
// refund after the height.
const BondAddressCompareHeight = gates.ConsensusHardeningHeight

// bondAddressCompareHeight is what the gate reads, so tests can move it.
var bondAddressCompareHeight = BondAddressCompareHeight

func bondAddressCompareOn(ctx sdk.Context) bool {
	return gates.Hardening(ctx, bondAddressCompareHeight)
}
