package main

import "testing"

// ARB-1, the dust-bond side: an arbiter's refund walks the seller's bonds
// that name it, about 28,500 gas each (measured with the real bank), and
// a seller may hold 200 open escrows. Bonds opened between the simulation
// and the refund's block aren't in the simulated gas, so a refund's limit
// must cover them.
func TestAudit3_RefundGasCoversBondsOpenedAfterSimulation(t *testing.T) {
	const perBond, maxBonds = 28_500, 200 // x/escrow MaxOpenPerPayer
	// Simulated gas for a refund that saw 0, 1, 10 and 200 bonds.
	for _, simulated := range []uint64{60_000, 90_000, 345_000, 5_760_000} {
		got := settleGasLimit(simulated, false)
		// The worst case: every escrow the seller may hold becomes a bond
		// naming this arbiter after the simulation.
		if need := simulated + perBond*maxBonds; got < need {
			t.Errorf("a refund simulated at %d gas is signed with a limit of %d; %d bonds opened after the simulation need %d", simulated, got, maxBonds, need)
		}
		if got > maxSettleGas {
			t.Errorf("limit %d over the cap %d", got, maxSettleGas)
		}
	}
	// The simulation itself must have room for a seller with a full set
	// of bonds, or no refund of that seller's hires could be signed at all.
	if need := uint64(100_000 + perBond*maxBonds); probeGas < need {
		t.Errorf("the simulation's gas limit is %d; a refund walking %d bonds needs about %d, so it could never be simulated", probeGas, maxBonds, need)
	}
	// A release takes no bonds: no extra.
	if got := settleGasLimit(60_000, true); got != 60_000*13/10+20_000 {
		t.Errorf("a release's limit changed: %d", got)
	}
	// The cap holds for absurd simulations, and is never under the
	// simulated use.
	if got := settleGasLimit(maxSettleGas*2, false); got < maxSettleGas*2 {
		t.Errorf("limit %d under the simulated use", got)
	}
}
