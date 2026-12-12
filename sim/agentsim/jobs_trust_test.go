package main

import "testing"

func TestTrustRecord(t *testing.T) {
	for _, c := range []struct {
		name string
		r    *arbiterRecord
		want bool
	}{
		{"no record", nil, false},
		{"new arbiter", &arbiterRecord{Named: 1, Posters: 1, TopPosterHires: 1}, true},
		{"second hire, one poster", &arbiterRecord{Named: 2, Posters: 1, TopPosterHires: 2}, true},
		{"one poster is all that uses it", &arbiterRecord{Named: 3, Posters: 1, TopPosterHires: 3}, false},
		{"many posters", &arbiterRecord{Named: 12, Posters: 3, TopPosterHires: 5}, true},
		{"a party to its own hires", &arbiterRecord{Named: 12, Posters: 3, TopPosterHires: 5, OwnHires: 1}, false},
	} {
		if got := trustRecord(c.r); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
