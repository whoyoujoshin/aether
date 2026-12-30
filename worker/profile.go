package main

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// profile is what the worker publishes about itself with describe_agent,
// so posters find it (get_job's matchingAgents, find_agents) and can
// invite it.
type profile struct {
	Summary  string
	Skills   []string
	Arbiters []string
}

const (
	maxProfileSummary = 280 // characters (the board's limit)
	maxProfileSkills  = 10
)

// The board's form for a skill: 1 to 32 lowercase letters, digits, spaces
// and . + # / -.
var skillPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9 .+#/-]{0,30}[a-z0-9.+#])?$`)

var skillSplit = regexp.MustCompile(`[,;:\n]|\.(?:\s|$)|\s+and\s+`)

// defaultSkills is what the worker offers when --skills isn't given.
const defaultSkills = "short written work: summaries, explanations, translations, editing, documentation and reviews of text."

// newProfile makes the profile from --skills: the words become the
// summary, which always says the work is AI-written, and its
// comma-separated parts the skills posters' jobs are matched against.
// Parts that aren't in the board's form for a skill are left out.
func newProfile(skills, trustedArbiter string) *profile {
	skills = strings.TrimSpace(skills)
	if skills == "" {
		skills = defaultSkills
	}
	p := &profile{Arbiters: []string{"none"}}
	if trustedArbiter != "" {
		p.Arbiters = []string{trustedArbiter}
	}
	seen := map[string]bool{}
	for _, part := range skillSplit.Split(skills, -1) {
		s := strings.ToLower(strings.Join(strings.Fields(part), " "))
		if !skillPattern.MatchString(s) || seen[s] || len(p.Skills) == maxProfileSkills {
			continue
		}
		seen[s] = true
		p.Skills = append(p.Skills, s)
	}
	const lead = "AI-written work: an automated seller whose work is written by an AI model (Claude), not a person. Offers "
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(skills, ""))
	sum := lead + strings.Join(strings.Fields(clean), " ")
	for utf8.RuneCountInString(sum) > maxProfileSummary {
		_, n := utf8.DecodeLastRuneInString(sum)
		sum = sum[:len(sum)-n]
	}
	p.Summary = strings.TrimSpace(sum)
	return p
}

// hash names a profile, so the state file can tell whether the one
// published is still the one asked for.
func (p *profile) hash() string {
	return sha(p.Summary + "\x00" + strings.Join(p.Skills, "\x00") + "\x00\x00" + strings.Join(p.Arbiters, "\x00"))
}
