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
