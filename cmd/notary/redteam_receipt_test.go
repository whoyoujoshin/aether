package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A hash can be notarized under any number of agent labels, each a leaf.
// The free GET /receipt?hash= answered with a receipt for every one of
// them, each costing a walk of its whole batch (about 8,000 SHA-256 for a
// full batch) under the service's lock: one free request for a hash with a
// batch's worth of labels cost seconds of CPU and megabytes of answer, as
// often as anyone asked. The answer is bounded now; a caller names the
// agent to get one label's receipt.
func TestRedteam_ReceiptLookupIsBounded(t *testing.T) {
	c := newFakeChain()
	s := newTestService(t, c, t.TempDir())
	h := &handler{svc: s, wait: time.Second, publicURL: "https://n.example", verifySlots: make(chan struct{}, 4)}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()

	hash := sum("one document, many labels")
	const labels = 600
	for i := 0; i < labels; i++ {
		if _, err := s.add(hash, fmt.Sprintf("agent-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	if err := s.step(ctx); err != nil {
		t.Fatal(err)
	}
	c.mine()
	if err := s.step(ctx); err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get(srv.URL + fmt.Sprintf("/receipt?hash=%x", hash))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Receipts []json.RawMessage `json:"receipts"`
		More     int               `json:"more"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.Receipts) > maxReceiptsPerLookup {
		t.Fatalf("one free GET /receipt returned %d receipts (each a walk of the whole batch); at most %d", len(out.Receipts), maxReceiptsPerLookup)
	}
	if out.More != labels-maxReceiptsPerLookup {
		t.Fatalf("more = %d, want %d left out", out.More, labels-maxReceiptsPerLookup)
	}

	// Naming the agent still gets that label's receipt, however many there are.
	resp2, err := http.Get(srv.URL + fmt.Sprintf("/receipt?hash=%x&agent=agent-%d", hash, labels-1))
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	out.Receipts = nil
	if err := json.NewDecoder(resp2.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if resp2.StatusCode != http.StatusOK || len(out.Receipts) != 1 {
		t.Fatalf("with ?agent=: HTTP %d, %d receipts", resp2.StatusCode, len(out.Receipts))
	}
}
