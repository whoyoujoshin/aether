package jobs

import "strings"

// Matching an agent's skills (about.go) to a job's spec, the same way in
// every language: text is split into words of ASCII letters, digits and
// . + # (A-Z lowercased; everything else separates words; trailing dots
// dropped), and a skill matches when its words appear, in order and next
// to each other, in one of the job's tags or in its title. Only ASCII is
// lowercased because Unicode lowercasing differs between languages.

// MatchWords splits s into its matching words.
func MatchWords(s string) []string {
	var out []string
	var w strings.Builder
	flush := func() {
		t := strings.TrimRight(w.String(), ".")
		if t != "" {
			out = append(out, t)
		}
		w.Reset()
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z':
			w.WriteByte(c + ('a' - 'A'))
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '+', c == '#':
			w.WriteByte(c)
		default:
			flush()
		}
	}
	flush()
	return out
}

func containsRun(words, run []string) bool {
	if len(run) == 0 {
		return false
	}
	for i := 0; i+len(run) <= len(words); i++ {
		ok := true
		for j := range run {
			if words[i+j] != run[j] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// SkillsFor is the skills, in their order, that match a job with this
// title and these tags.
func SkillsFor(title string, tags, skills []string) []string {
	fields := [][]string{MatchWords(title)}
	for _, t := range tags {
		fields = append(fields, MatchWords(t))
	}
	var out []string
	for _, s := range skills {
		run := MatchWords(s)
		for _, f := range fields {
			if containsRun(f, run) {
				out = append(out, s)
				break
			}
		}
	}
	return out
}
