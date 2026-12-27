package loop

import (
	"errors"
	"github.com/whoyoujoshin/aether/relayer/guarded"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/relayer"
)

func TestAssess(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	interval, warn := 6*time.Second, 24*time.Hour

	_, err := Assess(Health{}, now, interval, warn)
	require.ErrorContains(t, err, "no successful cycle yet")

	h := Health{LastSuccess: now.Add(-10 * time.Second), ClientExpires: now.Add(48 * time.Hour)}
	got, err := Assess(h, now, interval, warn)
	require.NoError(t, err)
	require.True(t, got.OK)

	h.LastSuccess = now.Add(-time.Minute)
	_, err = Assess(h, now, interval, warn)
	require.ErrorContains(t, err, "recently")

	h.LastSuccess = now
	h.ClientExpires = now.Add(time.Hour)
	_, err = Assess(h, now, interval, warn)
	require.ErrorContains(t, err, "expires soon")
}

func TestStatusRecord(t *testing.T) {
	var st Status
	st.Record(&guarded.Report{Sent: relayer.PlanResult{Update: true, Packets: 2, Acks: 1}}, time.Time{}, nil)
	st.Record(nil, time.Time{}, errors.New("rpc down"))
	h := st.Snapshot()
	require.Equal(t, Counts{Updates: 1, Packets: 2, Acks: 1, Successes: 1, Failures: 1}, h.Relayed)
	require.Equal(t, "rpc down", h.LastError)

	st.Record(&guarded.Report{}, time.Time{}, nil)
	require.Empty(t, st.Snapshot().LastError, "a successful cycle clears the error")
}

func TestBackoff(t *testing.T) {
	for _, c := range []struct {
		failures int
		want     time.Duration
	}{{0, 6 * time.Second}, {1, 12 * time.Second}, {3, 48 * time.Second}, {7, 10 * time.Minute}, {1000, 10 * time.Minute}} {
		if got := Backoff(6*time.Second, 10*time.Minute, c.failures); got != c.want {
			t.Errorf("backoff after %d failures = %s, want %s", c.failures, got, c.want)
		}
	}
}
