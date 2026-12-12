package pow

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"testing"
)

// Would a cap on each validator's power have prevented aether-1's halt at
// 134,248 (docs/SEAT-SIM.md, "A power cap")? Not a rule in the chain: a
// study of one, against the seat rule's steady state.
//
//	go test ./x/pow/ -run TestSeatSim_Cap -v
//
// The seat rule moves each validator's power toward its share of the
// window's work (at most 10 points a boundary), so in steady state power
// share = work share (TestSeatSim_Aether1 shows the convergence through
// computeSeatsHeld). A cap c sets power to min(share, c) and gives the
// excess to the others in proportion, repeating until nobody is over c
// ("water filling"). A boost bound b also keeps anyone from more than b
// times its work share; when the two can't both hold, the cap gives.
//
// Work shares are aether-1's at 134,248 (the explorer's Validators page,
// seat work): 5EE0AB22 76.2%, vencibo 14.9%, cryptogemfunds 5.0%, the
// founder 3.3%, onenov 0.7%.

type capParty struct {
	name string
	work float64
}

var capAether1 = []capParty{
	{"5EE0AB22", 0.762}, {"vencibo", 0.149}, {"cryptogemfunds", 0.050}, {"founder", 0.033}, {"onenov", 0.007},
}

// capShares is the power each party holds under cap c (0 or >= 1: none)
// and boost bound b (0: none), from work shares w summing to 1.
func capShares(w []float64, c, b float64) []float64 {
	n := len(w)
	limit := make([]float64, n)
	for i := range w {
		limit[i] = math.Inf(1)
		if c > 0 && c < 1 {
			limit[i] = c
		}
		if b > 0 {
			limit[i] = math.Min(limit[i], b*w[i])
		}
	}
	// If the limits can't hold all the power, the cap gives: raise every
	// limit that the cap set until they can.
	var sum float64
	for i := range limit {
		sum += limit[i]
	}
	if sum < 1 {
		// Scale the slack across those held by the cap (not by b) first.
		need := 1 - sum
		for need > 1e-12 {
			var room []int
			for i := range limit {
				if b == 0 || limit[i] < b*w[i]-1e-15 {
					room = append(room, i)
				}
			}
			if len(room) == 0 {
				// Nobody can take more within b: drop b.
				for i := range limit {
					limit[i] = math.Inf(1)
				}
				break
			}
			step := need / float64(len(room))
			for _, i := range room {
				add := step
				if b > 0 {
					add = math.Min(add, b*w[i]-limit[i])
				}
				limit[i] += add
				need -= add
			}
		}
	}
	// Water-fill: proportional to work, nobody above its limit.
	out := make([]float64, n)
	fixed := make([]bool, n)
	left := 1.0
	for {
		var free float64
		for i := range w {
			if !fixed[i] {
				free += w[i]
			}
		}
		changed := false
		for i := range w {
			if fixed[i] {
				continue
			}
			s := left * w[i] / free
			if s > limit[i]+1e-12 {
				out[i], fixed[i] = limit[i], true
				left -= limit[i]
				changed = true
			}
		}
		if !changed {
			for i := range w {
				if !fixed[i] {
					out[i] = left * w[i] / free
				}
			}
			return out
		}
	}
}

// smallestHalt is the fewest parties whose going offline stops the chain
// (together they hold a third or more).
func smallestHalt(p []float64) int {
	s := append([]float64(nil), p...)
	sort.Sort(sort.Reverse(sort.Float64Slice(s)))
	var t float64
	for i, v := range s {
		t += v
		if t >= 1.0/3 {
			return i + 1
		}
	}
	return len(s) + 1
}

// attackerShare is the power an attacker with work share a, split into k
// equal validators, holds beside honest parties keeping their relative
// work, under cap c and bound b.
func attackerShare(honest []capParty, a float64, k int, c, b float64) float64 {
	var w []float64
	for _, h := range honest {
		w = append(w, (1-a)*h.work)
	}
	for i := 0; i < k; i++ {
		w = append(w, a/float64(k))
	}
	p := capShares(w, c, b)
	var s float64
	for _, v := range p[len(honest):] {
		s += v
	}
	return s
}

