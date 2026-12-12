package pow

import (
	"fmt"
	"strings"
	"testing"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"
)

// What happens on aether-1 if a large miner that has never registered a
// consensus key registers one (docs/SEAT-SIM.md, "aether-1: a large
// unregistered miner registers"). Every boundary calls the real
// computeSeatsHeld with aether-1's settings: the 1% bar on eligible work
// only, the 10% entry/step limit, and the signing proof's hold.
//
//	go test ./x/pow/ -run TestSeatSim_Aether1 -v
//
// The starting set is aether-1's at block 129,999 (2026-12-11): vencibo
// 68.3% of the power with 64.3% of the window's work, the founder 1.4%
// with 0.66% (under the 1% bar), and two more validators sharing the
// rest. Their split, and how much of the work is the unregistered miner's,
// aren't public through the tools this study had, so u, the newcomer's
// share of all native work, runs from 20% to 70%; everyone else keeps
// today's proportions of what's left.

type a1Party struct {
	name  string
	power int64   // at the start, out of ~100,000,000
	work  float64 // share of the window's native work, before the newcomer
}

var a1Start = []a1Party{
	{"vencibo", 68_273_628, 0.643},
	{"val-a", 15_162_355, 0.175},
	{"val-b", 15_162_355, 0.175},
	{"founder", 1_401_661, 0.0066},
}

// a1Run steps boundaries after newcomer "U" (share u of all work, steady)
// registers, and returns each boundary's set. signs: whether U's node
// signs once seated (if not, the signing proof holds its share).
func a1Run(u float64, boundaries int, signs bool) [][]seat {
	const unit = 1_000_000_000 // work per epoch, all miners together
	work := map[string]int64{"U": int64(u * unit)}
	var rest float64
	for _, p := range a1Start {
		rest += p.work
	}
	for _, p := range a1Start {
		work[p.name] = int64((1 - u) * unit * p.work / rest)
	}
	var prev []seat
	for _, p := range a1Start {
		prev = append(prev, seat{Addr: seatAddr(p.name), Power: p.power})
	}
	var out [][]seat
	for b := 0; b < boundaries; b++ {
		var cands []seatCandidate
		for _, name := range []string{"vencibo", "val-a", "val-b", "founder", "U"} {
			// A steady miner's 3-epoch window is three epochs' work.
			cands = append(cands, seatCandidate{Addr: seatAddr(name), Work: math.NewInt(3 * work[name]), Eligible: true})
		}
		var held map[string]bool
		if !signs && share(prev, "U") > 0 {
			held = map[string]bool{string(seatAddr("U")): true}
		}
		seats, ok := computeSeatsHeld(cands, prev, 21, true, held)
		if !ok {
			panic("nobody qualified")
		}
		prev = seats
		out = append(out, seats)
	}
	return out
}

func a1Largest(seats []seat) (string, float64) {
	var total, top int64
	name := ""
	for _, s := range seats {
		total += s.Power
		if s.Power > top {
			top, name = s.Power, strings.TrimSpace(string(s.Addr))
		}
	}
	return name, float64(top) / float64(total)
}

// a1First is the first boundary (1-based) at which U's share passes x, or 0.
func a1First(sets [][]seat, x float64) int {
	for i, s := range sets {
		if share(s, "U") > x {
			return i + 1
		}
	}
	return 0
}

func TestSeatSim_Aether1_UnregisteredMinerRegisters(t *testing.T) {
	const boundaries = 12
	t.Logf("%-5s %-28s %-7s %-7s %-7s %-7s %s", "u", "U's power by boundary (%)", ">1/3", ">50%", ">2/3", "lock", "vencibo at the end")
	for _, u := range []float64{0.20, 0.35, 0.50, 0.60, 0.70} {
		sets := a1Run(u, boundaries, true)
		var row []string
		for _, s := range sets[:8] {
			row = append(row, fmt.Sprintf("%.0f", 100*share(s, "U")))
		}
		// The spread lock lifts at >=4 validators and none over a third.
		lock := 0
		for i, s := range sets {
			if _, top := a1Largest(s); len(s) >= 4 && top <= 1.0/3 {
				lock = i + 1
				break
			}
		}
		t.Logf("%-5.0f %-28s %-7d %-7d %-7d %-7d %.1f%%", 100*u, strings.Join(row, " "),
			a1First(sets, 1.0/3), a1First(sets, 0.5), a1First(sets, 2.0/3), lock, 100*share(sets[len(sets)-1], "vencibo"))

		// It enters at the 10% limit at the first boundary and gains at
		// most 10 points a boundary.
		require.InDelta(t, 0.10, share(sets[0], "U"), 0.002, "u=%v enters at 10%%", u)
		for i := 1; i < len(sets); i++ {
			require.LessOrEqual(t, share(sets[i], "U")-share(sets[i-1], "U"), 0.1001, "u=%v boundary %d", u, i+1)
		}
		// It converges on its share of the seated work.
		require.InDelta(t, u, share(sets[len(sets)-1], "U"), 0.02, "u=%v converges", u)
		// The founder is under the 1% bar in every case. While the
		// newcomer's entry uses up the 10% limit, the founder too moves
		// only part of the way to zero each boundary, so it leaves slowly.
		require.Less(t, share(sets[0], "founder"), 0.014)
		require.Less(t, share(sets[len(sets)-1], "founder"), 0.002)
	}

	// 60%: past a third at boundary 4, past half at 5 (50.0x%), never past 2/3.
	sixty := a1Run(0.60, boundaries, true)
	require.Equal(t, 4, a1First(sixty, 1.0/3))
	require.Equal(t, 5, a1First(sixty, 0.5))
	require.Zero(t, a1First(sixty, 2.0/3))

	// A newcomer whose node doesn't sign is held at its entry share.
	held := a1Run(0.60, boundaries, false)
	for i, s := range held {
		require.InDelta(t, 0.10, share(s, "U"), 0.002, "held at boundary %d", i+1)
	}
	t.Logf("a 60%% newcomer that doesn't sign stays at %.1f%% for %d boundaries", 100*share(held[len(held)-1], "U"), boundaries)

	// Today, with no newcomer: the moves fit in the 10% limit, so the
	// founder (under the 1% bar) is out at the next boundary, and vencibo
	// settles on its share of the seated work, still over a half.
	today := a1Run(0, 1, true)
	require.Zero(t, share(today[0], "founder"))
	_, top := a1Largest(today[0])
	t.Logf("no newcomer: %d validators, vencibo %.1f%%", len(today[0]), 100*top)
	require.Greater(t, top, 0.5)
}
