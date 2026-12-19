package main

import (
	"context"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"testing"

	"github.com/stretchr/testify/require"
)

// An arbiter refunding a hire whose seller has bonds naming it pays the
// buyer from them too (x/escrow/bonds.go). refund_escrow refuses unless
// the job board shows the seller agreed to the hire: it is the job's
// hire, the seller offered on the job, and the hire isn't above the
// offer. A made-up hire, or one over the offer, needs confirmBondTake.
func TestRefundEscrow_ArbiterChecksTheBoardBeforeABondPays(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL, prevChain := jobBoardURL, chainID
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	chainID = "aether-rc-dev" // the bond rule is on from block 1
	t.Cleanup(func() { jobBoardURL, chainID = prevURL, prevChain })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	arbiter := as(t, dir, "arbiter")

	as(t, dir, "buyer")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "Translate", Description: "Into Spanish.", IdempotencyKey: "tr", WaitSeconds: 1})
	require.NoError(t, err)
	_, posted2, err := toolPostJob(ctx, nil, postJobInput{Title: "Summarize", Description: "One page.", IdempotencyKey: "sum", WaitSeconds: 1})
	require.NoError(t, err)

	as(t, dir, "seller")
	_, bond, err := toolPostBond(ctx, nil, postBondInput{Amount: "1 AETH", Arbiters: []string{arbiter}, IdempotencyKey: "bond", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, bond.Status, bond.Message)
	for _, id := range []string{posted.JobID, posted2.JobID} {
		_, offered, err := toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: id, Price: "0.15 AETH"})
		require.NoError(t, err)
		require.Equal(t, statusConfirmed, offered.Status)
	}

	as(t, dir, "buyer")
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, Amount: "0.1 AETH", ExpiresIn: "24h", OnExpiry: "release", Arbiter: arbiter, IdempotencyKey: "h1", WaitSeconds: 1})
	require.NoError(t, err)
	_, over, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted2.JobID, Seller: seller, Amount: "0.5 AETH", ExpiresIn: "24h", OnExpiry: "release", Arbiter: arbiter, IdempotencyKey: "h2", WaitSeconds: 1})
	require.NoError(t, err)
	// A second escrow with the first job's terms: not the job's hire.
	_, fake, err := toolCreateEscrow(ctx, nil, createEscrowInput{Payee: seller, Amount: "0.1 AETH", ExpiresIn: "24h", OnExpiry: "release", Arbiter: arbiter, Terms: "job:" + posted.JobID, IdempotencyKey: "fake", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, fake.Status, fake.Message)

	as(t, dir, "arbiter")
	_, _, err = toolRefundEscrow(ctx, nil, settleEscrowInput{ID: fake.EscrowID, WaitSeconds: 1})
	requireCode(t, err, codeBondTakeUnchecked)
	require.Contains(t, err.Error(), "isn't job")
	_, _, err = toolRefundEscrow(ctx, nil, settleEscrowInput{ID: over.Escrow.EscrowID, WaitSeconds: 1})
	requireCode(t, err, codeBondTakeUnchecked)
	require.Contains(t, err.Error(), "more than the seller's offer")

	// The real hire, within the offer: refunded, and the answer says the
	// bond pays the buyer too.
	_, out, err := toolRefundEscrow(ctx, nil, settleEscrowInput{ID: hired.Escrow.EscrowID, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusRefunded, out.Status, out.Message)
	require.Contains(t, out.Message, "bonds that name you")
	last := f.broadcasts[len(f.broadcasts)-1]
	require.EqualValues(t, agentTxGas+bondTakeGas, decodeTx(t, last).(sdk.FeeTx).GetGas(), "gas for the one bond naming the arbiter")

	// An arbiter that has checked the seller agreed may still refund.
	_, out, err = toolRefundEscrow(ctx, nil, settleEscrowInput{ID: fake.EscrowID, ConfirmBondTake: true, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusRefunded, out.Status, out.Message)

	// Before the rule's height on aether-1 a refund takes nothing: no check.
	chainID = "aether-1"
	_, out, err = toolRefundEscrow(ctx, nil, settleEscrowInput{ID: over.Escrow.EscrowID, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusRefunded, out.Status, out.Message)
	require.Empty(t, out.Message)
}
