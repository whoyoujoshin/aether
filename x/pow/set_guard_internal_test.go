package pow

import (
	"fmt"
	"math/rand"
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// AUDIT-4: a newcomer entering at the entry limit must be within the
// downtime removal cap, which is the same fraction of the total. Rounded
// down share by share the total came out short of SeatPowerScale, so the
// newcomer's exact 10,000,000 was over a tenth of it.
func TestExactSeats_EntrantAtTheLimitIsWithinTheRemovalCap(t *testing.T) {
	a, b, c, n := sdk.AccAddress("audit_val_a_________"), sdk.AccAddress("audit_val_b_________"), sdk.AccAddress("audit_val_c_________"), sdk.AccAddress("audit_newcomer______")
	prev := []seat{{a, 41_000_001}, {b, 33_333_333}, {c, 25_666_666}}
	cands := []seatCandidate{
		{Addr: a, Work: math.NewInt(410), Eligible: true}, {Addr: b, Work: math.NewInt(333), Eligible: true},
		{Addr: c, Work: math.NewInt(257), Eligible: true}, {Addr: n, Work: math.NewInt(3000), Eligible: true},
	}
	sums := func(seats []seat) (total, newcomer int64) {
		for _, s := range seats {
			total += s.Power
			if s.Addr.Equals(n) {
				newcomer = s.Power
			}
		}
		return
	}

	// Before the height: the audit's finding, unchanged.
	old, ok := computeSeatsHeld(cands, prev, 21, true, nil)
	require.True(t, ok)
	total, newcomer := sums(old)
	require.Less(t, total, SeatPowerScale)
	require.Greater(t, newcomer*10_000, total*SeatEntryLimitBps, "the finding: the entrant is just over the cap")

	seats, ok := computeSeatsExact(cands, prev, 21, true, nil, true)
	require.True(t, ok)
	total, newcomer = sums(seats)
	require.Equal(t, SeatPowerScale, total, "the powers add up to the scale exactly")
	require.LessOrEqual(t, newcomer*10_000, total*SeatEntryLimitBps,
		"a validator that entered at the entry limit must be within the downtime removal cap")
	// Nobody but the units' takers moved, and they by a few units.
	for i, s := range seats {
		require.True(t, s.Addr.Equals(old[i].Addr), "the same seats in the same order")
		require.LessOrEqual(t, s.Power-old[i].Power, SeatPowerScale-sumPower(old))
		require.GreaterOrEqual(t, s.Power, old[i].Power)
	}
}

func sumPower(seats []seat) (n int64) {
	for _, s := range seats {
		n += s.Power
	}
	return
}

// Random boundaries, chained (each one's seats are the next one's prev):
// exact totals every time, a newcomer never over the entry limit, a held
// validator never above its share, and the result still in power order.
func TestExactSeats_RandomBoundaries(t *testing.T) {
	rng := rand.New(rand.NewSource(20261225))
	addr := func(i int) sdk.AccAddress { return sdk.AccAddress(fmt.Sprintf("exact_seat_miner_%03d", i)) }
	for trial := 0; trial < 400; trial++ {
		var prev []seat
		for epoch := 0; epoch < 12; epoch++ {
			n := 1 + rng.Intn(30)
			var cands []seatCandidate
			for i := 0; i < n; i++ {
				if rng.Intn(4) == 0 {
					continue
				}
				cands = append(cands, seatCandidate{Addr: addr(i), Work: math.NewInt(1 + rng.Int63n(1_000_000_000)), Eligible: rng.Intn(10) != 0})
			}
			held := map[string]bool{}
			inPrev := map[string]int64{}
			for _, p := range prev {
				inPrev[string(p.Addr)] = p.Power
				if rng.Intn(5) == 0 {
					held[string(p.Addr)] = true
				}
			}
			topK := int64(21)
			if rng.Intn(6) == 0 {
				topK = int64(1 + rng.Intn(6))
			}
			old, okOld := computeSeatsHeld(cands, prev, topK, true, held)
			seats, ok := computeSeatsExact(cands, prev, topK, true, held, true)
			require.Equal(t, okOld, ok)
			// With the gate off the rule is the one it was, seat for seat.
			off, okOff := computeSeatsExact(cands, prev, topK, true, held, false)
			require.Equal(t, okOld, okOff)
			require.Equal(t, old, off)
			if !ok {
				continue
			}
			require.Equal(t, SeatPowerScale, sumPower(seats), "trial %d epoch %d", trial, epoch)
			require.Len(t, seats, len(old), "the same validators are seated")
			oldPower := map[string]int64{}
			for _, s := range old {
				oldPower[string(s.Addr)] = s.Power
			}
			prevTotal := sumPower(prev)
			prevSeated := false
			for _, s := range seats {
				if _, there := inPrev[string(s.Addr)]; there {
					prevSeated = true
				}
			}
			for i, s := range seats {
				was, seated := oldPower[string(s.Addr)]
				require.True(t, seated)
				_, incumbent := inPrev[string(s.Addr)]
				if incumbent || !prevSeated {
					require.GreaterOrEqual(t, s.Power, was)
				}
				if i > 0 {
					require.GreaterOrEqual(t, seats[i-1].Power, s.Power, "power order")
				}
				// (Where no validator that held power is seated, the newcomers
				// are the whole set whatever their numbers, and share the rounding.)
				if _, there := inPrev[string(s.Addr)]; !there && prevSeated {
					limit := SeatPowerScale * SeatEntryLimitBps / 10_000
					rounding := int64(4*len(seats) + 4)
					require.LessOrEqual(t, s.Power, was, "a newcomer takes none of the rounding")
					if was > limit && was-limit <= rounding {
						// holdShares' own rounding left it a few units over the limit.
						require.Equal(t, limit, s.Power, "a newcomer a few units over the entry limit is brought back to it")
					} else {
						require.Equal(t, was, s.Power)
					}
					if len(held) == 0 {
						// (With held validators the rule itself can scale the others up
						// into what they leave, a newcomer included, by far more than
						// rounding: holdShares, unchanged here.)
						require.LessOrEqual(t, s.Power*10_000, SeatPowerScale*SeatEntryLimitBps, "nor passes the entry limit")
					}
				}
				if held[string(s.Addr)] && int64(len(old)) < topK {
					// its current share, on the scale (rounded down, as the rule computes it)
					current := math.NewInt(inPrev[string(s.Addr)]).MulRaw(SeatPowerScale).QuoRaw(prevTotal).Int64()
					others := false
					for _, o := range seats {
						if _, there := inPrev[string(o.Addr)]; there && !held[string(o.Addr)] {
							others = true
						}
					}
					if others {
						require.LessOrEqual(t, s.Power, current, "a held validator's share doesn't rise")
					}
				}
			}
			prev = seats
		}
	}
}

// exactSeats leaves an exact total alone, and splits a large shortfall
// (the cut to topK) in proportion.
func TestExactSeats_Arithmetic(t *testing.T) {
	a, b, c := sdk.AccAddress("exact_a"), sdk.AccAddress("exact_b"), sdk.AccAddress("exact_c")
	in := []seat{{a, 60_000_000}, {b, 40_000_000}}
	require.Equal(t, in, exactSeats(in, map[string]bool{string(a): true, string(b): true}, nil))

	// 10,000,000 short: a and b held power and split it 2:1; the newcomer c gets none.
	out := exactSeats([]seat{{a, 40_000_000}, {c, 30_000_000}, {b, 20_000_000}}, map[string]bool{string(a): true, string(b): true}, nil)
	require.Equal(t, []seat{{a, 46_666_667}, {c, 30_000_000}, {b, 23_333_333}}, out)

	// a is held, and this is far more than rounding: a and b still split
	// it 2:1, as they stood against each other (giving it all to b would
	// move 10 points to one validator for being the only one not held).
	out = exactSeats([]seat{{a, 40_000_000}, {c, 30_000_000}, {b, 20_000_000}}, map[string]bool{string(a): true, string(b): true}, map[string]bool{string(a): true})
	require.Equal(t, []seat{{a, 46_666_667}, {c, 30_000_000}, {b, 23_333_333}}, out)

	// a is held and only rounding is missing: it goes to b.
	out = exactSeats([]seat{{a, 59_999_999}, {b, 29_999_999}, {c, 10_000_000}}, map[string]bool{string(a): true, string(b): true}, map[string]bool{string(a): true})
	require.Equal(t, []seat{{a, 59_999_999}, {b, 30_000_001}, {c, 10_000_000}}, out)

	// Nobody held power before (the first selection): everyone shares it.
	out = exactSeats([]seat{{a, 33_333_333}, {b, 33_333_333}, {c, 33_333_333}}, nil, nil)
	require.Equal(t, []seat{{a, 33_333_334}, {b, 33_333_333}, {c, 33_333_333}}, out)
}
