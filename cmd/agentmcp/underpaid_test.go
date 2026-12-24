package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
)

func TestUnderpaid(t *testing.T) {
	h := &jobs.Hire{EscrowID: 7, Amount: "900000uaeth"}
	require.Contains(t, underpaid(h, "1 AETH"), "less than your offer of 1 AETH", "0.9 AETH locked for a 1 AETH offer")
	require.Empty(t, underpaid(h, "0.9 AETH"), "exactly the offer")
	require.Empty(t, underpaid(h, "0.5 AETH"), "more than the offer")
	require.Empty(t, underpaid(h, "5 FOO"), "an asset this server doesn't know: nothing to compare")
	require.Contains(t, underpaid(&jobs.Hire{EscrowID: 8, Amount: "1ibc/064D"}, "1 AETH"), "pays nothing in AETH", "another asset")
	require.Empty(t, underpaid(&jobs.Hire{EscrowID: 9, Amount: "not coins"}, "1 AETH"), "unreadable: nothing to compare")
}
