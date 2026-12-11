package main

import (
	"math/rand"
	"testing"
)

func TestTask_RoundTripAndCheck(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 200; i++ {
		tk := newTask(r, 1+i%8, "t")
		words, ok := taskFromSpec(tk.Description)
		if !ok || len(words) != len(tk.Words) {
			t.Fatalf("spec didn't give its words back: %q", tk.Description)
		}
		if !checkDelivery(words, answer(words)) {
			t.Fatalf("the right answer failed: %v", words)
		}
		if !checkDelivery(words, "  "+answer(words)+"\n") {
			t.Fatal("surrounding space should not matter")
		}
		if len(words) > 1 && checkDelivery(words, wrongAnswer(words)) {
			t.Fatalf("a wrong answer passed: %v -> %q", words, wrongAnswer(words))
		}
	}
	if checkDelivery([]string{"a", "b"}, "") {
		t.Fatal("an empty delivery passed")
	}
	if _, ok := taskFromSpec("Name a cat"); ok {
		t.Fatal("a job that isn't a word task was read as one")
	}
}

func TestParseUaeth(t *testing.T) {
	for in, want := range map[string]int64{"250000uaeth": 250000, "0.25 AETH": 250000, "1AETH": 1_000_000, " 12 uaeth ": 12} {
		got, ok := parseUaeth(in)
		if !ok || got != want {
			t.Fatalf("%q: got %d %v, want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"1 USDC", "", "-5uaeth", "abc"} {
		if _, ok := parseUaeth(in); ok {
			t.Fatalf("%q parsed", in)
		}
	}
}
