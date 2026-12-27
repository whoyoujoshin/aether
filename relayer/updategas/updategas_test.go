package updategas

import (
	"fmt"
	"os"
	"testing"
	"time"

	cmttypes "github.com/cometbft/cometbft/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	ibctesting "github.com/cosmos/ibc-go/v8/testing"
	"github.com/cosmos/ibc-go/v8/testing/mock"
	"github.com/stretchr/testify/require"
)

// chainWith is an in-process chain whose validator set has n validators
// of equal power, all signing.
func chainWith(t *testing.T, coord *ibctesting.Coordinator, id string, n int) *ibctesting.TestChain {
	t.Helper()
	vals := make([]*cmttypes.Validator, 0, n)
	signers := make(map[string]cmttypes.PrivValidator, n)
	for i := 0; i < n; i++ {
		pv := mock.NewPV()
		pub, err := pv.GetPubKey()
		require.NoError(t, err)
		vals = append(vals, cmttypes.NewValidator(pub, 1))
		signers[pub.Address().String()] = pv
	}
	c := ibctesting.NewTestChainWithValSet(t, coord, id, cmttypes.NewValidatorSet(vals), signers)
	coord.Chains[id] = c
	return c
}

type sample struct {
	validators  int
	headerBytes int
	gasUsed     int64
}

// measure makes a chain of n validators and a destination that follows
// it, and returns what one client update on the destination used: the
// update a relayer sends every cycle, from the last trusted height to
// the tip, carrying the followed chain's whole validator set twice (the
// set that signed and the trusted one) and one commit signature each.
func measure(t *testing.T, n int) sample {
	t.Helper()
	coord := &ibctesting.Coordinator{T: t, CurrentTime: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Chains: map[string]*ibctesting.TestChain{}}
	followed := chainWith(t, coord, fmt.Sprintf("followed-%d", n), n)
	dst := chainWith(t, coord, "dst-1", 4)
	path := ibctesting.NewPath(followed, dst)
	coord.SetupClients(path)

	// A few blocks pass on the followed chain between updates.
	for i := 0; i < 3; i++ {
		coord.CommitBlock(followed)
	}
	header, err := dst.ConstructUpdateTMClientHeader(followed, path.EndpointB.ClientID)
	require.NoError(t, err)
	require.Len(t, header.ValidatorSet.Validators, n)
	msg, err := clienttypes.NewMsgUpdateClient(path.EndpointB.ClientID, header, dst.SenderAccount.GetAddress().String())
	require.NoError(t, err)
	res, err := dst.SendMsgs(msg)
	require.NoError(t, err)
	return sample{validators: n, headerBytes: header.Size(), gasUsed: res.GasUsed}
}

// TestClientUpdateGasByValidatorCount reports gas against validator
// count and holds the result to a ceiling well under the relayers'
// default --max-gas. Set UPDATEGAS_REPORT to a path for a CSV.
func TestClientUpdateGasByValidatorCount(t *testing.T) {
	// The in-process chains seat at most 100 validators (staking's
	// default), so larger sets are read off the line: the growth is
	// linear in the header's size.
	counts := []int{1, 4, 6, 10, 20, 60, 100}
	if testing.Short() {
		counts = []int{1, 6, 60}
	}
	var out []sample
	for _, n := range counts {
		s := measure(t, n)
		out = append(out, s)
		t.Logf("validators %3d  header %6d bytes  gas used %8d", s.validators, s.headerBytes, s.gasUsed)
	}
	if p := os.Getenv("UPDATEGAS_REPORT"); p != "" {
		csv := "validators,header_bytes,gas_used\n"
		for _, s := range out {
			csv += fmt.Sprintf("%d,%d,%d\n", s.validators, s.headerBytes, s.gasUsed)
		}
		require.NoError(t, os.WriteFile(p, []byte(csv), 0o644))
	}
	// The relayers sign nothing above 10,000,000 gas by default. One
	// update of the largest set here must leave most of that for the
	// packets it travels with: under a tenth.
	const defaultMaxGas = 10_000_000
	for _, s := range out {
		require.Less(t, s.gasUsed, int64(defaultMaxGas/10), "an update of %d validators", s.validators)
	}
	// Gas grows with the set, linearly through the header's size: the
	// slope between the first and last samples predicts the ones between
	// to within 5%, so sets larger than these can be read off the line.
	first, last := out[0], out[len(out)-1]
	require.Greater(t, last.gasUsed, first.gasUsed)
	slope := float64(last.gasUsed-first.gasUsed) / float64(last.validators-first.validators)
	t.Logf("about %.0f gas per validator; at 150 validators about %.0f, at 180 about %.0f",
		slope, float64(first.gasUsed)+slope*149, float64(first.gasUsed)+slope*179)
	for _, s := range out {
		want := float64(first.gasUsed) + slope*float64(s.validators-first.validators)
		require.InEpsilon(t, want, float64(s.gasUsed), 0.05, "%d validators", s.validators)
	}
}
