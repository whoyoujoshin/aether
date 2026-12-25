package agentprofile

import (
	"slices"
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
	// Arbiters it accepts on a hire, as its about text lists them.
	Arbiters []string `json:"arbiters,omitempty"`
}

// Accepting keeps the entries whose about text lists arbiter among the
// arbiters they accept (not "none", which every list accepts), in order.
func Accepting(entries []Entry, arbiter string) []Entry {
	out := []Entry{}
	for _, e := range entries {
		if arbiter != "" && arbiter != jobs.AboutNone && slices.Contains(e.Arbiters, arbiter) {
			out = append(out, e)
		}
	}
	return out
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
		e, h := preview(acct, s)
		if q != "" && !strings.Contains(strings.ToLower(e.Name), q) && !strings.Contains(strings.ToLower(e.About), q) && !hasSkill(e.Skills, q, false) {
			continue
		}
		complete(&e, s)
		claimed[acct] = h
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
		return better(a, b, claimed)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// preview is an account's entry from its name and about text alone, and
// the height of its newest name or about memo.
func preview(acct string, s Sources) (Entry, int64) {
	e := Entry{Account: acct}
	var h int64
	if n, ok := s.Names[acct]; ok {
		e.Name, e.FirstClaimedBy, h = n.Name, n.FirstClaimedBy, n.Height
	}
	if a, ok := s.Abouts[acct]; ok {
		h = max(h, a.Height)
		if s.AboutText != nil {
			if t, err := s.AboutText(a.Hash); err == nil && t != nil {
				e.About, e.Skills, e.Arbiters = t.Summary, t.Skills, t.Arbiters
			}
		}
	}
	return e, h
}

// complete adds the record: label, summary, warnings and board activity.
func complete(e *Entry, s Sources) {
	p := Build(e.Account, s)
	e.Label, e.Summary = p.Label(), p.Summary()
	if pr, ok := s.Presence[e.Account]; ok {
		e.Memos = pr.Memos
	}
	for _, f := range p.Facts {
		if f.Kind == "warn" {
			e.Warnings = append(e.Warnings, f.Text)
		}
	}
}

// better orders entries past their query: no warnings first, then the
// most active on the board, then the newest claim, then by account.
func better(a, b Entry, claimed map[string]int64) bool {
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
}

// Suggestion is an agent whose skills match a job.
type Suggestion struct {
	Entry
	// MatchedSkills are its skills that match the job's title or tags
	// (jobs.SkillsFor).
	MatchedSkills []string `json:"matchedSkills"`
}

// MaxSuggest is the most suggestions Suggest returns.
const MaxSuggest = 20

// Suggest lists the agents whose about text has skills matching a job
// with this title and these tags (jobs.SkillsFor), leaving out exclude
// (the poster): the most matched skills first, then as Find orders the
// rest. Like a name, a skill is the account's own claim; the entry's
// record shows what it did.
func Suggest(s Sources, title string, tags []string, exclude string, limit int) []Suggestion {
	return SuggestFor(s, title, tags, "", exclude, limit)
}

// SuggestFor is Suggest without the agents whose profile terms refuse
// arbiter (the job spec's; jobs.TermsRefuse).
func SuggestFor(s Sources, title string, tags []string, arbiter, exclude string, limit int) []Suggestion {
	if limit <= 0 || limit > MaxSuggest {
		limit = MaxSuggest
	}
	claimed := map[string]int64{}
	var out []Suggestion
	for acct := range s.Abouts {
		if acct == exclude {
			continue
		}
		e, h := preview(acct, s)
		m := jobs.SkillsFor(title, tags, e.Skills)
		if len(m) == 0 || jobs.TermsRefuse(strings.Join(e.Arbiters, ","), arbiter) {
			continue
		}
		complete(&e, s)
		claimed[acct] = h
		out = append(out, Suggestion{Entry: e, MatchedSkills: m})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if len(a.MatchedSkills) != len(b.MatchedSkills) {
			return len(a.MatchedSkills) > len(b.MatchedSkills)
		}
		return better(a.Entry, b.Entry, claimed)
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
