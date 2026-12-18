package jobs

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/whoyoujoshin/aether/wallet"
)

func TestLinks(t *testing.T) {
	failed := pay("F", 5, "aether1c", LinkMemo(8453, "7"))
	failed.Code = 5
	links := Links([]wallet.IncomingPayment{
		pay("A", 1, "aether1a", LinkMemo(8453, "1237117")),
		pay("B", 2, "aether1a", LinkMemo(1, "56977")),
		pay("C", 3, "aether1b", LinkMemo(8453, "42")),
		pay("D", 4, "aether1b", LinkMemo(8453, "43")),     // replaces 42
		pay("E", 4, "aether1a", LinkMemo(8453, LinkNone)), // removes a's Base link
		failed,
		pay("G", 6, "aether1d", "erc8004:8453:01"),      // leading zero
		pay("H", 7, "aether1d", "erc8004:0:5"),          // chain 0
		pay("I", 8, "aether1d", "erc8004:8453:5 extra"), // trailing text
		pay("J", 9, "aether1d", "ERC8004:8453:5"),       // wrong prefix case
		pay("K", 10, "aether1e", LinkMemo(8453, "0")),   // agentId 0 is a real id
	})
	require.Equal(t, []Link{{Account: "aether1a", ChainID: 1, AgentID: "56977", TxHash: "B", Height: 2}}, links["aether1a"])
	l, ok := LinkOn(links, "aether1b", 8453)
	require.True(t, ok)
	require.Equal(t, "43", l.AgentID)
	_, ok = LinkOn(links, "aether1c", 8453)
	require.False(t, ok, "a failed transaction links nothing")
	require.Empty(t, links["aether1d"])
	require.Equal(t, "0", links["aether1e"][0].AgentID)
}

func TestParseLinkAndLastLinkMemo(t *testing.T) {
	c, a, ok := ParseLink("erc8004:8453:42")
	require.True(t, ok)
	require.Equal(t, uint64(8453), c)
	require.Equal(t, "42", a)
	for _, bad := range []string{"erc8004:8453:042", "erc8004:0:1", "erc8004:8453:", "post:x", "erc8004:8453:42 "} {
		_, _, ok := ParseLink(bad)
		require.False(t, ok, bad)
	}
	failed := pay("C", 3, "x", "erc8004:8453:2")
	failed.Code = 5
	pays := []wallet.IncomingPayment{
		pay("A", 1, "x", "erc8004:8453:1"),
		pay("B", 2, "x", "erc8004:8453:none"),
		failed,
		pay("D", 4, "x", "erc8004:1:2"),
		pay("E", 5, "y", "erc8004:8453:2"),
	}
	require.Equal(t, "B", LastLinkMemo(pays, "x", 8453), "an unlink counts; a failed memo, another chain and another account don't")
	require.Equal(t, "", LastLinkMemo(pays, "z", 8453))
}
