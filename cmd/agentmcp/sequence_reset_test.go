package main

import (
	"testing"
	"time"
)

// A transaction the node took into its mempool and then dropped without
// landing (a losing find's sender's later transactions fail the recheck
// after the next block) must stop counting once a refusal says what the
// node expects; otherwise every later transaction repeats the refusal.
// Seen on a 100-minute devnet run: half the agents stuck for good at
// "account sequence mismatch, expected 644, got 648".
func TestNextSequence_ForgetsDroppedAfterARefusal(t *testing.T) {
	const from = "aether1agent"
	defer func() { delete(seqResets, from); delete(minerNextSeq, from) }()
	old := time.Now().Add(-time.Minute)
	st := &agentState{Sends: map[string]*sendRecord{
		"a": {From: from, Sequence: 644, Accepted: true, CreatedAt: old},
		"b": {From: from, Sequence: 645, Accepted: true, CreatedAt: old},
		"c": {From: "aether1someoneelse", Sequence: 900, Accepted: true, CreatedAt: old},
	}}
	minerNextSeq[from] = 648

	if got := st.nextSequence(from, 644); got != 648 {
		t.Fatalf("before any refusal: %d, want 648 (counts the mempool)", got)
	}
	noteSequenceRefusal(from, 32, "account sequence mismatch, expected 644, got 648: incorrect account sequence")
	if got := st.nextSequence(from, 644); got != 644 {
		t.Fatalf("after the refusal: %d, want 644", got)
	}

	// A transaction made after the refusal counts again.
	st.Sends["d"] = &sendRecord{From: from, Sequence: 644, Accepted: true, CreatedAt: time.Now().Add(time.Second)}
	if got := st.nextSequence(from, 644); got != 645 {
		t.Fatalf("after a new send at 644: %d, want 645", got)
	}

	// Any other refusal changes nothing.
	noteSequenceRefusal(from, 5, "insufficient funds")
	if got := st.nextSequence(from, 644); got != 645 {
		t.Fatalf("after another refusal: %d, want 645", got)
	}
}

// The miner's count goes down too, so minerSequence picks the expected
// sequence on the retry.
func TestMinerSequence_RetriesAtTheExpectedSequence(t *testing.T) {
	const from = "aether1miner"
	defer func() { delete(seqResets, from); delete(minerNextSeq, from) }()
	minerNextSeq[from] = 40
	stateMu.Lock()
	resetSequence(from, 38)
	stateMu.Unlock()
	var used uint64
	minerSequence(from)(38, func(seq uint64) bool { used = seq; return true })
	if used != 38 {
		t.Fatalf("signed at %d, want 38", used)
	}
	if minerNextSeq[from] != 39 {
		t.Fatalf("next %d, want 39", minerNextSeq[from])
	}
}
