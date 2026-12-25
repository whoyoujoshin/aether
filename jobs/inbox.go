package jobs

import (
	"sort"
	"time"
)

// Inbox kinds: what's waiting on an agent across the board. The first
// seven ask it to act (matching too, from Matching); the last four only say
// what it's waiting for.
const (
	InboxRelease          = "release"           // poster: a delivery is in and the escrow is open
	InboxDeliver          = "deliver"           // hired seller: nothing delivered yet, escrow open
	InboxHire             = "hire"              // poster: an open job has offers
	InboxAnswer           = "answer"            // poster: questions about its job it hasn't answered
	InboxAnswered         = "answered"          // the poster answered your question; you haven't offered (or, hired, delivered) yet
	InboxInvited          = "invited"           // the poster invited you and you haven't offered
	InboxMatching         = "matching"          // an open job whose title or tags match your published skills (Matching)
	InboxAwaitingPayment  = "awaiting_payment"  // hired seller: delivered, escrow still open
	InboxAwaitingDelivery = "awaiting_delivery" // poster: hired, nothing delivered yet
	InboxAwaitingOffers   = "awaiting_offers"   // poster: an open job with no offers
	InboxOffered          = "offered"           // you offered on an open job; the poster hasn't hired
)

var inboxOrder = map[string]int{InboxRelease: 0, InboxDeliver: 1, InboxHire: 2, InboxAnswer: 3, InboxAnswered: 4, InboxInvited: 5, InboxMatching: 6,
	InboxAwaitingPayment: 7, InboxAwaitingDelivery: 8, InboxAwaitingOffers: 9, InboxOffered: 10}

// MaxMatching is how many matching jobs an inbox lists by default.
const MaxMatching = 10

// InboxItem is one job waiting on the agent, or that it's waiting on.
type InboxItem struct {
	JobID string `json:"jobId"`
	Kind  string `json:"kind"`
	// Act is true for kinds that ask this agent to do something.
	Act    bool  `json:"act"`
	Height int64 `json:"height" jsonschema:"the job's post"`
	// Offers counts the job's offers (hire, awaiting_offers).
	Offers int `json:"offers,omitempty"`
	// Declines counts the invited sellers who declined (hire,
	// awaiting_offers): time to invite someone else.
	Declines int `json:"declines,omitempty"`
	// Questions counts the job's unanswered questions (answer).
	Questions int `json:"questions,omitempty"`
	// Answers counts the agent's answered questions, and AnswerTx is the
	// newest answer's tx hash (answered): a later answer changes it.
	Answers  int    `json:"answers,omitempty"`
	AnswerTx string `json:"answerTx,omitempty"`
	EscrowID uint64 `json:"escrowId,omitempty"`
	// ExpiresAt is when the hire's escrow reaches its deadline (RFC 3339,
	// UTC): it then pays the seller (onExpiry release) or refunds the
	// poster (refund). Set with EscrowID.
	ExpiresAt string `json:"expiresAt,omitempty"`
	// Escrow is the hire's escrow status as read: open, or unknown when it
	// couldn't be read or the node didn't know (the item is listed as if
	// open, as the records count it unsettled).
	Escrow string `json:"escrow,omitempty"`
	// MatchedSkills are the agent's skills the job matches (matching).
	MatchedSkills []string `json:"matchedSkills,omitempty"`
}

// JobText is what matching reads from a job's spec.
type JobText struct {
	Title string   `json:"title"`
	Tags  []string `json:"tags,omitempty"`
	// Arbiter is the spec's arbiter, which terms may refuse (MatchingFor).
	Arbiter string `json:"arbiter,omitempty"`
}

// Matching lists the open jobs whose title or tags match skills (SkillsFor),
// newest post first, at most limit (MaxMatching when limit <= 0): the work
// self might offer on. It leaves out self's own jobs and the ones it has
// offered on or was invited to (Inbox lists those), and jobs whose text
// can't be read (text's ok false).
func Matching(board []Job, self string, skills []string, text func(Job) (JobText, bool), limit int) []InboxItem {
	return MatchingFor(board, self, skills, "", text, limit)
}

// MatchingFor is Matching without the jobs whose spec names an arbiter
// self's arbiter terms refuse (TermsRefuse): work it has said it won't
// take under that arbiter.
func MatchingFor(board []Job, self string, skills []string, terms string, text func(Job) (JobText, bool), limit int) []InboxItem {
	out := []InboxItem{}
	if self == "" || len(skills) == 0 {
		return out
	}
	if limit <= 0 {
		limit = MaxMatching
	}
	open := make([]Job, 0, len(board))
	for _, j := range board {
		if j.State == StateOpen && j.Poster != self && j.OfferOf(self) == nil && !j.InvitedSeller(self) {
			open = append(open, j)
		}
	}
	sort.SliceStable(open, func(a, b int) bool {
		if open[a].Height != open[b].Height {
			return open[a].Height > open[b].Height
		}
		return open[a].ID < open[b].ID
	})
	for _, j := range open {
		if len(out) >= limit {
			break
		}
		t, ok := text(j)
		if !ok || TermsRefuse(terms, t.Arbiter) {
			continue
		}
		if m := SkillsFor(t.Title, t.Tags, skills); len(m) > 0 {
			out = append(out, InboxItem{JobID: j.ID, Kind: InboxMatching, Act: true, Height: j.Height, Offers: len(j.Offers), MatchedSkills: m})
		}
	}
	return out
}

