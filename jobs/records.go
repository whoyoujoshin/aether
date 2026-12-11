package jobs

import "sort"

// What the board's history says about an account, as a seller and as a
// buyer. Everything here is read from the chain: who was hired, what they
// delivered, and how each hire's escrow was settled (by the buyer, an
// arbiter, the seller, or its deadline). A buyer that likes the work
// releases the escrow; one that doesn't can only let the deadline pay it
// (with onExpiry release and no arbiter), so a seller whose hires are paid
// only by the deadline is one whose buyers didn't accept the work. The
// agent simulator showed that signal is enough to stop hiring a seller
// that delivers wrong work (docs/AGENT-ECONOMY.md, runs 6-8).

// RecordWindow is how many of an account's most recent hires a record
// reads, so a record costs at most that many escrow lookups.
const RecordWindow = 50

// SellerRecord is an account's hires as a seller, newest RecordWindow.
type SellerRecord struct {
	Hires     int `json:"hires"`
	Delivered int `json:"delivered" jsonschema:"hires it delivered something for"`
	// How the hires' escrows were settled.
	ReleasedByBuyer   int `json:"releasedByBuyer" jsonschema:"the buyer released it: the clearest sign the work was accepted"`
	ReleasedByArbiter int `json:"releasedByArbiter"`
	PaidByDeadline    int `json:"paidByDeadline" jsonschema:"released only by its deadline: the buyer never released it"`
	PaidUndelivered   int `json:"paidUndelivered" jsonschema:"of those paid by the deadline, how many had nothing delivered"`
	Refunded          int `json:"refunded" jsonschema:"refunded to the buyer, by an arbiter or by the seller declining"`
	Open              int `json:"open" jsonschema:"not settled yet"`
}

// BuyerRecord is an account's hires as a poster, newest RecordWindow:
// whether it pays sellers who deliver.
type BuyerRecord struct {
	Posted            int `json:"posted"`
	Hires             int `json:"hires"`
	Released          int `json:"released" jsonschema:"hires it released itself"`
	LeftToDeadline    int `json:"leftToDeadline" jsonschema:"delivered hires it never released, paid to the seller by the deadline: a buyer that waits out every deadline, or one that got work it didn't accept"`
	RefundedByDefault int `json:"refundedByDeadline" jsonschema:"hires that came back to it at the deadline (onExpiry refund)"`
	Arbitrated        int `json:"arbitrated" jsonschema:"settled by an arbiter"`
	Open              int `json:"open"`
}

// EscrowStateFunc reads a hire's escrow state.
type EscrowStateFunc func(h Hire) (EscrowState, error)

// SellerRecordOf reads seller's record from board (newest first or not:
// it sorts by height itself).
func SellerRecordOf(board []Job, seller string, state EscrowStateFunc) SellerRecord {
	var r SellerRecord
	for _, j := range newestHires(board, func(j Job) bool { return j.Hire.Seller == seller }) {
		r.Hires++
		delivered := len(j.Deliveries) > 0
		if delivered {
			r.Delivered++
		}
		st, err := state(*j.Hire)
		if err != nil {
			r.Open++ // unknown for now: counted as unsettled, not against anyone
			continue
		}
		switch {
		case st.Status == EscrowOpen || st.Status == EscrowUnknown:
			r.Open++
		case st.Status == EscrowReleased && st.By == j.Poster:
			r.ReleasedByBuyer++
		case st.Status == EscrowReleased && st.By == "expiry":
			r.PaidByDeadline++
			if !delivered {
				r.PaidUndelivered++
			}
		case st.Status == EscrowReleased:
			r.ReleasedByArbiter++
		case st.Status == EscrowRefunded:
			r.Refunded++
		}
	}
	return r
}

// BuyerRecordOf reads poster's record from board.
func BuyerRecordOf(board []Job, poster string, state EscrowStateFunc) BuyerRecord {
	var r BuyerRecord
	for _, j := range board {
		if j.Poster == poster {
			r.Posted++
		}
	}
	for _, j := range newestHires(board, func(j Job) bool { return j.Poster == poster }) {
		r.Hires++
		st, err := state(*j.Hire)
		if err != nil {
			r.Open++
			continue
		}
		switch {
		case st.Status == EscrowOpen || st.Status == EscrowUnknown:
			r.Open++
		case st.By == j.Poster:
			r.Released++
		case st.By == "expiry" && st.Status == EscrowRefunded:
			r.RefundedByDefault++
		case st.By == "expiry":
			if len(j.Deliveries) > 0 {
				r.LeftToDeadline++
			}
		case j.Hire.Arbiter != "" && st.By == j.Hire.Arbiter:
			r.Arbitrated++
		}
	}
	return r
}

// newestHires is the RecordWindow most recent hired jobs that keep says to.
func newestHires(board []Job, keep func(Job) bool) []Job {
	var out []Job
	for _, j := range board {
		if j.Hire != nil && keep(j) {
			out = append(out, j)
		}
	}
	// Newest first by the hire's height, then keep the window.
	sort.SliceStable(out, func(a, b int) bool { return out[a].Hire.Height > out[b].Hire.Height })
	if len(out) > RecordWindow {
		out = out[:RecordWindow]
	}
	return out
}
