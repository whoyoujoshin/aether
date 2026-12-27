package main

import (
	"fmt"
	"testing"
)

// SVC-5: the opener's only limit on how much one caller takes is the
// per-caller window, keyed by the caller's whole IP address. One IPv6
// customer holds a /64 (2^64 addresses), so it is 2^64 callers, and
// proof of work is optional on /request. One host empties the opener.
func TestSVC5_OneIPv6SubnetIsNotOneCaller(t *testing.T) {
	const callerLimit = 3
	f, chain, _ := testServer(t, callerLimit)
	f.opener = true
	f.amountUaeth = openerAmountUaeth

	funded := 0
	for i := 0; i < 40; i++ {
		// 40 source addresses inside one /64, a new account address each time.
		from := fmt.Sprintf("[2001:db8:1:2::%x]", i+1)
		r := do(t, f, "POST", "/request", single(addr(100+i)), from)
		if r.status == 200 && r.body.Success {
			funded++
		}
	}
	chain.mu.Lock()
	sends := len(chain.sends)
	chain.mu.Unlock()
	if funded > callerLimit {
		t.Fatalf("one IPv6 /64 was funded %d times (%d sends) with a caller limit of %d and no proof of work", funded, sends, callerLimit)
	}
}
