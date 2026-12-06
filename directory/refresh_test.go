package directory

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// okFetch answers every URL with a manifest payable to payee.
func okFetch(payee string, calls *atomic.Int32) Fetcher {
	return func(context.Context, string) (*paywall.Manifest, error) {
		calls.Add(1)
		return &paywall.Manifest{X402Version: paywall.X402Version, Network: "aether-1", PayTo: payee, Price: "1"}, nil
	}
}

// A refresh fetches at most MaxResolve manifests, the newest listings.
func TestDirectory_FetchesAtMostMaxResolve(t *testing.T) {
	seller := addr("seller")
	var payments []wallet.IncomingPayment
	for i := 1; i <= MaxResolve+50; i++ {
		payments = append(payments, pay(int64(i), seller, AnnouncePrefix+fmt.Sprintf("https://s%d.example", i), 1, 0))
	}
	var calls atomic.Int32
	d := &Directory{Network: "aether-1", Fetch: okFetch(seller, &calls),
		Scan: func() ([]wallet.IncomingPayment, error) { return payments, nil }}
	got, err := d.Listings(context.Background())
	require.NoError(t, err)
	require.Equal(t, int32(MaxResolve), calls.Load())
	require.Len(t, got, MaxResolve)
	require.Equal(t, int64(MaxResolve+50), got[0].Height, "the newest are kept")
}

// While one caller refreshes, another gets the last list at once instead
// of queueing behind it.
func TestDirectory_ServesTheLastListDuringARefresh(t *testing.T) {
	seller := addr("seller")
	var calls atomic.Int32
	release := make(chan struct{})
	slow := false
	d := &Directory{Network: "aether-1", TTL: time.Millisecond,
		Scan: func() ([]wallet.IncomingPayment, error) {
			return []wallet.IncomingPayment{pay(1, seller, AnnouncePrefix+"https://a.example", 1, 0)}, nil
		},
	}
	fetch := okFetch(seller, &calls)
	d.Fetch = func(ctx context.Context, u string) (*paywall.Manifest, error) {
		if slow {
			<-release
		}
		return fetch(ctx, u)
	}
	first, err := d.Listings(context.Background())
	require.NoError(t, err)
	require.Len(t, first, 1)

	time.Sleep(5 * time.Millisecond) // past the TTL
	slow = true
	done := make(chan struct{})
	go func() { _, _ = d.Listings(context.Background()); close(done) }()
	time.Sleep(20 * time.Millisecond) // the refresh is now waiting on the fetch

	start := time.Now()
	got, err := d.Listings(context.Background())
	require.NoError(t, err)
	require.Len(t, got, 1, "the last list")
	require.Less(t, time.Since(start), 10*time.Millisecond, "not queued behind the refresh")
	close(release)
	<-done
}

// A caller that hangs up mid-refresh doesn't cancel the fetches, so the
// cache isn't left empty for everyone else.
func TestDirectory_CallerCancelDoesNotEmptyTheList(t *testing.T) {
	seller := addr("seller")
	var calls atomic.Int32
	d := &Directory{Network: "aether-1",
		Scan: func() ([]wallet.IncomingPayment, error) {
			return []wallet.IncomingPayment{pay(1, seller, AnnouncePrefix+"https://a.example", 1, 0)}, nil
		},
	}
	fetch := okFetch(seller, &calls)
	d.Fetch = func(ctx context.Context, u string) (*paywall.Manifest, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return fetch(ctx, u)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := d.Listings(ctx)
	require.NoError(t, err)
	require.Len(t, got, 1)
}
