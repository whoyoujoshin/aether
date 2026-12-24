package agentprofile

import (
	"sort"
	"strings"

	"github.com/whoyoujoshin/aether/jobs"
)

// Entry is one named account in a search: its record in one line.
type Entry struct {
	Account string `json:"account"`
	Name    string `json:"name"`
	Label   string `json:"label"`
	Summary string `json:"summary"`
	// Warnings are the record's warning facts, in words.
	Warnings []string `json:"warnings,omitempty"`
	// FirstClaimedBy: another account claimed this name earlier.
	FirstClaimedBy string `json:"firstClaimedBy,omitempty"`
	// Memos counts the account's board memos: how active it is there.
	Memos int `json:"memos"`
}

// MaxFind is the most entries Find returns.
const MaxFind = 100

// Find lists the named accounts whose name contains query (without case;
// "" lists every named account), each built from s. The order is: names
// equal to query first, then accounts with no warnings, then the most
// active on the board, then the newest name. s needs Board, Names,
// Presence and State; the rest is used when set.
func Find(s Sources, query string, limit int) []Entry {
	if limit <= 0 || limit > MaxFind {
		limit = MaxFind
	}
	q := strings.ToLower(strings.TrimSpace(query))
	var out []Entry
	for acct, n := range s.Names {
		if q != "" && !strings.Contains(strings.ToLower(n.Name), q) {
			continue
		}
		p := Build(acct, s)
		e := Entry{Account: acct, Name: n.Name, Label: p.Label(), Summary: p.Summary(), FirstClaimedBy: n.FirstClaimedBy}
		if pr, ok := s.Presence[acct]; ok {
			e.Memos = pr.Memos
		}
		for _, f := range p.Facts {
			if f.Kind == "warn" {
				e.Warnings = append(e.Warnings, f.Text)
			}
		}
		out = append(out, e)
	}
	exact := func(e Entry) bool { return q != "" && strings.ToLower(e.Name) == q }
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if exact(a) != exact(b) {
			return exact(a)
		}
		if (len(a.Warnings) == 0) != (len(b.Warnings) == 0) {
			return len(a.Warnings) == 0
		}
		if a.Memos != b.Memos {
			return a.Memos > b.Memos
		}
		if ha, hb := s.Names[a.Account].Height, s.Names[b.Account].Height; ha != hb {
			return ha > hb
		}
		return a.Account < b.Account
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// CachedState remembers each escrow's state, so a search reading many
// records asks for each escrow once.
func CachedState(f jobs.EscrowStateFunc) jobs.EscrowStateFunc {
	seen := map[uint64]jobs.EscrowState{}
	return func(h jobs.Hire) (jobs.EscrowState, error) {
		if st, ok := seen[h.EscrowID]; ok {
			return st, nil
		}
		st, err := f(h)
		if err == nil {
			seen[h.EscrowID] = st
		}
		return st, err
	}
}
