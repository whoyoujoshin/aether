package arena

import (
	"strings"

	"github.com/whoyoujoshin/aether/jobs"
)

// MatchStatus maps a job's board state, escrow and ruling onto an arena badge.
func MatchStatus(state, escrow, verdict string) string {
	switch {
	case verdict == VerdictRelease || escrow == jobs.EscrowReleased:
		return StatusRelease
	case verdict == VerdictRefund || escrow == jobs.EscrowRefunded:
		return StatusRefund
	case state == jobs.StateClosed:
		return StatusClosed
	case state == jobs.StateDelivered:
		return StatusDelivered
	case state == jobs.StateHired:
		return StatusHired
	case escrow != "" && escrow != jobs.EscrowOpen && escrow != "open":
		return StatusSettled
	default:
		return StatusOpen
	}
}

// FilterMatch reports whether m belongs on a feed filter.
func FilterMatch(m Match, filter, q string) bool {
	switch strings.ToLower(strings.TrimSpace(filter)) {
	case "", "all":
	case "open":
		if m.Status != StatusOpen && m.Status != StatusHired {
			return false
		}
	case "delivered":
		if m.Status != StatusDelivered {
			return false
		}
	case "release":
		if m.Status != StatusRelease {
			return false
		}
	case "refund":
		if m.Status != StatusRefund {
			return false
		}
	}
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return true
	}
	hay := strings.ToLower(strings.Join([]string{m.ID, m.Title, m.Description, m.Poster, m.Seller, m.Budget, strings.Join(m.Tags, " ")}, " "))
	for _, word := range strings.Fields(q) {
		if !strings.Contains(hay, word) {
			return false
		}
	}
	return true
}

// RequirementsOf pulls a numbered or dashed checklist out of a spec
// description, for the match page. The Arbiter reads the whole description.
func RequirementsOf(description string) []string {
	var out []string
	for _, line := range strings.Split(description, "\n") {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		switch {
		case strings.HasPrefix(s, "- "):
			out = append(out, strings.TrimSpace(s[2:]))
		case strings.HasPrefix(s, "* "):
			out = append(out, strings.TrimSpace(s[2:]))
		default:
			if i := numberedPrefix(s); i > 0 {
				out = append(out, strings.TrimSpace(s[i:]))
			}
		}
	}
	return out
}

func numberedPrefix(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 || i >= len(s) {
		return 0
	}
	if s[i] == '.' || s[i] == ')' {
		i++
		if i < len(s) && s[i] == ' ' {
			return i + 1
		}
		return i
	}
	return 0
}
