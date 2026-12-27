package x402gateway

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x402"
)

// The record of a served authorization must outlive the authorization,
// whatever its validBefore: never a time in the past for one that is
// still valid, never a wrapped one.
func TestAudit3_EVMRedeemedUntilClamps(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	const yearOneToEpoch = 62135596800 // time.Time counts seconds from the year 1
	prev := time.Time{}
	for _, before := range []int64{
		math.MinInt64, math.MinInt64 + 1, -yearOneToEpoch - 1, -3601, -3600, -1, 0, 1, 3600,
		now.Unix() - 1, now.Unix(), now.Unix() + 120, 4102444800, 253402300800,
		1<<62 - 3601, 1<<62 - 3600, 1<<62 - 3599, 1<<62 - 1, 1 << 62, 1<<62 + 1,
		math.MaxInt64 - yearOneToEpoch - 3601, math.MaxInt64 - yearOneToEpoch - 3600, math.MaxInt64 - yearOneToEpoch - 1,
		math.MaxInt64 - yearOneToEpoch, math.MaxInt64 - yearOneToEpoch + 1,
		math.MaxInt64 - 3601, math.MaxInt64 - 3600, math.MaxInt64 - 3599, math.MaxInt64 - 1, math.MaxInt64,
	} {
		until := x402.EVMRedeemedUntil(before)
		require.Falsef(t, until.Before(prev), "validBefore %d: until %v goes back from %v", before, until, prev)
		prev = until
		require.GreaterOrEqualf(t, until.Unix(), int64(3600), "validBefore %d: until wrapped to %d", before, until.Unix())
		if before >= now.Unix() {
			// Still valid now: the record must be too, in every way a
			// store asks (a time comparison, or the Unix seconds it saved).
			require.Truef(t, until.After(now), "validBefore %d: until %v is not after now", before, until)
			require.Greaterf(t, until.Unix(), now.Unix(), "validBefore %d", before)
			require.Truef(t, until.Sub(now) > 0, "validBefore %d", before)
		}
		if before >= 0 && before <= 1<<62-3600 {
			require.Equalf(t, before+3600, until.Unix(), "validBefore %d: an hour past it", before)
		}
		if before > 1<<62-3600 {
			require.Equalf(t, int64(1)<<62, until.Unix(), "validBefore %d: clamped", before)
		}
		if before <= 0 {
			require.Equalf(t, int64(3600), until.Unix(), "validBefore %d: long expired", before)
		}
	}
}
