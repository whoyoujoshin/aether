package jobs

import (
	"errors"
	"fmt"
	"testing"
)

func hiredJob(id, poster, seller string, escrowID uint64, height int64, delivered bool, arbiter string) Job {
	j := Job{ID: id, Poster: poster, State: StateHired, Hire: &Hire{EscrowID: escrowID, Seller: seller, Arbiter: arbiter, Height: height}}
	if delivered {
		j.State = StateDelivered
		j.Deliveries = []Delivery{{Hash: "h", Height: height + 1}}
	}
	return j
}

func TestRecords(t *testing.T) {
	states := map[uint64]EscrowState{
		1: {Status: EscrowReleased, By: "buyer1"},
		2: {Status: EscrowReleased, By: "expiry"},
		3: {Status: EscrowReleased, By: "expiry"}, // nothing delivered
		4: {Status: EscrowRefunded, By: "arb"},
		5: {Status: EscrowOpen},
		6: {Status: EscrowReleased, By: "arb"},
		7: {Status: EscrowRefunded, By: "expiry"},
	}
	state := func(h Hire) (EscrowState, error) {
		if h.EscrowID == 99 {
			return EscrowState{}, errors.New("node down")
		}
		return states[h.EscrowID], nil
	}
	board := []Job{
		hiredJob("a", "buyer1", "seller", 1, 10, true, ""),
		hiredJob("b", "buyer1", "seller", 2, 11, true, ""),
		hiredJob("c", "buyer2", "seller", 3, 12, false, ""),
		hiredJob("d", "buyer2", "seller", 4, 13, true, "arb"),
		hiredJob("e", "buyer1", "seller", 5, 14, false, ""),
		hiredJob("f", "buyer2", "seller", 6, 15, true, "arb"),
		hiredJob("g", "buyer1", "seller", 7, 16, true, ""),
		hiredJob("h", "buyer1", "seller", 99, 17, true, ""),
		hiredJob("i", "buyer1", "other", 1, 18, true, ""),
		{ID: "j", Poster: "buyer1", State: StateOpen},
	}
	s := SellerRecordOf(board, "seller", state)
	want := SellerRecord{Hires: 8, Delivered: 6, ReleasedByBuyer: 1, ReleasedByArbiter: 1, PaidByDeadline: 2, PaidUndelivered: 1, Refunded: 2, Open: 2}
	if s != want {
		t.Fatalf("seller record\n got %+v\nwant %+v", s, want)
	}
	b := BuyerRecordOf(board, "buyer1", state)
	// buyer1: a released itself, b left to the deadline (delivered), e open,
	// g refunded to it at the deadline, h unreadable (open), i released
	// (escrow 1, by buyer1); it posted a..j minus the buyer2 ones.
	wantB := BuyerRecord{Posted: 7, Hires: 6, Released: 2, LeftToDeadline: 1, RefundedByDefault: 1, Open: 2}
	if b != wantB {
		t.Fatalf("buyer record\n got %+v\nwant %+v", b, wantB)
	}
	b2 := BuyerRecordOf(board, "buyer2", state)
	if b2.Arbitrated != 2 || b2.Hires != 3 {
		t.Fatalf("buyer2 %+v", b2)
	}
}

func TestRecords_ReadOnlyTheNewestWindow(t *testing.T) {
	var board []Job
	for i := 0; i < RecordWindow+30; i++ {
		board = append(board, hiredJob(fmt.Sprint(i), "b", "s", uint64(i+1), int64(i), true, ""))
	}
	asked := map[uint64]bool{}
	r := SellerRecordOf(board, "s", func(h Hire) (EscrowState, error) {
		asked[h.EscrowID] = true
		return EscrowState{Status: EscrowReleased, By: "b"}, nil
	})
	if r.Hires != RecordWindow || len(asked) != RecordWindow || asked[1] || !asked[uint64(RecordWindow+30)] {
		t.Fatalf("hires %d, lookups %d, oldest asked %v, newest asked %v", r.Hires, len(asked), asked[1], asked[uint64(RecordWindow+30)])
	}
}
