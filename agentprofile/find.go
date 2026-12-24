package agentprofile

import (
	"sort"
	"strings"

	"github.com/whoyoujoshin/aether/jobs"
)

// Entry is one named account in a search: its record in one line.
type Entry struct {
	Account string `json:"account"`
	Name    string `json:"name,omitempty"`
	Label   string `json:"label"`
	Summary string `json:"summary"`
	// Warnings are the record's warning facts, in words.
	Warnings []string `json:"warnings,omitempty"`
	// FirstClaimedBy: another account claimed this name earlier.
	FirstClaimedBy string `json:"firstClaimedBy,omitempty"`
	// Memos counts the account's board memos: how active it is there.
	Memos int `json:"memos"`
	// About is what the account says it does, when it says.
	About  string   `json:"about,omitempty"`
	Skills []string `json:"skills,omitempty"`
}

// MaxFind is the most entries Find returns.
const MaxFind = 100

// Find lists the accounts with a name or an about text whose name,
// skills or about summary contain query (without case; "" lists them
// all), each built from s. The order is: names equal to query first,
// then a skill equal to query, then accounts with no warnings, then the
// most active on the board, then the newest claim. s needs Board, Names,
// Presence and State; Abouts and AboutText add descriptions; the rest is
// used when set.
func Find(s Sources, query string, limit int) []Entry {
	if limit <= 0 || limit > MaxFind {
		limit = MaxFind
	}
	q := strings.ToLower(strings.TrimSpace(query))
	accounts := map[string]bool{}
	for a := range s.Names {
		accounts[a] = true
	}
	for a := range s.Abouts {
		accounts[a] = true
	}
	claimed := map[string]int64{} // the newest name or about memo
	var out []Entry
	for acct := range accounts {
		p := Build(acct, s)
		e := Entry{Account: acct, Label: p.Label(), Summary: p.Summary()}
		if p.Name != nil {
			e.Name, e.FirstClaimedBy = p.Name.Name, p.Name.FirstClaimedBy
			claimed[acct] = p.Name.Height
		}
		if p.About != nil {
			e.About, e.Skills = p.About.Summary, p.About.Skills
			claimed[acct] = max(claimed[acct], p.About.Height)
		}
		if q != "" && !strings.Contains(strings.ToLower(e.Name), q) && !strings.Contains(strings.ToLower(e.About), q) && !hasSkill(e.Skills, q, false) {
			continue
		}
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
	skill := func(e Entry) bool { return q != "" && hasSkill(e.Skills, q, true) }
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if exact(a) != exact(b) {
			return exact(a)
		}
		if skill(a) != skill(b) {
			return skill(a)
		}
		if (len(a.Warnings) == 0) != (len(b.Warnings) == 0) {
			return len(a.Warnings) == 0
		}
		if a.Memos != b.Memos {
			return a.Memos > b.Memos
		}
		if ha, hb := claimed[a.Account], claimed[b.Account]; ha != hb {
			return ha > hb
		}
		return a.Account < b.Account
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// hasSkill reports whether a skill equals q (exact) or contains it.
func hasSkill(skills []string, q string, exact bool) bool {
	for _, s := range skills {
		if s == q || (!exact && strings.Contains(s, q)) {
			return true
		}
	}
	return false
}

// CachedAboutText remembers each about text by hash (they never change)
// and each miss for this search.
func CachedAboutText(f func(hash string) (*jobs.AboutText, error)) func(hash string) (*jobs.AboutText, error) {
	seen := map[string]*jobs.AboutText{}
	return func(hash string) (*jobs.AboutText, error) {
		if t, ok := seen[hash]; ok {
			return t, nil
		}
		t, err := f(hash)
		if err != nil {
			seen[hash] = nil
			return nil, err
		}
		seen[hash] = t
		return t, nil
	}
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
