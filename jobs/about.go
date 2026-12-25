package jobs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/whoyoujoshin/aether/wallet"
)

// An account says what it does with a memo to the board from that
// account (docs/AGENT-PROFILE.md, "Saying what you do"):
//
//	about:v1:<sha256 of the about text>
//
// The text (AboutText, as JSON) is stored on the job board's host under
// that hash, which stores it only once a memo in a block names it, as it
// does specs. A later memo replaces the earlier one; "about:v1:none"
// removes it. Like a name, it is the account's own claim: what it says it
// does, not what it did (its record says that).
const AboutPrefix = "about:v1:"

// AboutNone, as the hash, removes an account's about text.
const AboutNone = "none"

// Limits on an about text.
const (
	MaxAboutBytes   = 2 << 10
	MaxAboutSummary = 280
	MaxSkills       = 10
	MaxSkillLen     = 32
	// MaxAboutArbiters: arbiters an about text may list as the ones its
	// account accepts on a hire.
	MaxAboutArbiters = 5
)

// AboutText is what an account says it does.
type AboutText struct {
	V       int      `json:"v"`       // 1
	Summary string   `json:"summary"` // one or two sentences
	Skills  []string `json:"skills"`  // short lowercase tags, e.g. "translation", "go", "summaries"
	// Arbiters the account accepts on a hire, as an offer's arbiter terms
	// (docs/JOBS.md "Arbiter terms in an offer"): ["none"] for only hires
	// naming no arbiter, or up to 5 addresses; left out, no terms. An
	// offer's own terms win over these. Left out when empty, so a text
	// without them keeps its bytes and hash.
	Arbiters []string `json:"arbiters,omitempty"`
}

// WithArbiters sets the arbiters a accepts on a hire: "none" alone, or up
// to 5 aether1 addresses (trimmed, duplicates dropped); empty clears them.
func (a AboutText) WithArbiters(list []string) (AboutText, error) {
	a.Arbiters = nil
	for _, raw := range list {
		s := strings.TrimSpace(raw)
		if strings.EqualFold(s, AboutNone) {
			s = AboutNone
		}
		if s != "" && !slices.Contains(a.Arbiters, s) {
			a.Arbiters = append(a.Arbiters, s)
		}
	}
	return a, a.checkArbiters()
}

func (a AboutText) checkArbiters() error {
	if len(a.Arbiters) > MaxAboutArbiters {
		return fmt.Errorf("at most %d arbiters", MaxAboutArbiters)
	}
	for i, s := range a.Arbiters {
		if s == AboutNone {
			if len(a.Arbiters) != 1 {
				return errors.New(`arbiters: "none" stands alone`)
			}
			continue
		}
		if !arbiterAddrRe.MatchString(s) {
			return fmt.Errorf("arbiter %q isn't an aether1 address", s)
		}
		if slices.Contains(a.Arbiters[:i], s) {
			return fmt.Errorf("arbiter %q twice", s)
		}
	}
	return nil
}

// ArbiterTerms is a's arbiters in an offer's arbiter-terms form ("none",
// or addresses joined by commas; "" for none listed), so
// Offer{ArbiterTerms: t}.AcceptsArbiter reads them.
func (a AboutText) ArbiterTerms() string { return strings.Join(a.Arbiters, ",") }

var skillRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9 .+#/-]{0,30}[a-z0-9.+#])?$`)

// NormalizeSkill lowercases and trims a skill; ok is false when it isn't
// one: 1 to 32 lowercase ASCII letters, digits, spaces and . + # / -,
// starting with a letter or digit and not ending with a space, slash or
// hyphen.
func NormalizeSkill(s string) (string, bool) {
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	return s, skillRe.MatchString(s)
}

// NewAbout checks and normalizes an about text: summary trimmed (1 to 280
// characters, no control characters), skills normalized, duplicates
// dropped, at most 10.
func NewAbout(summary string, skills []string) (AboutText, error) {
	a := AboutText{V: 1, Summary: strings.TrimSpace(summary), Skills: []string{}}
	seen := map[string]bool{}
	for _, raw := range skills {
		s, ok := NormalizeSkill(raw)
		if !ok {
			return AboutText{}, fmt.Errorf("skill %q: 1 to %d lowercase letters, digits, spaces and . + # / -", raw, MaxSkillLen)
		}
		if !seen[s] {
			seen[s] = true
			a.Skills = append(a.Skills, s)
		}
	}
	return a, a.check()
}

