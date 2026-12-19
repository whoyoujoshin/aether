package app

import (
	"math"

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
// It writes state only in blocks where an arbiter refunds a hire with
// such a bond, and adds no store, so the height needs no halt and no
// restart. A binary without it agrees on every block until the first
// such refund at or after the height, where it splits: every node runs
// this binary before then. Rehearsal chains (aether-rc-*) have it from
// block 1; the retired testnet, other devnets and an empty chain ID
// never do.

// BondTakeHeight is the aether-1 height bonds can be taken from. It is
// unset on purpose: math.MaxInt64 keeps the rule off on mainnet until a
// height is chosen with the rest of its release. Pick it only after
// every node has this binary, with an abort line before it, and record
// the date, the tip and the abort line here the way RecipientGuardHeight
// does.
const BondTakeHeight int64 = math.MaxInt64

// bondTakeHeight is what the gate reads, so tests can move it.
var bondTakeHeight = BondTakeHeight

func bondTakeOn(ctx sdk.Context) bool { return gates.AfterLaunch(ctx, bondTakeHeight) }

// jobBoardAddress is every bond's payee: the job board's keyless address
// (jobs.Address, held equal by a test).
func jobBoardAddress() sdk.AccAddress { return address.Module("aether-job-board") }
