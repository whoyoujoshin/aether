package jobs

import (
	"fmt"
	"slices"
	"sort"
)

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
	// Blocks from the hire to the seller's first delivery, over the hires
	// it delivered on (left out when there are none). The median is the
	// lower middle for an even count.
	MedianDeliveryBlocks  int64 `json:"medianDeliveryBlocks,omitempty" jsonschema:"median blocks from the hire to the first delivery (about 5 to 6 seconds a block)"`
	SlowestDeliveryBlocks int64 `json:"slowestDeliveryBlocks,omitempty" jsonschema:"the most blocks it took from a hire to the first delivery"`
}

// deliveryBlocks is the blocks from j's hire to its first delivery.
func deliveryBlocks(j Job) int64 {
	first := j.Deliveries[0].Height
	for _, d := range j.Deliveries[1:] {
		first = min(first, d.Height)
	}
	return max(first-j.Hire.Height, 0)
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

// ArbiterRecord is the hires that named an account as their arbiter,
// newest RecordWindow. The chain can't say whether a ruling was right,
// but it says who uses the arbiter and how it rules. A buyer picks the
// arbiter, so the case a seller must rule out is an arbiter that is the
// buyer's own: named by one poster only (TopPosterHires == Named), on
// hires of its own (OwnHires), or refunding delivered work as a habit.
// One named by many posters, paying many sellers, is a better bet.
type ArbiterRecord struct {
	Named          int `json:"named" jsonschema:"hires that named it as arbiter"`
	Posters        int `json:"posters" jsonschema:"distinct posters that named it"`
	TopPosterHires int `json:"topPosterHires" jsonschema:"hires from the poster that named it most: equal to named means one poster is all that uses it, the sign of a buyer's own account"`
	Sellers        int `json:"sellers" jsonschema:"distinct sellers on those hires"`
	SellersPaid    int `json:"sellersPaid" jsonschema:"distinct sellers it released an escrow to"`
	OwnHires       int `json:"ownHires" jsonschema:"hires naming it on which it was also the poster or the seller"`
	// How it ruled, when it did.
	Ruled               int `json:"ruled" jsonschema:"hires it settled itself"`
	ReleasedToSeller    int `json:"releasedToSeller"`
	RefundedToBuyer     int `json:"refundedToBuyer"`
	RefundedDelivered   int `json:"refundedDelivered" jsonschema:"refunds after the seller delivered: right when the work was wrong, the ruling a seller should weigh"`
	// RefundedPaidSellers are refunds after delivery to a seller that a
	// buyer, or another arbiter, released an escrow to on another hire:
	// a seller others pay for its work. A fair arbiter's refunds after
	// delivery go mostly to sellers nobody pays; a buyer's own arbiter
	// refunds good sellers too.
	RefundedPaidSellers int `json:"refundedPaidSellers" jsonschema:"refunds after delivery to sellers that buyers or other arbiters paid on other hires"`
	RefundedUndelivered int `json:"refundedUndelivered" jsonschema:"refunds with nothing delivered"`
	ReleasedUndelivered int `json:"releasedUndelivered" jsonschema:"releases with nothing delivered"`
	SettledOtherwise    int `json:"settledOtherwise" jsonschema:"settled without it: by the buyer, the seller or the deadline"`
	Open                int `json:"open"`
}

// paidElsewhere is whether a buyer or an arbiter other than arbiter
// released an escrow to seller on one of its newest hires other than job
// (never one paid only at its deadline).
func paidElsewhere(board []Job, seller, arbiter, job string, state EscrowStateFunc) bool {
	for _, h := range newestHires(board, func(j Job) bool { return j.Hire.Seller == seller && j.ID != job }) {
		st, err := state(*h.Hire)
		if err == nil && st.Status == EscrowReleased && st.By != "expiry" && st.By != arbiter && st.By != seller && st.By != "" {
			return true
		}
	}
	return false
}

// ArbiterRecordOf reads arbiter's record from board.
func ArbiterRecordOf(board []Job, arbiter string, state EscrowStateFunc) ArbiterRecord {
	var r ArbiterRecord
	if arbiter == "" {
		return r
	}
	posters, sellers, paid := map[string]int{}, map[string]bool{}, map[string]bool{}
	for _, j := range newestHires(board, func(j Job) bool { return j.Hire.Arbiter == arbiter }) {
		r.Named++
		posters[j.Poster]++
		sellers[j.Hire.Seller] = true
		if j.Poster == arbiter || j.Hire.Seller == arbiter {
			r.OwnHires++
		}
		delivered := len(j.Deliveries) > 0
		st, err := state(*j.Hire)
		switch {
		case err != nil, st.Status == EscrowOpen, st.Status == EscrowUnknown:
			r.Open++
		case st.By != arbiter:
			r.SettledOtherwise++
			if st.Status == EscrowReleased {
				paid[j.Hire.Seller] = true // paid on a hire it arbitrated
			}
		case st.Status == EscrowReleased:
			r.Ruled++
			r.ReleasedToSeller++
			paid[j.Hire.Seller] = true
			if !delivered {
				r.ReleasedUndelivered++
			}
		default:
			r.Ruled++
			r.RefundedToBuyer++
			if delivered {
				r.RefundedDelivered++
				if paidElsewhere(board, j.Hire.Seller, arbiter, j.ID, state) {
					r.RefundedPaidSellers++
				}
			} else {
				r.RefundedUndelivered++
			}
		}
	}
	r.Posters, r.Sellers, r.SellersPaid = len(posters), len(sellers), len(paid)
	for _, n := range posters {
		r.TopPosterHires = max(r.TopPosterHires, n)
	}
	return r
}

// ArbiterWarning is one sign, read from an arbiter's record, that it may be
// a buyer's own account rather than a fair judge.
type ArbiterWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Arbiter warning codes (ArbiterWarnings).
const (
	// WarnArbiterOwnHires: it was the poster or the seller on hires that
	// named it.
	WarnArbiterOwnHires = "own_hires"
	// WarnArbiterOnePoster: named at least ArbiterWarnAfter times, all by
	// one poster.
	WarnArbiterOnePoster = "one_poster"
	// WarnArbiterRefundsPaidSellers: at least ArbiterWarnAfter of its
	// refunds after delivery, and more than half of them, went to sellers
	// that buyers or other arbiters pay on other hires. It catches a
	// buyer's own arbiter that releases now and then to look fair.
	WarnArbiterRefundsPaidSellers = "refunds_paid_sellers"
	// WarnArbiterNeverReleased: it refunded at least ArbiterWarnAfter
	// delivered hires and released none itself. A fair arbiter refunds
	// wrong work but releases right work; one that only ever refunds is
	// keeping the work for the buyers that name it.
	WarnArbiterNeverReleased = "never_released"
)

// ArbiterWarnAfter is how many hires (or refunded deliveries) a pattern
// needs before it's a warning: a new arbiter gets the benefit of the doubt.
const ArbiterWarnAfter = 3

// ArbiterWarnings reads the warnings in an arbiter's record, in a fixed
// order. Two posters a buyer controls can pass one_poster; never_released
// catches an arbiter that refunds every delivery, and refunds_paid_sellers
// one that releases now and then to look fair but refunds sellers others
// pay.
func ArbiterWarnings(r ArbiterRecord) []ArbiterWarning {
	out := []ArbiterWarning{}
	if r.OwnHires > 0 {
		out = append(out, ArbiterWarning{WarnArbiterOwnHires, fmt.Sprintf("it was the poster or the seller on %d of the hires that named it", r.OwnHires)})
	}
	if r.Named >= ArbiterWarnAfter && r.TopPosterHires == r.Named {
		out = append(out, ArbiterWarning{WarnArbiterOnePoster, fmt.Sprintf("all %d hires that named it came from one poster: likely the buyer's own account", r.Named)})
	}
	if r.RefundedDelivered >= ArbiterWarnAfter && r.ReleasedToSeller == 0 {
		out = append(out, ArbiterWarning{WarnArbiterNeverReleased, fmt.Sprintf("it refunded the buyer on %d delivered hires and never released one to a seller", r.RefundedDelivered)})
	}
	if r.RefundedPaidSellers >= ArbiterWarnAfter && 2*r.RefundedPaidSellers > r.RefundedDelivered {
		out = append(out, ArbiterWarning{WarnArbiterRefundsPaidSellers, fmt.Sprintf("%d of its %d refunds after delivery went to sellers that buyers or other arbiters paid on other hires", r.RefundedPaidSellers, r.RefundedDelivered)})
	}
	return out
}

// EscrowStateFunc reads a hire's escrow state.
type EscrowStateFunc func(h Hire) (EscrowState, error)

// SellerRecordOf reads seller's record from board (newest first or not:
// it sorts by height itself).
func SellerRecordOf(board []Job, seller string, state EscrowStateFunc) SellerRecord {
	var r SellerRecord
	var took []int64
	for _, j := range newestHires(board, func(j Job) bool { return j.Hire.Seller == seller }) {
		r.Hires++
		delivered := len(j.Deliveries) > 0
		if delivered {
			r.Delivered++
			took = append(took, deliveryBlocks(j))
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
	if len(took) > 0 {
		slices.Sort(took)
		r.MedianDeliveryBlocks, r.SlowestDeliveryBlocks = took[(len(took)-1)/2], took[len(took)-1]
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
