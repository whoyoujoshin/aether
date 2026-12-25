package x402

import (
	"context"
	"sync"
	"testing"
)

func FuzzClaimKey(f *testing.F) {
	f.Add("cosmos:aether-1", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	f.Add("", "")
	f.Add("n", "not-a-hash")
	f.Fuzz(func(t *testing.T, network, hash string) {
		err := validKey(network, hash)
		c := NewMemoryClaims()
		_, _, cerr := c.Create(context.Background(), Claim{Network: network, TxHash: hash, SettlementID: "s", Intent: "i", State: ClaimPending})
		if err != nil && cerr == nil {
			t.Fatal("Create accepted a key validKey refused")
		}
		if err == nil && cerr != nil {
			t.Fatalf("Create refused a valid key: %v", cerr)
		}
	})
}

func FuzzMemoryClaimsConcurrent(f *testing.F) {
	f.Add(uint8(4), "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	f.Fuzz(func(t *testing.T, n uint8, hash string) {
		if err := validKey("cosmos:aether-1", hash); err != nil {
			return
		}
		if n == 0 {
			n = 1
		}
		if n > 16 {
			n = 16
		}
		c := NewMemoryClaims()
		var wg sync.WaitGroup
		created := make([]bool, n)
		wg.Add(int(n))
		for i := 0; i < int(n); i++ {
			go func(i int) {
				defer wg.Done()
				_, ok, err := c.Create(context.Background(), Claim{
					Network: "cosmos:aether-1", TxHash: hash, SettlementID: "s", Intent: "i", State: ClaimPending,
				})
				if err != nil {
					t.Errorf("Create: %v", err)
					return
				}
				created[i] = ok
			}(i)
		}
		wg.Wait()
		wins := 0
		for _, ok := range created {
			if ok {
				wins++
			}
		}
		if wins != 1 {
			t.Fatalf("%d creators won, want 1", wins)
		}
	})
}

func TestFileClaims_ConcurrentCreateExactlyOneWins(t *testing.T) {
	dir := t.TempDir()
	claims, err := OpenFileClaims(dir)
	if err != nil {
		t.Fatal(err)
	}
	hash := "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	const n = 8
	var wg sync.WaitGroup
	wins := make(chan bool, n)
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			_, created, err := claims.Create(context.Background(), Claim{
				Network: "cosmos:aether-1", TxHash: hash, SettlementID: "s", Intent: "i", State: ClaimPending,
			})
			if err != nil {
				t.Errorf("Create: %v", err)
				return
			}
			wins <- created
		}()
	}
	wg.Wait()
	close(wins)
	got := 0
	for c := range wins {
		if c {
			got++
		}
	}
	if got != 1 {
		t.Fatalf("%d file creates won, want 1", got)
	}
}
