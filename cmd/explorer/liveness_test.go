package main

import (
	"testing"
	"time"
)

func TestAssessLiveness(t *testing.T) {
	last := time.Date(2026, 12, 12, 2, 29, 13, 0, time.UTC)
	for _, c := range []struct {
		name       string
		now        time.Time
		catchingUp bool
		stalled    bool
		behind     bool
		since      int64
	}{
		{"a block 5 s ago", last.Add(5 * time.Second), false, false, false, 5},
		{"just under the limit", last.Add(stallAfter - time.Second), false, false, false, 119},
		{"no block for 2 minutes", last.Add(stallAfter), false, true, false, 120},
		{"the halt at 134,248, an hour on", last.Add(time.Hour), false, true, false, 3600},
		{"a syncing node is behind, not stalled", last.Add(time.Hour), true, false, true, 3600},
		{"a block time ahead of the clock", last.Add(-3 * time.Second), false, false, false, 0},
	} {
		got := assessLiveness("aether-1", 134_248, last, c.now, c.catchingUp)
		if got.Stalled != c.stalled || got.NodeBehind != c.behind || got.SecondsSince != c.since {
			t.Errorf("%s: stalled %v behind %v since %d, want %v %v %d", c.name, got.Stalled, got.NodeBehind, got.SecondsSince, c.stalled, c.behind, c.since)
		}
	}
	got := assessLiveness("aether-1", 134_248, last, last.Add(time.Hour), false)
	if got.LatestBlock != "2026-12-12T02:29:13Z" || got.Height != 134_248 || got.StallAfterSecs != 120 {
		t.Errorf("fields: %+v", got)
	}
}
