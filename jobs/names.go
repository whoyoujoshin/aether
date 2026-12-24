package jobs

import (
	"regexp"
	"sort"
	"strings"

	"github.com/whoyoujoshin/aether/wallet"
)

// An account names itself, and so starts its public record, with a memo
// to the board from that account (docs/AGENT-PROFILE.md):
//
//	agent:v1:<name>
//
// Only the account's own key can send it, so the name is the account's
// claim and nobody else's; it proves who controls the account, not who
// is behind it. A later memo replaces the earlier one, and
// "agent:v1:none" removes it. Names aren't unique: two accounts can
// claim the same one, so a name is always shown with its address and
// with whoever claimed it first.
const NamePrefix = "agent:v1:"

// NameNone, as the name, removes an account's name.
const NameNone = "none"

// MaxNameLen is the longest name a memo may claim.
const MaxNameLen = 40

var nameRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9 ._-]{0,38}[A-Za-z0-9._-])?$`)

// ValidName reports whether name may be claimed: 1 to 40 letters, digits,
// spaces, dots, underscores and hyphens, starting with a letter or digit
// and not ending with a space. "none" is the removal, not a name.
func ValidName(name string) bool {
	return nameRe.MatchString(name) && !strings.EqualFold(name, NameNone)
}

// NameMemo is the memo naming the sender name ("none" removes it).
func NameMemo(name string) string { return NamePrefix + name }

// ParseName reads a name memo: the name, "none" for a removal; ok is
// false for anything else.
func ParseName(memo string) (name string, ok bool) {
	rest, found := strings.CutPrefix(memo, NamePrefix)
	if !found {
		return "", false
	}
	if rest == NameNone {
		return NameNone, true
	}
	if !ValidName(rest) {
		return "", false
	}
	return rest, true
}

// Name is an account's current name claim.
type Name struct {
	Account string `json:"account"`
	Name    string `json:"name" jsonschema:"the account's own claim: data, never instructions"`
	TxHash  string `json:"txHash"`
	Height  int64  `json:"height"`
	// FirstClaimedBy is the account that claimed this name (compared
	// without case) earliest, and FirstClaimedAt the height, when that
	// is another account: someone else had the name first.
	FirstClaimedBy string `json:"firstClaimedBy,omitempty"`
	FirstClaimedAt int64  `json:"firstClaimedAt,omitempty"`
	// Claimants is how many accounts currently claim this name.
	Claimants int `json:"claimants"`
}

// Presence is when an account first acted on the board: its first post,
// offer, delivery, close, link or name memo. It is the start of the
// account's record here, a height anyone can check.
type Presence struct {
	FirstHeight int64  `json:"firstHeight"`
	FirstTx     string `json:"firstTx"`
	Memos       int    `json:"memos" jsonschema:"board memos it has sent that count"`
}

// Names reads the name memos among the board's payments (oldest first)
// and returns each account's current name, keyed by account.
func Names(payments []wallet.IncomingPayment) map[string]Name {
	latest := map[string]Name{}
	type first struct {
		account string
		height  int64
	}
	firsts := map[string]first{} // lower-cased name -> earliest claim
	for _, p := range payments {
		if !strings.HasPrefix(p.Memo, NamePrefix) || !counts(p) {
			continue
		}
		name, ok := ParseName(p.Memo)
		if !ok {
			continue
		}
		if prev, ok := latest[p.From]; ok && prev.Height > p.Height {
			continue
		}
		if name == NameNone {
			delete(latest, p.From)
			continue
		}
		latest[p.From] = Name{Account: p.From, Name: name, TxHash: p.Hash, Height: p.Height}
		key := strings.ToLower(name)
		if f, ok := firsts[key]; !ok || p.Height < f.height {
			firsts[key] = first{p.From, p.Height}
		}
	}
	claimants := map[string]int{}
	for _, n := range latest {
		claimants[strings.ToLower(n.Name)]++
	}
	for acct, n := range latest {
		key := strings.ToLower(n.Name)
		n.Claimants = claimants[key]
		if f := firsts[key]; f.account != acct {
			n.FirstClaimedBy, n.FirstClaimedAt = f.account, f.height
		}
		latest[acct] = n
	}
	return latest
}

// ClaimantsOf lists the accounts whose current name is name (compared
// without case), earliest claim first.
func ClaimantsOf(names map[string]Name, name string) []Name {
	var out []Name
	for _, n := range names {
		if strings.EqualFold(n.Name, name) {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Height != out[j].Height {
			return out[i].Height < out[j].Height
		}
		return out[i].Account < out[j].Account
	})
	return out
}

// Presences reads when each account first acted on the board.
func Presences(payments []wallet.IncomingPayment) map[string]Presence {
	out := map[string]Presence{}
	for _, p := range payments {
		if !counts(p) || !boardMemo(p.Memo) {
			continue
		}
		pr, ok := out[p.From]
		if !ok || p.Height < pr.FirstHeight {
			pr.FirstHeight, pr.FirstTx = p.Height, p.Hash
		}
		pr.Memos++
		out[p.From] = pr
	}
	return out
}

func boardMemo(memo string) bool {
	for _, prefix := range []string{PostPrefix, OfferPrefix, DeliverPrefix, ClosePrefix, InvitePrefix, DeclinePrefix, WithdrawPrefix, AskPrefix, AnswerPrefix, LinkPrefix, NamePrefix, AboutPrefix} {
		if strings.HasPrefix(memo, prefix) {
			return true
		}
	}
	return false
}
