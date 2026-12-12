package session

import "testing"

func TestExpectedSequence(t *testing.T) {
	for _, c := range []struct {
		log  string
		want uint64
		ok   bool
	}{
		{"account sequence mismatch, expected 644, got 648: incorrect account sequence", 644, true},
		{"account sequence mismatch, expected 0, got 2: incorrect account sequence", 0, true},
		{"insufficient fees", 0, false},
		{"", 0, false},
	} {
		got, ok := ExpectedSequence(c.log)
		if got != c.want || ok != c.ok {
			t.Errorf("%q: %d %v, want %d %v", c.log, got, ok, c.want, c.ok)
		}
	}
}
