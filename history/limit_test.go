package history

import (
	"context"
	"testing"

	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A full server refuses the next search at once with Unavailable, before it
// touches the database (Store is nil here), and takes searches again as soon
// as one finishes.
func TestLimit_RefusesWhenBusy(t *testing.T) {
	s := NewServer(nil, nil, nil)
	s.Limit(2)
	r1, err := s.acquire()
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.acquire()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetTxsEvent(context.Background(), &txtypes.GetTxsEventRequest{Query: "tx.height=5"}); status.Code(err) != codes.Unavailable {
		t.Fatalf("GetTxsEvent while full: %v, want Unavailable", err)
	}
	if _, err := s.GetTx(context.Background(), &txtypes.GetTxRequest{Hash: "AB"}); status.Code(err) != codes.Unavailable {
		t.Fatalf("GetTx while full: %v, want Unavailable", err)
	}
	r1()
	r3, err := s.acquire()
	if err != nil {
		t.Fatalf("after one finished: %v", err)
	}
	r2()
	r3()
	if len(s.slots) != 0 {
		t.Fatalf("%d slots still taken", len(s.slots))
	}
}

// A bad query is still InvalidArgument when the server is full: refusals
// that cost nothing don't take a slot.
func TestLimit_BadQueryBeforeSlot(t *testing.T) {
	s := NewServer(nil, nil, nil)
	s.Limit(1)
	release, _ := s.acquire()
	defer release()
	if _, err := s.GetTxsEvent(context.Background(), &txtypes.GetTxsEventRequest{Query: "tx.gas>1"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad query while full: %v, want InvalidArgument", err)
	}
}

func TestLimit_ZeroIsUnlimited(t *testing.T) {
	s := NewServer(nil, nil, nil)
	s.Limit(0)
	for i := 0; i < 100; i++ {
		if _, err := s.acquire(); err != nil {
			t.Fatal(err)
		}
	}
}
