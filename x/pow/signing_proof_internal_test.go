package pow

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// aether-1 on launch day: the founder's miner, the only registered one,
// holds all the power with almost none of the work; an outside miner
// with 99.9% of the work registers a key but never runs a node. Each
// boundary it isn't signing it is removed for downtime within the epoch
// while under the removal cap (10%), and the downtime reserve hands its
// power back at the next boundary because its miner kept mining.
func nonSignerBoundaries(t *testing.T, held bool, boundaries int) []float64 {
	t.Helper()
	cands := []seatCandidate{cand("founder", 1), cand("outsider", 999)}
	prev := []seat{{seatAddr("founder"), SeatPowerScale}}
	var shares []float64
	for i := 0; i < boundaries; i++ {
		var h map[string]bool
		if held {
			h = map[string]bool{}
			for _, p := range prev {
				if string(p.Addr) == string(seatAddr("outsider")) {
					h[string(p.Addr)] = true // it signed nothing this epoch
				}
			}
		}
		seats, ok := computeSeatsHeld(cands, prev, 21, true, h)
		require.True(t, ok)
		s := share(seats, "outsider")
		shares = append(shares, s)
		// Not signing: removed for downtime within the epoch only while
		// within the removal cap; either way its power comes back (the
		// reserve, or it was never removed) for the next boundary.
		prev = seats
	}
	return shares
}

// Without signing proof the non-signer passes a third at the fourth
// boundary: the founder alone is then under two thirds, and no block can
// be made again.
func TestSigningProof_WithoutItANonSignerHaltsTheChain(t *testing.T) {
	shares := nonSignerBoundaries(t, false, 4)
	require.InDelta(t, 0.10, shares[0], 0.002)
	require.Less(t, shares[2], 1.0/3)
	require.Greater(t, shares[3], 1.0/3, "past a third while signing nothing: a permanent halt")
}

// With it the non-signer enters through the entry limit and never gets
// past it, however long it keeps mining: the founder keeps over two
// thirds and blocks keep coming.
func TestSigningProof_ANonSignerStaysAtItsEntryShare(t *testing.T) {
	shares := nonSignerBoundaries(t, true, 40)
	for i, s := range shares {
		require.LessOrEqual(t, s, 0.1001, "boundary %d", i)
		require.Less(t, s, 1.0/3)
	}
}

// A miner that runs a node and signs earns power by its work as before,
// ten points of the total a boundary: seats still follow work.
func TestSigningProof_ASignerGrowsAsBefore(t *testing.T) {
	cands := []seatCandidate{cand("founder", 1), cand("outsider", 999)}
	prev := []seat{{seatAddr("founder"), SeatPowerScale}}
	held := map[string]bool{} // everyone signed
	var shares []float64
	for i := 0; i < 8; i++ {
		seats, ok := computeSeatsHeld(cands, prev, 21, true, held)
		require.True(t, ok)
		withoutProof, _ := computeSeats(cands, prev, 21, true)
		require.Equal(t, withoutProof, seats, "boundary %d: no one held, nothing changes", i)
		shares = append(shares, share(seats, "outsider"))
		prev = seats
	}
	require.InDelta(t, 0.10, shares[0], 0.002)
	require.Greater(t, shares[3], 1.0/3)
	require.Greater(t, shares[7], 2.0/3)
}

// A held validator keeps at most its share; the others keep theirs
// between them, so a held share can't creep up as theirs fall.
func TestHoldShares_KeepsTheHeldShareAndTheTotal(t *testing.T) {
	a, b, c := string(seatAddr("a")), string(seatAddr("b")), string(seatAddr("c"))
	order := []sdk.AccAddress{seatAddr("a"), seatAddr("b"), seatAddr("c")}
	current := map[string]int64{a: 20_000_000, b: 50_000_000, c: 30_000_000}
	final := map[string]int64{a: 30_000_000, b: 40_000_000, c: 30_000_000}
	out := holdShares(final, current, order, map[string]bool{a: true})
	require.Equal(t, int64(20_000_000), out[a], "back to its current share")
	require.InDelta(t, 80_000_000, out[b]+out[c], 2, "the rest of the scale, split by their new power")
	require.InDelta(t, 40.0/70.0, float64(out[b])/float64(out[b]+out[c]), 1e-6)

	// A held validator whose power falls keeps the fall.
	out = holdShares(map[string]int64{a: 10_000_000, b: 60_000_000, c: 30_000_000}, current, order, map[string]bool{a: true})
	require.Equal(t, int64(10_000_000), out[a])

	// Everyone held: everyone stays where they are.
	out = holdShares(final, current, order, map[string]bool{a: true, b: true, c: true})
	require.Equal(t, current, out)
}
