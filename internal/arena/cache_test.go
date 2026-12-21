package arena

import (
	"testing"
	"time"
)

func TestCache_TTLAndForever(t *testing.T) {
	c := NewCache()
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	c.Put("a", "one")
	if v, ok := c.Get("a", time.Second); !ok || v.(string) != "one" {
		t.Fatal("fresh miss")
	}
	now = now.Add(2 * time.Second)
	if _, ok := c.Get("a", time.Second); ok {
		t.Fatal("stale hit")
	}
	c.Put("b", 7)
	now = now.Add(time.Hour)
	if v, ok := c.Get("b", 0); !ok || v.(int) != 7 {
		t.Fatal("forever ttl")
	}
}

func TestGetOrFetch_Caches(t *testing.T) {
	c := NewCache()
	n := 0
	fetch := func() (string, error) {
		n++
		return "v", nil
	}
	a, err := GetOrFetch(c, "k", time.Minute, fetch)
	if err != nil || a != "v" {
		t.Fatal(err, a)
	}
	b, err := GetOrFetch(c, "k", time.Minute, fetch)
	if err != nil || b != "v" || n != 1 {
		t.Fatalf("fetch count %d", n)
	}
}
