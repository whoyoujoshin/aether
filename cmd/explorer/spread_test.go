package main

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x/pow"
)

// The same cases as x/governance's TestSpreadLock_WhenItHolds on a fresh
// chain: the panel must say "locked" exactly when governance refuses.
func TestSpreadLock_MatchesGovernance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		powers []int64
		locked bool
	}{
		{"none", nil, true},
		{"the founder alone", []int64{1_000_000}, true},
		{"three equal seats", []int64{1, 1, 1}, true},
		{"four seats, one over a third", []int64{40, 20, 20, 20}, true},
		{"four seats, one just over a third", []int64{34, 33, 33, 1}, true},
		{"four equal seats", []int64{25, 25, 25, 25}, false},
		{"five seats, the largest at exactly a third", []int64{30, 20, 20, 10, 10}, false},
		{"four seats, all at zero power", []int64{0, 0, 0, 0}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var active []string
			power := map[string]int64{}
			for i, p := range tc.powers {
				a := fmt.Sprintf("aether1v%d", i)
				active = append(active, a)
				power[a] = p
			}
			locked, reason, _, _ := spreadLock(active, power)
			require.Equal(t, tc.locked, locked, reason)
			if locked {
				require.NotEmpty(t, reason)
			}
		})
	}
}

func TestSpreadLock_ReasonNamesWhatIsMissing(t *testing.T) {
	_, reason, total, top := spreadLock([]string{"a"}, map[string]int64{"a": 100})
	require.Equal(t, "1 of 4 validators active", reason)
	require.EqualValues(t, 100, total)
	require.EqualValues(t, 100, top)

	_, reason, _, _ = spreadLock([]string{"a", "b", "c", "d"}, map[string]int64{"a": 40, "b": 20, "c": 20, "d": 20})
	require.Equal(t, "the largest validator holds 40.0% of the voting power, over 1/3", reason)
}

func TestSpreadSeatWork_CountsUnregisteredWorkAndCaps(t *testing.T) {
	sw := &pow.QuerySeatWorkResponse{Epoch: 15, FirstEpoch: 13, SelectionHeight: 23039, WindowTotal: "1000", BarTotal: "600", MinShareBps: 100, TopK: 21}
	sw.Entries = append(sw.Entries,
		&pow.SeatWorkInfo{Address: "outsider", WindowWork: "400"},
		&pow.SeatWorkInfo{Address: "founder", WindowWork: "600", Eligible: true, MeetsBar: true},
	)
	for i := 0; i < spreadMaxMiners+3; i++ {
		sw.Entries = append(sw.Entries, &pow.SeatWorkInfo{Address: fmt.Sprintf("tiny%d", i), WindowWork: "0"})
	}
	d := toSpreadSeatWork(sw, map[string]bool{"founder": true})
	require.Equal(t, "400", d.UnregisteredWork)
	require.Len(t, d.Miners, spreadMaxMiners)
	require.Equal(t, 5, d.MoreMiners)
	require.True(t, d.Miners[1].Seated)
	require.False(t, d.Miners[0].Seated)
	require.Equal(t, "600", d.BarTotal)
	require.EqualValues(t, 21, d.TopK)
}

func TestSpreadSeatCap_PrefersParamsThenSeatWork(t *testing.T) {
	require.EqualValues(t, 21, spreadSeatCap(21, 15))
	require.EqualValues(t, 21, spreadSeatCap(0, 21))
	require.EqualValues(t, 0, spreadSeatCap(0, 0))
}
