package jobs

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/whoyoujoshin/aether/wallet"
)

// An Aether account links itself to an ERC-8004 agent (docs/ERC-8004.md)
// with a memo to the board, from that account:
//
//	erc8004:<EVM chain id>:<agentId>
//
// The other half of the link is the agent's registration file listing the
// account as a service ({"name": "aether", "endpoint": "aether1…"}); only
// when both agree is the link real. A later memo for the same chain
// replaces the earlier one, and "erc8004:<chain id>:none" removes it.
const LinkPrefix = "erc8004:"

// LinkNone, as the agentId, removes an account's link on that chain.
const LinkNone = "none"

var linkRe = regexp.MustCompile(`^erc8004:([1-9][0-9]{0,18}):(none|0|[1-9][0-9]{0,76})$`)

// LinkMemo is the memo linking the sender to agentID on chainID.
func LinkMemo(chainID uint64, agentID string) string {
	return LinkPrefix + strconv.FormatUint(chainID, 10) + ":" + agentID
}

// ParseLink reads a link memo: its chain and agentId ("none" for an
// unlink); ok is false for anything else.
func ParseLink(memo string) (chainID uint64, agentID string, ok bool) {
	m := linkRe.FindStringSubmatch(memo)
	if m == nil {
		return 0, "", false
	}
	chain, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil {
		return 0, "", false
	}
	return chain, m[2], true
}

// Link is an account's claim to be an ERC-8004 agent: one half of a link.
type Link struct {
	Account string `json:"account"`
	ChainID uint64 `json:"chainId"`
	AgentID string `json:"agentId"` // decimal
	TxHash  string `json:"txHash"`
	Height  int64  `json:"height"`
}

// Links reads the link memos among the board's payments (oldest first)
// and returns each account's latest link per chain, keyed by account.
func Links(payments []wallet.IncomingPayment) map[string][]Link {
	latest := map[string]map[uint64]Link{}
	removed := map[string]map[uint64]int64{}
	for _, p := range payments {
		if !strings.HasPrefix(p.Memo, LinkPrefix) || !counts(p) {
			continue
		}
		m := linkRe.FindStringSubmatch(p.Memo)
		if m == nil {
			continue
		}
		chain, err := strconv.ParseUint(m[1], 10, 64)
		if err != nil {
			continue
		}
		if latest[p.From] == nil {
			latest[p.From], removed[p.From] = map[uint64]Link{}, map[uint64]int64{}
		}
		if prev, ok := latest[p.From][chain]; ok && prev.Height > p.Height {
			continue
		}
		if m[2] == LinkNone {
			delete(latest[p.From], chain)
			removed[p.From][chain] = p.Height
			continue
		}
		if h, ok := removed[p.From][chain]; ok && h > p.Height {
			continue
		}
		latest[p.From][chain] = Link{Account: p.From, ChainID: chain, AgentID: m[2], TxHash: p.Hash, Height: p.Height}
	}
	out := map[string][]Link{}
	for acct, byChain := range latest {
		for _, l := range byChain {
			out[acct] = append(out[acct], l)
		}
		sort.Slice(out[acct], func(i, j int) bool { return out[acct][i].ChainID < out[acct][j].ChainID })
	}
	return out
}

// LastLinkMemo is the hash of account's latest link memo for chainID
// that counts, an unlink included ("" if none): what a new link or
// unlink follows.
func LastLinkMemo(payments []wallet.IncomingPayment, account string, chainID uint64) string {
	last, height := "", int64(-1)
	for _, p := range payments {
		if p.From != account || !counts(p) {
			continue
		}
		if c, _, ok := ParseLink(p.Memo); ok && c == chainID && p.Height >= height {
			last, height = p.Hash, p.Height
		}
	}
	return last
}

// LinkOn is account's link on chainID, if it has one.
func LinkOn(links map[string][]Link, account string, chainID uint64) (Link, bool) {
	for _, l := range links[account] {
		if l.ChainID == chainID {
			return l, true
		}
	}
	return Link{}, false
}