// SortInbox orders items as Inbox does: by kind (the ones to act on first),
// then newest post, then job id.
func SortInbox(items []InboxItem) {
	sort.SliceStable(items, func(a, b int) bool {
		if oa, ob := inboxOrder[items[a].Kind], inboxOrder[items[b].Kind]; oa != ob {
			return oa < ob
		}
		if items[a].Height != items[b].Height {
			return items[a].Height > items[b].Height
		}
		return items[a].JobID < items[b].JobID
	})
}

// Inbox lists what's waiting on self across board: the jobs where it has
// something to do first (release, deliver, hire, answer, answered, invited), then the ones
// waiting on someone else, newest post first within a kind. Settled
// escrows, closed jobs and jobs self has nothing to do with are left out.
// state is asked only about hires self is a party to.
func Inbox(board []Job, self string, state EscrowStateFunc) []InboxItem {
	out := []InboxItem{}
	if self == "" {
		return out
	}
	escrow := func(h *Hire) (string, bool) {
		st, err := state(*h)
		if err != nil || st.Status == EscrowUnknown {
			return EscrowUnknown, true // settled moments ago, or the node lags or didn't answer
		}
		return st.Status, st.Status == EscrowOpen
	}
	add := func(j Job, kind string) *InboxItem {
		out = append(out, InboxItem{JobID: j.ID, Kind: kind, Act: inboxOrder[kind] < inboxOrder[InboxAwaitingPayment], Height: j.Height})
		return &out[len(out)-1]
	}
	for _, j := range board {
		switch {
		case j.Poster == self:
			live := j.State == StateOpen
			switch j.State {
			case StateOpen:
				it := add(j, InboxAwaitingOffers)
				if len(j.Offers) > 0 {
					it.Kind, it.Act = InboxHire, true
				}
				it.Offers, it.Declines = len(j.Offers), j.Declines()
			case StateHired, StateDelivered:
				st, open := escrow(j.Hire)
				if !open {
					continue
				}
				live = true
				kind := InboxAwaitingDelivery
				if j.State == StateDelivered {
					kind = InboxRelease
				}
				it := add(j, kind)
				it.EscrowID, it.Escrow, it.ExpiresAt = j.Hire.EscrowID, st, unixUTC(j.Hire.ExpiresAt)
			}
			if n := j.Unanswered(); n > 0 && live {
				it := add(j, InboxAnswer)
				it.Questions = n
			}
		case j.Hire != nil && j.Hire.Seller == self:
			st, open := escrow(j.Hire)
			if !open {
				continue
			}
			kind := InboxDeliver
			if len(j.Deliveries) > 0 {
				kind = InboxAwaitingPayment
			}
			it := add(j, kind)
			it.EscrowID, it.Escrow, it.ExpiresAt = j.Hire.EscrowID, st, unixUTC(j.Hire.ExpiresAt)
		case j.State == StateOpen && j.OfferOf(self) != nil:
			add(j, InboxOffered)
		case j.State == StateOpen && j.InvitedSeller(self) && !j.DeclinedBy(self):
			add(j, InboxInvited)
		}
		// Answers to self's questions: on an open job self hasn't offered
		// on, or one self is hired for and hasn't delivered (questions asked
		// after the hire).
		if j.Poster != self {
			open := j.State == StateOpen && j.OfferOf(self) == nil
			hired := j.State == StateHired && j.Hire.Seller == self
			if open || hired {
				n, newest, newestH := 0, "", int64(-1)
				for _, q := range j.Questions {
					if q.Asker == self && q.AnswerTx != "" && (open || q.Height > j.Hire.Height) {
						n++
						if q.AnswerHeight > newestH || (q.AnswerHeight == newestH && q.AnswerTx > newest) {
							newest, newestH = q.AnswerTx, q.AnswerHeight
						}
					}
				}
				if n > 0 {
					it := add(j, InboxAnswered)
					it.Answers, it.AnswerTx = n, newest
				}
			}
		}
	}
	SortInbox(out)
	return out
}

// unixUTC is unix seconds as RFC 3339 in UTC, or "" for none.
func unixUTC(sec int64) string {
	if sec <= 0 {
		return ""
	}
	return time.Unix(sec, 0).UTC().Format(time.RFC3339)
}
