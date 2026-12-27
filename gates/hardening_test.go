package gates

import (
	"math"
	"testing"
)

// A release build carries no rehearsal height: the hardening rules
// follow AfterLaunch exactly.
func TestHardening_ReleaseBuildFollowsAfterLaunch(t *testing.T) {
	if rehearsalHardeningHeight != "" || rehearsalHeight != 0 {
		t.Fatalf("a rehearsal height is set in a test build: %q", rehearsalHardeningHeight)
	}
	for _, c := range []struct {
		chain  string
		height int64
		h      int64
	}{
		{MainnetChainID, 499, 500}, {MainnetChainID, 500, 500}, {MainnetChainID, 1 << 40, math.MaxInt64},
		{"aether-rc-1", 1, math.MaxInt64}, {"aether-rc-x", 7, 500},
		{"aether-testnet-1", 1 << 40, 500}, {"devnet", 600, 500}, {"", 600, 500},
	} {
		if got, want := HardeningAt(c.chain, c.height, c.h), AfterLaunchAt(c.chain, c.height, c.h); got != want {
			t.Errorf("%q at %d (height %d): got %v, AfterLaunch says %v", c.chain, c.height, c.h, got, want)
		}
	}
}

// A rehearsal build moves the rules on rehearsal chains only, and never
// on aether-1 or anywhere else.
func TestHardening_RehearsalHeightMovesRehearsalChainsOnly(t *testing.T) {
	defer func(h int64) { rehearsalHeight = h }(rehearsalHeight)
	rehearsalHeight = 60
	for _, c := range []struct {
		chain  string
		height int64
		h      int64
		want   bool
	}{
		{"aether-rc-cross", 1, math.MaxInt64, false},
		{"aether-rc-cross", 59, math.MaxInt64, false},
		{"aether-rc-cross", 60, math.MaxInt64, true},
		{"aether-rc-cross", 61, 500, true},
		{MainnetChainID, 60, math.MaxInt64, false},
		{MainnetChainID, 499, 500, false},
		{MainnetChainID, 500, 500, true},
		{"aether-testnet-1", 1 << 40, 500, false},
		{"devnet", 600, 500, false},
		{"", 600, 500, false},
	} {
		if got := HardeningAt(c.chain, c.height, c.h); got != c.want {
			t.Errorf("%q at %d (height %d): got %v, want %v", c.chain, c.height, c.h, got, c.want)
		}
	}
}