// minAttack is the least work share (to 0.1%) with which an attacker
// splitting into up to 8 validators reaches target power.
func minAttack(honest []capParty, target, c, b float64) float64 {
	for a := 0.001; a < 1; a += 0.001 {
		for k := 1; k <= 8; k++ {
			if attackerShare(honest, a, k, c, b) > target {
				return a
			}
		}
	}
	return 1
}

type capScheme struct {
	name string
	c, b float64
}

var capSchemes = []capScheme{
	{"no cap (today)", 0, 0},
	{"cap 30%", 0.30, 0},
	{"cap 30%, at most 2x work", 0.30, 2},
	{"cap 30%, at most 3x work", 0.30, 3},
	{"cap 25%", 0.25, 0},
}

func TestSeatSim_Cap(t *testing.T) {
	var w []float64
	for _, p := range capAether1 {
		w = append(w, p.work)
	}
	var rep strings.Builder
	fmt.Fprintf(&rep, "aether-1 at 134,248, steady-state power:\n%-28s", "")
	for _, p := range capAether1 {
		fmt.Fprintf(&rep, "%15s", p.name)
	}
	fmt.Fprintf(&rep, "%9s\n", "halt by")
	for _, s := range capSchemes {
		p := capShares(w, s.c, s.b)
		var sum float64
		fmt.Fprintf(&rep, "%-28s", s.name)
		for _, v := range p {
			sum += v
			fmt.Fprintf(&rep, "%14.1f%%", v*100)
		}
		fmt.Fprintf(&rep, "%9d\n", smallestHalt(p))
		if math.Abs(sum-1) > 1e-9 {
			t.Fatalf("%s: shares sum to %v", s.name, sum)
		}
		if s.c > 0 && s.b == 0 {
			for i, v := range p {
				if v > s.c+1e-9 {
					t.Fatalf("%s: %s over the cap (%v)", s.name, capAether1[i].name, v)
				}
			}
		}
	}

	// Attack: the least work an attacker needs, against today's honest
	// mix, to hold a third (halt power) or two-thirds (control).
	fmt.Fprintf(&rep, "\nattacker's least work share (split into up to 8 validators):\n%-28s%14s%14s\n", "", "1/3 (halt)", "2/3 (control)")
	base := map[string][2]float64{}
	for _, s := range capSchemes {
		h, c := minAttack(capAether1, 1.0/3, s.c, s.b), minAttack(capAether1, 2.0/3, s.c, s.b)
		base[s.name] = [2]float64{h, c}
		fmt.Fprintf(&rep, "%-28s%13.1f%%%13.1f%%\n", s.name, h*100, c*100)
	}
	t.Log("\n" + rep.String())

	// What it shows, held as assertions so a change to capShares can't
	// quietly change the conclusions in docs/SEAT-SIM.md.
	none := capShares(w, 0, 0)
	if smallestHalt(none) != 1 {
		t.Fatal("today one validator halts the chain")
	}
	if p := capShares(w, 0.30, 0); smallestHalt(p) < 2 || p[2] < 0.20 {
		t.Fatalf("a 30%% cap: one validator can't halt, and cryptogemfunds (5%% of the work) gets over 20%% of the power: %v", p)
	}
	// The cap halves the work an attacker needs to stop the chain (it
	// splits into validators the cap doesn't bind) and leaves the work to
	// control it where it was.
	if base["cap 30%"][0] > base["no cap (today)"][0]*0.6 {
		t.Fatalf("a 30%% cap: halt power should get much cheaper: %v vs %v", base["cap 30%"], base["no cap (today)"])
	}
	if math.Abs(base["cap 30%"][1]-base["no cap (today)"][1]) > 0.005 {
		t.Fatalf("a 30%% cap: control should cost the same: %v vs %v", base["cap 30%"], base["no cap (today)"])
	}
	// A bound on how far over its work a validator may rise can't be met
	// with today's spread, so the cap gives and one validator still halts.
	if smallestHalt(capShares(w, 0.30, 2)) != 1 {
		t.Fatal("a 30% cap bounded at 2x work: today's spread leaves one validator over a third")
	}
}
