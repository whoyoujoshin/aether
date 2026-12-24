package jobs

import "sort"

// Inbox kinds: what's waiting on an agent across the board. The first
// five ask it to act; the last three only say what it's waiting for.
const (
	InboxRelease          = "release"           // poster: a delivery is in and the escrow is open
	InboxDeliver          = "deliver"           // hired seller: nothing delivered yet, escrow open
	InboxHire             = "hire"              // poster: an open job has offers
	InboxInvited          = "invited"           // the poster invited you and you haven't offered
	InboxAwaitingPayment  = "awaiting_payment"  // hired seller: delivered, escrow still open
	InboxAwaitingDelivery = "awaiting_delivery" // poster: hired, nothing delivered yet
	InboxAwaitingOffers   = "awaiting_offers"   // poster: an open job with no offers
	InboxOffered          = "offered"           // you offered on an open job; the poster hasn't hired
)

var inboxOrder = map[string]int{InboxRelease: 0, InboxDeliver: 1, InboxHire: 2, InboxInvited: 3,
	InboxAwaitingPayment: 4, InboxAwaitingDelivery: 5, InboxAwaitingOffers: 6, InboxOffered: 7}

// InboxItem is one job waiting on the agent, or that it's waiting on.
type InboxItem struct {
	JobID string `json:"jobId"`
	Kind  string `json:"kind"`
	// Act is true for kinds that ask this agent to do something.
	Act    bool  `json:"act"`
	Height int64 `json:"height" jsonschema:"the job's post"`
	// Offers counts the job's offers (hire, awaiting_offers).
	Offers   int    `json:"offers,omitempty"`
	EscrowID uint64 `json:"escrowId,omitempty"`
	// Escrow is the hire's escrow status as read: open, or unknown when it
	// couldn't be read or the node didn't know (the item is listed as if
	// open, as the records count it unsettled).
	Escrow string `json:"escrow,omitempty"`
}

// Inbox lists what's waiting on self across board: the jobs where it has
// something to do first (release, deliver, hire, invited), then the ones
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
			switch j.State {
			case StateOpen:
				it := add(j, InboxAwaitingOffers)
				if len(j.Offers) > 0 {
					it.Kind, it.Act = InboxHire, true
				}
				it.Offers = len(j.Offers)
			case StateHired, StateDelivered:
				st, open := escrow(j.Hire)
				if !open {
					continue
				}
				kind := InboxAwaitingDelivery
				if j.State == StateDelivered {
					kind = InboxRelease
				}
				it := add(j, kind)
				it.EscrowID, it.Escrow = j.Hire.EscrowID, st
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
			it.EscrowID, it.Escrow = j.Hire.EscrowID, st
		case j.State == StateOpen && j.OfferOf(self) != nil:
			add(j, InboxOffered)
		case j.State == StateOpen && j.InvitedSeller(self):
			add(j, InboxInvited)
		}
	}
	sort.SliceStable(out, func(a, b int) bool {
		if oa, ob := inboxOrder[out[a].Kind], inboxOrder[out[b].Kind]; oa != ob {
			return oa < ob
		}
		if out[a].Height != out[b].Height {
			return out[a].Height > out[b].Height
		}
		return out[a].JobID < out[b].JobID
	})
	return out
}
