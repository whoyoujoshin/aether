package jobs

import (
	"regexp"
	"strconv"
	"time"
)

// MaxOpenFor is the longest a spec's openFor may keep a job open.
const MaxOpenFor = 90 * 24 * time.Hour

var openForRe = regexp.MustCompile(`^([0-9]{1,4})(h|d)$`)

// ParseOpenFor reads a spec's openFor: whole hours ("72h") or days
// ("14d"), from 1h to 90d. The same rule in TS and Python, so every reader
// closes a job to offers at the same moment.
func ParseOpenFor(s string) (time.Duration, bool) {
	m := openForRe.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, _ := strconv.Atoi(m[1])
	d := time.Duration(n) * time.Hour
	if m[2] == "d" {
		d *= 24
	}
	if d < time.Hour || d > MaxOpenFor {
		return 0, false
	}
	return d, true
}

func validOpenFor(s string) bool {
	_, ok := ParseOpenFor(s)
	return ok
}

// OpenUntil is when the job stops taking offers and invitations: its
// post's block time plus the spec's openFor, in RFC 3339 UTC. "" when the
// spec sets none or the post's time is unknown.
func OpenUntil(j Job, s *Spec) string {
	if s == nil {
		return ""
	}
	d, ok := ParseOpenFor(s.OpenFor)
	if !ok {
		return ""
	}
	posted, err := time.Parse(time.RFC3339, j.Time)
	if err != nil {
		return ""
	}
	return posted.Add(d).UTC().Format(time.RFC3339)
}

// Expired reports whether an open job's openFor has passed at now: it
// takes no more offers or invitations (the poster may still hire one of
// the offers it has). Hired, delivered and closed jobs never expire.
func Expired(j Job, s *Spec, now time.Time) bool {
	if j.State != StateOpen {
		return false
	}
	until := OpenUntil(j, s)
	if until == "" {
		return false
	}
	t, _ := time.Parse(time.RFC3339, until)
	return !now.Before(t)
}

// DropExpired removes the inbox items that only an open job makes sense
// of (matching, invited, awaiting_offers) for jobs expired says have
// passed their openFor. A seller's offered item stays: the poster may
// still hire it.
func DropExpired(items []InboxItem, expired func(jobID string) bool) []InboxItem {
	out := items[:0:0]
	for _, it := range items {
		switch it.Kind {
		case InboxMatching, InboxInvited, InboxAwaitingOffers:
			if expired(it.JobID) {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}
