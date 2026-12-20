package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

// A seller's bond is an escrow to the board's keyless address that comes
// back only at its deadline; get_job shows it beside the seller's record.
func TestPostBond_ShowsOnGetJob(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()

	as(t, dir, "buyer")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "Translate", Description: "Into Spanish.", IdempotencyKey: "tr", WaitSeconds: 1})
	require.NoError(t, err)

	seller := as(t, dir, "seller")
	for _, bad := range []postBondInput{
		{Amount: "0.5 AETH", LockFor: "24h", IdempotencyKey: "b"},   // under a week
		{Amount: "0.5 AETH", LockFor: "9000h", IdempotencyKey: "b"}, // over a year
		{Amount: "0.5", IdempotencyKey: "b"},                        // no unit
	} {
		_, _, err := toolPostBond(ctx, nil, bad)
		require.Error(t, err, "%+v", bad)
	}

	_, bond, err := toolPostBond(ctx, nil, postBondInput{Amount: "0.5 AETH", IdempotencyKey: "first", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, bond.Status, bond.Message)
	require.NotNil(t, bond.Bond)
	require.Equal(t, "0.5 AETH", bond.Bond.Bonded)

	// On chain it's an escrow to the board, refunding at a deadline 30 days
	// out, with the seller's bond terms and no arbiter.
	var created = f.created[len(f.created)-1]
	require.Equal(t, seller, created.Payer)
	require.Equal(t, jobs.Address(), created.Payee)
	require.Equal(t, "", created.Arbiter)
	require.Equal(t, "ON_EXPIRY_REFUND", created.OnExpiry)
	require.Equal(t, jobs.BondTerms(seller), created.Terms)
	require.True(t, jobs.IsBond(created))

	// The same key never locks twice.
	_, again, err := toolPostBond(ctx, nil, postBondInput{Amount: "0.5 AETH", IdempotencyKey: "first", WaitSeconds: 1})
	require.NoError(t, err)
	require.True(t, again.Replayed)
	require.Equal(t, bond.EscrowID, again.EscrowID)

	_, offered, err := toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.15 AETH"})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, offered.Status)

	as(t, dir, "buyer")
	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Contains(t, job.SellerBonds, seller)
	require.Equal(t, "0.5 AETH", job.SellerBonds[seller].Bonded)
	require.Len(t, job.SellerBonds[seller].Bonds, 1)
	require.Empty(t, job.SellerBondsTaken, "no arbiter has taken from it")

	// Once an arbiter's refund takes from it, buyers see the take.
	f.takes = []wallet.BondTake{{BondID: bond.EscrowID, HireID: 99, Seller: seller, Buyer: "aether1buyer", Arbiter: "aether1arb", Amount: "200000uaeth", TxHash: "T", Height: 7}}
	_, job, err = toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Contains(t, job.SellerBondsTaken, seller)
	require.Equal(t, 1, job.SellerBondsTaken[seller].Times)
	require.Equal(t, "0.2 AETH", job.SellerBondsTaken[seller].Taken)
}
