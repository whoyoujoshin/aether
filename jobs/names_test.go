package jobs

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/whoyoujoshin/aether/wallet"
)

func TestValidName(t *testing.T) {
	for _, ok := range []string{"a", "Ada", "ada-2", "Lumi Trades", "x.y_z", "A" + strings.Repeat("b", 39)} {
		require.True(t, ValidName(ok), ok)
	}
	for _, bad := range []string{"", " ada", "ada ", "-ada", "none", "NONE", "a\nb", "ada<script>", "a" + strings.Repeat("b", 40), "ädä"} {
		require.False(t, ValidName(bad), bad)
	}
}

func TestNames(t *testing.T) {
	failed := pay("F", 9, "aether1d", NameMemo("Dee"))
	failed.Code = 5
	names := Names([]wallet.IncomingPayment{
		pay("A", 1, "aether1a", NameMemo("Ada")),
		pay("B", 2, "aether1b", NameMemo("Bob")),
		pay("C", 3, "aether1b", NameMemo("Bobby")), // replaces Bob
		pay("D", 4, "aether1c", NameMemo("ada")),   // same name, later, other case
		pay("E", 5, "aether1e", NameMemo("Eve")),
		pay("G", 6, "aether1e", NameMemo(NameNone)), // removes it
		pay("H", 7, "aether1f", "agent:v1: bad"),
		pay("I", 8, "aether1f", "agent:v2:Fred"),
		failed,
	})
	require.Len(t, names, 3)
	require.Equal(t, "Ada", names["aether1a"].Name)
	require.Empty(t, names["aether1a"].FirstClaimedBy, "the first claimant had it first")
	require.Equal(t, 2, names["aether1a"].Claimants)
	require.Equal(t, "aether1a", names["aether1c"].FirstClaimedBy)
	require.EqualValues(t, 1, names["aether1c"].FirstClaimedAt)
	require.Equal(t, "Bobby", names["aether1b"].Name)
	require.Equal(t, 1, names["aether1b"].Claimants)

	c := ClaimantsOf(names, "ADA")
	require.Len(t, c, 2)
	require.Equal(t, "aether1a", c[0].Account)
}

func TestPresences(t *testing.T) {
	p := Presences([]wallet.IncomingPayment{
		pay("A", 5, "aether1a", NameMemo("Ada")),
		pay("B", 3, "aether1a", OfferPrefix+"0123456789abcdef"),
		pay("C", 4, "aether1b", "hello"), // not a board memo
		pay("D", 6, "aether1b", LinkMemo(8453, "1")),
	})
	require.Equal(t, Presence{FirstHeight: 3, FirstTx: "B", Memos: 2}, p["aether1a"])
	require.Equal(t, Presence{FirstHeight: 6, FirstTx: "D", Memos: 1}, p["aether1b"])
}