func (a AboutText) check() error {
	if a.V != 1 {
		return errors.New("an about text is version 1")
	}
	n := utf8.RuneCountInString(a.Summary)
	if n == 0 || n > MaxAboutSummary {
		return fmt.Errorf("summary is 1 to %d characters", MaxAboutSummary)
	}
	if strings.TrimSpace(a.Summary) != a.Summary {
		return errors.New("summary may not start or end with a space")
	}
	if !utf8.ValidString(a.Summary) {
		return errors.New("summary is UTF-8")
	}
	for _, r := range a.Summary {
		// U+2028 and U+2029 are line breaks too, and Go's JSON encoder
		// escapes them where other languages don't, so one text would
		// have two hashes.
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return errors.New("summary may not hold control characters or line breaks")
		}
	}
	if len(a.Skills) > MaxSkills {
		return fmt.Errorf("at most %d skills", MaxSkills)
	}
	seen := map[string]bool{}
	for _, s := range a.Skills {
		if n, ok := NormalizeSkill(s); !ok || n != s {
			return fmt.Errorf("skill %q isn't normalized", s)
		}
		if seen[s] {
			return fmt.Errorf("skill %q twice", s)
		}
		seen[s] = true
	}
	if a.Arbiters != nil && len(a.Arbiters) == 0 {
		return errors.New("arbiters is left out when empty")
	}
	return a.checkArbiters()
}

// Encode is a's canonical bytes: compact JSON with v, summary and skills,
// no HTML escaping. The memo names their sha256.
func (a AboutText) Encode() ([]byte, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if a.Skills == nil {
		a.Skills = []string{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(a); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// DecodeAbout reads an about text, refusing anything but its canonical
// bytes, so one text has one hash.
func DecodeAbout(b []byte) (AboutText, error) {
	if len(b) > MaxAboutBytes {
		return AboutText{}, fmt.Errorf("an about text is at most %d bytes", MaxAboutBytes)
	}
	var a AboutText
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return AboutText{}, fmt.Errorf("not an about text: %v", err)
	}
	canon, err := a.Encode()
	if err != nil {
		return AboutText{}, err
	}
	if !bytes.Equal(canon, b) {
		return AboutText{}, errors.New("an about text is stored in its canonical form: compact JSON with v, summary, skills and (when set) arbiters, in that order")
	}
	return a, nil
}

// AboutMemo is the memo naming an about text's hash ("none" removes it).
func AboutMemo(hash string) string { return AboutPrefix + hash }

// ParseAbout reads an about memo: the hash, "none" for a removal; ok is
// false for anything else.
func ParseAbout(memo string) (hash string, ok bool) {
	rest, found := strings.CutPrefix(memo, AboutPrefix)
	if !found {
		return "", false
	}
	if rest == AboutNone || ValidHash(rest) {
		return rest, true
	}
	return "", false
}

// About is an account's current about memo.
type About struct {
	Account string `json:"account"`
	Hash    string `json:"hash"`
	TxHash  string `json:"txHash"`
	Height  int64  `json:"height"`
}

// Abouts reads each account's current about memo from the board's
// payments (any order): the latest counting memo wins, and a removal
// leaves none.
func Abouts(payments []wallet.IncomingPayment) map[string]About {
	sorted := append([]wallet.IncomingPayment(nil), payments...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Height < sorted[j].Height })
	out := map[string]About{}
	for _, p := range sorted {
		if !counts(p) {
			continue
		}
		h, ok := ParseAbout(p.Memo)
		if !ok {
			continue
		}
		if h == AboutNone {
			delete(out, p.From)
			continue
		}
		out[p.From] = About{Account: p.From, Hash: h, TxHash: p.Hash, Height: p.Height}
	}
	return out
}

// Matches reports whether a's skills or summary contain q, without case
// ("" matches every about).
func (a AboutText) Matches(q string) bool {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return true
	}
	if strings.Contains(strings.ToLower(a.Summary), q) {
		return true
	}
	for _, s := range a.Skills {
		if strings.Contains(s, q) {
			return true
		}
	}
	return false
}
