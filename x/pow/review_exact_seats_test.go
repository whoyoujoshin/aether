package pow

import (
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

func reviewAddr(i byte) sdk.AccAddress { return sdk.AccAddress([]byte{i, 1, 2, 3}) }

// REVIEW FINDING 3: exactSeats' stated purpose is that a newcomer entering
// at the entry limit stays at or under it, so the downtime removal cap
// (the same fraction of the total, mayRemoveForDowntime) can remove it if
// it never signs. When every incumbent is held back by the signing proof
// (each signed under 90% of the epoch, or no block was counted), the
// newcomer is the only seat holdShares scales up, and it takes the
// incumbents' rounding: it enters at 10,000,003 of exactly 100,000,000,
// which is over the cap, so it can't be removed for downtime in its
// first epoch. (computeSeatsHeld already gives it 10,000,003; before the
// exact totals the total was short too. Now the total is exact and the
// newcomer still isn't.)
func TestReview_ExactSeats_NewcomerStaysWithinTheRemovalCap(t *testing.T) {
	cands := []seatCandidate{
		{Addr: reviewAddr(0), Work: math.NewInt(198632), Eligible: true},
		{Addr: reviewAddr(1), Work: math.NewInt(472814), Eligible: true},
		{Addr: reviewAddr(2), Work: math.NewInt(288785), Eligible: true}, // the newcomer
		{Addr: reviewAddr(3), Work: math.NewInt(273560), Eligible: true},
		{Addr: reviewAddr(5), Work: math.NewInt(131131), Eligible: true},
	}
	prev := []seat{
		{Addr: reviewAddr(0), Power: 15786061},
		{Addr: reviewAddr(1), Power: 20466656},
		{Addr: reviewAddr(3), Power: 24766736},
		{Addr: reviewAddr(5), Power: 38980547},
	}
	held := map[string]bool{}
	for _, p := range prev {
		held[string(p.Addr)] = true // none of them proved it signs this epoch
	}
	out, ok := computeSeatsExact(cands, prev, 21, true, held, true)
	require.True(t, ok)
	total, newcomer := int64(0), int64(0)
	for _, s := range out {
		total += s.Power
		if s.Addr.Equals(reviewAddr(2)) {
			newcomer = s.Power
		}
	}
	require.Equal(t, SeatPowerScale, total)
	t.Logf("newcomer enters with %d of %d", newcomer, total)
	// mayRemoveForDowntime's own test, with nothing removed yet this epoch.
	require.LessOrEqual(t, newcomer*10_000, total*SeatEntryLimitBps,
		"a newcomer enters over the downtime removal cap: if it never signs it can't be removed in its first epoch")
}

// REVIEW FINDING 4: when the cut to topK drops seats, exactSeats gives
// everything they held to the incumbents that aren't held back, alone.
// With most incumbents held back that is one validator: here it goes
// from 14.97% to 50.42% of the power at one boundary, past a third and
// past a half, where the rule's whole point is that power moves at most
// SeatEntryLimitBps (10%) of the total per epoch. Without exact totals
// the same boundary left it at 13,637,405 of 63,216,650 (21.6%).
//
// It needs more seats than topK, so it is latent on aether-1 today (6
// validators, top_k_size 21), and reachable once the set is full or
// governance lowers top_k_size (4 is allowed).
func TestReview_ExactSeats_TopKCutDoesNotHandOneValidatorAThird(t *testing.T) {
	work := map[byte]int64{0: 419257, 1: 59532, 2: 733616, 3: 573067, 5: 241203, 6: 764817, 8: 567729}
	var cands []seatCandidate
	for _, i := range []byte{0, 1, 2, 3, 5, 6, 8} {
		cands = append(cands, seatCandidate{Addr: reviewAddr(i), Work: math.NewInt(work[i]), Eligible: true})
	}
	prev := []seat{
		{Addr: reviewAddr(1), Power: 15044117},
		{Addr: reviewAddr(3), Power: 14376518},
		{Addr: reviewAddr(4), Power: 19751232},
		{Addr: reviewAddr(5), Power: 14967274},
		{Addr: reviewAddr(6), Power: 18528474},
		{Addr: reviewAddr(7), Power: 14427722},
		{Addr: reviewAddr(8), Power: 2904663},
	}
	prevTotal := int64(0)
	before := map[string]int64{}
	for _, p := range prev {
		prevTotal += p.Power
		before[string(p.Addr)] = p.Power
	}
	require.Equal(t, SeatPowerScale, prevTotal)
	held := map[string]bool{string(reviewAddr(1)): true, string(reviewAddr(3)): true, string(reviewAddr(4)): true, string(reviewAddr(6)): true}

	out, ok := computeSeatsExact(cands, prev, 4, true, held, true)
	require.True(t, ok)
	limit := SeatPowerScale * SeatEntryLimitBps / 10_000
	for _, s := range out {
		t.Logf("%x: %d -> %d", []byte(s.Addr), before[string(s.Addr)], s.Power)
		require.LessOrEqual(t, s.Power-before[string(s.Addr)], 2*limit,
			"validator %x gained %d of %d in one boundary (the rule's step is %d)", []byte(s.Addr), s.Power-before[string(s.Addr)], SeatPowerScale, limit)
	}
}
