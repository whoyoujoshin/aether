package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x/pow"
)

func TestBudget_BoundariesFollowTheEntryLimit(t *testing.T) {
	// 10% a boundary: 40% is the first step over a third, 70% over two thirds.
	require.EqualValues(t, 1_000, pow.SeatEntryLimitBps)
	require.EqualValues(t, 4, boundariesToPass(1, 3, pow.SeatEntryLimitBps))
	require.EqualValues(t, 7, boundariesToPass(2, 3, pow.SeatEntryLimitBps))
	// Exactly reaching the share isn't passing it.
	require.EqualValues(t, 6, boundariesToPass(1, 2, 1_000))
	require.EqualValues(t, 3, boundariesToPass(1, 2, 2_500))
}

func TestBudget_DataFile(t *testing.T) {
	d, err := securityBudgetData()
	require.NoError(t, err)
	_, err = time.Parse("2006-01-02", d.Updated)
	require.NoError(t, err, "updated is a date")
	require.Len(t, d.Prices, 3, "three providers")
	for _, p := range d.Prices {
		for _, date := range []string{p.Checked, p.PriceListDate} {
			_, err := time.Parse("2006-01-02", date)
			require.NoError(t, err, "%s: every price carries its dates", p.Provider)
		}
		require.NotEmpty(t, p.Source, p.Provider)
		require.InDelta(t, p.OnDemandUSD/float64(p.VCPUs), p.OnDemandPerVCPUHour, 1e-12)
		require.Less(t, p.SpotPerVCPUHour, p.OnDemandPerVCPUHour, "%s: spot under on-demand", p.Provider)
	}
	for _, h := range d.HashRates {
		_, err := time.Parse("2006-01-02", h.Measured)
		require.NoError(t, err, "%s: every hash rate carries the date it was measured", h.ID)
		require.NotEmpty(t, h.Source, h.ID)
	}
	typical, ok := d.hashRate("typical")
	require.True(t, ok)
	best, ok := d.hashRate("best")
	require.True(t, ok)
	require.Less(t, typical.PerVCPU, best.PerVCPU)
	for _, h := range d.HashRates {
		require.LessOrEqual(t, h.PerVCPU, best.PerVCPU, "best is the fastest measured")
	}
	require.NotEmpty(t, d.HashRateCaveat)
	require.NotEmpty(t, d.PriceCaveat)
}

func TestBudget_DataFileRefusesWhatItCannotUse(t *testing.T) {
	_, err := parseBudgetData([]byte(`{"hashRates":[{"use":"typical","hashesPerSecondPerThread":1},{"use":"best","hashesPerSecondPerThread":2}],"prices":[]}`))
	require.ErrorContains(t, err, "no prices")
	_, err = parseBudgetData([]byte(`{"hashRates":[{"use":"typical","hashesPerSecondPerThread":1}],"prices":[{"provider":"a","vcpus":2,"onDemandUsdPerHour":1,"spotUsdPerHour":0.5}]}`))
	require.ErrorContains(t, err, "best")
	_, err = parseBudgetData([]byte(`{"prices":[{"provider":"a","vcpus":0,"onDemandUsdPerHour":1,"spotUsdPerHour":0.5}]}`))
	require.ErrorContains(t, err, "positive")
}

// testBudgetData: r_typical 1,000, r_best 4,000; on-demand a vCPU-hour
// 0.03 / 0.05 / 0.08 (median 0.05, B), spot 0.02 / 0.01 / 0.04 (lowest
// 0.01, B).
func testBudgetData(t *testing.T) budgetData {
	t.Helper()
	d, err := parseBudgetData([]byte(`{
	  "updated": "2026-12-31",
	  "hashRates": [
	    {"id": "slow", "hashesPerSecondPerThread": 1000, "measured": "2026-12-06", "use": "typical"},
	    {"id": "fast", "hashesPerSecondPerThread": 4000, "measured": "2026-10-31", "use": "best"}
	  ],
	  "hashRateCaveat": "hc",
	  "prices": [
	    {"provider": "A", "instance": "a", "vcpus": 100, "onDemandUsdPerHour": 3, "spotUsdPerHour": 2, "checked": "2026-12-31"},
	    {"provider": "B", "instance": "b", "vcpus": 100, "onDemandUsdPerHour": 5, "spotUsdPerHour": 1, "checked": "2026-12-30"},
	    {"provider": "C", "instance": "c", "vcpus": 100, "onDemandUsdPerHour": 8, "spotUsdPerHour": 4, "checked": "2026-12-29", "placeholder": true}
	  ],
	  "priceCaveat": "pc"
	}`))
	require.NoError(t, err)
	return d
}

var budgetT0 = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

// epochOf is epoch e, an hour long, where miner a did workA and miner b
// workB (both seated) and an unregistered miner workU.
func epochOf(e int64, workA, workB, workU int64) budgetEpoch {
	start := budgetT0.Add(time.Duration(e) * time.Hour)
	return budgetEpoch{
		Epoch: e, Start: start, End: start.Add(time.Hour),
		Seated:   big.NewInt(workA + workB),
		All:      big.NewInt(workA + workB + workU),
		BySeated: map[string]*big.Int{"a": big.NewInt(workA), "b": big.NewInt(workB)},
	}
}

func TestBudget_Formula(t *testing.T) {
	d := testBudgetData(t)
	// Epochs 10..12 are the newest: seated work 3.6e9 an hour each, so
	// H_h = 1,000,000 H/s; a did three quarters of it. Epochs 5..7 are the
	// slowest run: 0.9e9 an hour, 250,000 H/s. Unregistered work adds 10%
	// to "all" and nothing to H_h.
	var epochs []budgetEpoch
	for e := int64(3); e <= 12; e++ {
		switch {
		case e >= 5 && e <= 7:
			epochs = append(epochs, epochOf(e, 600e6, 300e6, 0))
		default:
			epochs = append(epochs, epochOf(e, 2_700e6, 900e6, 360e6))
		}
	}
	now := budgetT0.Add(13*time.Hour + 20*time.Minute)
	out := computeSecurityBudget("aether-1", 13*1440+480, 13, 1440, now, epochs, "epochs", true, 0, d)

	require.True(t, out.Applies)
	require.False(t, out.MergedWorkSeats)
	require.EqualValues(t, 7, out.Rule.ControlBoundaries)
	require.EqualValues(t, 4, out.Rule.HaltBoundaries)
	require.EqualValues(t, 3, out.Rule.WindowEpochs)
	require.EqualValues(t, 9_000, out.Rule.SigningProofBps)

	hr := out.HashRate
	require.InDelta(t, 1e6, hr.SeatedHashesPerSecond, 1e-6)
	require.InDelta(t, 1.1e6, hr.AllHashesPerSecond, 1e-6)
	require.InDelta(t, 250_000, hr.ExcludingLargestHashesPerSecond, 1e-6)
	require.Equal(t, "a", hr.LargestMiner)
	require.InDelta(t, 0.75, hr.LargestMinerShare, 1e-12)
	require.EqualValues(t, 10, hr.FirstEpoch)
	require.EqualValues(t, 12, hr.LastEpoch)
	require.InDelta(t, 3600, hr.EpochSeconds, 1e-9)
	require.InDelta(t, 2.5, hr.BlockSeconds, 1e-9)
	require.InDelta(t, 250_000, hr.LowHashesPerSecond, 1e-6)
	require.EqualValues(t, 5, hr.LowFirstEpoch)
	require.EqualValues(t, 7, hr.LowLastEpoch)
	require.Len(t, hr.Epochs, 10)
	require.EqualValues(t, 12, hr.Epochs[0].Epoch, "newest first")

	// Over 2/3 needs more than twice the seated rate; over 1/3, half of it.
	require.InDelta(t, 2e6, out.Lines.ControlHashesPerSecond, 1e-6)
	require.InDelta(t, 5e5, out.Lines.HaltHashesPerSecond, 1e-6)
	require.InDelta(t, 5e5, out.Lines.ControlExcludingLargest, 1e-6)

	// B_central = (2 × 1e6 × 1.2) / 1,000 × 0.05 × 9 h = 2,400 vCPUs × 0.45 = 1,080.
	c := out.Central
	require.InDelta(t, 2.4e6, c.AttackerHashesPerSecond, 1e-6)
	require.InDelta(t, 2_400, c.VCPUs, 1e-9)
	require.InDelta(t, 0.05, c.USDPerVCPUHour, 1e-12)
	require.Equal(t, "B", c.Provider)
	require.Equal(t, "on-demand", c.PriceKind)
	require.InDelta(t, 9, c.Epochs, 1e-12)
	require.InDelta(t, 9, c.Hours, 1e-9)
	require.InDelta(t, 1_080, c.USD, 1e-6)
	require.False(t, c.Placeholder)
	require.Equal(t, "2026-12-30", c.PriceChecked)
	require.Equal(t, "slow", c.HashRateID)

	// B_low = (2 × 250,000) / 4,000 × 0.01 × 7 h = 125 vCPUs × 0.07 = 8.75.
	l := out.Low
	require.InDelta(t, 5e5, l.AttackerHashesPerSecond, 1e-6)
	require.InDelta(t, 125, l.VCPUs, 1e-9)
	require.InDelta(t, 0.01, l.USDPerVCPUHour, 1e-12)
	require.Equal(t, "spot", l.PriceKind)
	require.InDelta(t, 7, l.Hours, 1e-9)
	require.InDelta(t, 8.75, l.USD, 1e-9)
	require.Less(t, l.USD, c.USD)

	// The attacker's share at the control line is exactly two thirds: the
	// line is "more than".
	share := out.Lines.ControlHashesPerSecond / (out.Lines.ControlHashesPerSecond + hr.SeatedHashesPerSecond)
	require.InDelta(t, 2.0/3, share, 1e-12)
	halt := out.Lines.HaltHashesPerSecond / (out.Lines.HaltHashesPerSecond + hr.SeatedHashesPerSecond)
	require.InDelta(t, 1.0/3, halt, 1e-12)
}

func TestBudget_LowIgnoresEpochsBeforeTheLookbackAndGaps(t *testing.T) {
	d := testBudgetData(t)
	day := int64(24)
	var epochs []budgetEpoch
	// A very slow run more than 7 days before now, and a slow pair with a
	// gap between them (not one window).
	for e := int64(0); e < 3; e++ {
		epochs = append(epochs, epochOf(e, 1e6, 1e6, 0))
	}
	last := 9 * day
	for e := last - 6; e <= last; e++ {
		if e == last-4 {
			continue // an epoch that couldn't be read
		}
		w := int64(1_800e6)
		if e == last-5 || e == last-3 {
			w = 18e6
		}
		epochs = append(epochs, epochOf(e, w, w, 0))
	}
	now := budgetT0.Add(time.Duration(last+1) * time.Hour)
	out := computeSecurityBudget("aether-1", 1, last+1, 1440, now, epochs, "epochs", true, 0, d)
	require.InDelta(t, 1e6, out.HashRate.SeatedHashesPerSecond, 1e-6)
	// The lowest whole window is epochs last-3..last-1: (18e6+2×1,800e6)×2 / 3 h.
	require.InDelta(t, (18e6+2*1_800e6)*2/10_800.0, out.HashRate.LowHashesPerSecond, 1e-6)
	require.EqualValues(t, last-3, out.HashRate.LowFirstEpoch)
}

func TestBudget_PlaceholderPriceIsMarked(t *testing.T) {
	d := testBudgetData(t)
	d.Prices[1].Placeholder = true
	out := computeSecurityBudget("aether-1", 1, 4, 1440, budgetT0.Add(5*time.Hour), []budgetEpoch{epochOf(3, 1e9, 1e9, 0)}, "epochs", false, 0, d)
	require.True(t, out.Central.Placeholder)
	require.True(t, out.Low.Placeholder)
}

func TestBudget_DoesNotApplyWhereMergedWorkSeats(t *testing.T) {
	d := testBudgetData(t)
	for chain, applies := range map[string]bool{"aether-1": true, "aether-rc-x": true, "aether-testnet-1": false, "devnet": false} {
		out := computeSecurityBudget(chain, 1, 4, 1440, budgetT0.Add(5*time.Hour), []budgetEpoch{epochOf(3, 1e9, 1e9, 0)}, "epochs", false, 0, d)
		require.Equal(t, applies, out.Applies, chain)
		require.Equal(t, !applies, out.MergedWorkSeats, chain)
	}
}

func TestBudget_CaveatsSayWhatIsLeftOut(t *testing.T) {
	c := budgetCaveats(testBudgetData(t))
	joined := fmt.Sprint(c)
	for _, want := range []string{"not a guarantee", "already owns", "not been measured on a discrete GPU", "hc", "pc"} {
		require.Contains(t, joined, want)
	}
}

func TestBudget_EpochFromSeatWork(t *testing.T) {
	entries := []*pow.SeatWorkInfo{
		{Address: "a", EpochWork: "700", Eligible: true, MeetsBar: true},
		{Address: "b", EpochWork: "200", Eligible: true, MeetsBar: true},
		{Address: "small", EpochWork: "5", Eligible: true},
		{Address: "nokey", EpochWork: "95"},
		{Address: "idle", EpochWork: "0", Eligible: true, MeetsBar: true},
		{Address: "bad", EpochWork: "x", MeetsBar: true},
	}
	e := epochFromSeatWork(&pow.QuerySeatWorkResponse{Epoch: 7, Entries: entries}, budgetT0, budgetT0.Add(time.Hour))
	require.EqualValues(t, 7, e.Epoch)
	require.Equal(t, "900", e.Seated.String(), "only miners that clear the bar hold power")
	require.Equal(t, "1000", e.All.String())
	require.Len(t, e.BySeated, 2)

	// Nobody clears the bar: the eligible miners; nobody eligible: everyone.
	for _, en := range entries {
		en.MeetsBar = false
	}
	e = epochFromSeatWork(&pow.QuerySeatWorkResponse{Entries: entries}, budgetT0, budgetT0.Add(time.Hour))
	require.Equal(t, "905", e.Seated.String())
	for _, en := range entries {
		en.Eligible = false
	}
	e = epochFromSeatWork(&pow.QuerySeatWorkResponse{Entries: entries}, budgetT0, budgetT0.Add(time.Hour))
	require.Equal(t, "1000", e.Seated.String())
}

// fakeBudgetNode is a chain of 10-block epochs, 6 s a block (a minute an
// epoch), where in epoch e a seated miner proves work[e] hashes and an
// unregistered one 60.
type fakeBudgetNode struct {
	chainID string
	height  int64
	work    map[int64]int64
	// noHistoryBelow: SeatWork for heights under it fails (pruned state).
	noHistoryBelow int64
	down           bool
	tips, headers  int
	seatWorks      []int64       // heights asked
	block          chan struct{} // tip waits for it to close
}

const fakeEpochLen = 10

func (f *fakeBudgetNode) at(h int64) time.Time {
	return budgetT0.Add(time.Duration(h) * 6 * time.Second)
}

func (f *fakeBudgetNode) tip(context.Context) (string, int64, time.Time, error) {
	f.tips++
	if f.block != nil {
		<-f.block
	}
	if f.down {
		return "", 0, time.Time{}, errors.New("node down")
	}
	return f.chainID, f.height, f.at(f.height), nil
}

func (f *fakeBudgetNode) blockTime(_ context.Context, h int64) (time.Time, error) {
	f.headers++
	if f.down || h > f.height || h < 1 {
		return time.Time{}, errors.New("no such block")
	}
	return f.at(h), nil
}

func (f *fakeBudgetNode) workIn(e int64) int64 {
	if w, ok := f.work[e]; ok {
		return w
	}
	return 6_000
}

func (f *fakeBudgetNode) seatWork(_ context.Context, h int64) (*pow.QuerySeatWorkResponse, error) {
	f.seatWorks = append(f.seatWorks, h)
	if f.down {
		return nil, errors.New("node down")
	}
	if h == 0 {
		h = f.height
	} else if h < f.noHistoryBelow {
		return nil, errors.New("version does not exist")
	}
	e := h / fakeEpochLen
	// Work lands evenly over the epoch's blocks.
	done := func(total int64) string { return fmt.Sprint(total * (h%fakeEpochLen + 1) / fakeEpochLen) }
	first := max(e-2, 0)
	var window int64
	for w := first; w < e; w++ {
		window += f.workIn(w)
	}
	cur := f.workIn(e) * (h%fakeEpochLen + 1) / fakeEpochLen
	return &pow.QuerySeatWorkResponse{
		Epoch: e, FirstEpoch: first, SelectionHeight: (e+1)*fakeEpochLen - 1, SeatRule: true,
		Entries: []*pow.SeatWorkInfo{
			{Address: "aether1seated", EpochWork: done(f.workIn(e)), WindowWork: fmt.Sprint(window + cur), Eligible: true, MeetsBar: true},
			{Address: "aether1nokey", EpochWork: done(60), WindowWork: "180"},
		},
	}, nil
}

func TestBudgetReader_MeasuresEpochsAndReadsEachOnce(t *testing.T) {
	d := testBudgetData(t)
	// Tip in epoch 20. Epochs 12..14 were slow: 600 hashes a minute.
	f := &fakeBudgetNode{chainID: "aether-1", height: 205, work: map[int64]int64{12: 600, 13: 600, 14: 600}}
	r := &budgetReader{}
	now := time.Now()
	out, err := r.get(context.Background(), f, d, now)
	require.NoError(t, err)

	require.EqualValues(t, 20, out.Epoch)
	require.EqualValues(t, fakeEpochLen, out.Rule.EpochLength)
	require.Equal(t, "epochs", out.HashRate.Source)
	// 6,000 hashes an epoch of 60 s by the seated miner; 60 more by one
	// with no key, which holds no power.
	require.InDelta(t, 100, out.HashRate.SeatedHashesPerSecond, 1e-9)
	require.InDelta(t, 101, out.HashRate.AllHashesPerSecond, 1e-9)
	require.EqualValues(t, 17, out.HashRate.FirstEpoch)
	require.EqualValues(t, 19, out.HashRate.LastEpoch)
	require.InDelta(t, 60, out.HashRate.EpochSeconds, 1e-9)
	require.InDelta(t, 6, out.HashRate.BlockSeconds, 1e-9)
	require.InDelta(t, 10, out.HashRate.LowHashesPerSecond, 1e-9)
	require.EqualValues(t, 12, out.HashRate.LowFirstEpoch)
	require.EqualValues(t, 14, out.HashRate.LowLastEpoch)
	require.Equal(t, 20, out.HashRate.EpochsRead, "every finished epoch back to genesis")
	require.True(t, out.HashRate.LookbackComplete)
	require.Equal(t, "aether1seated", out.HashRate.LargestMiner)
	require.InDelta(t, 0, out.HashRate.ExcludingLargestHashesPerSecond, 1e-9)

	// Each finished epoch was read at its last block, once.
	require.Len(t, f.seatWorks, 21)
	require.EqualValues(t, 0, f.seatWorks[0])
	require.EqualValues(t, 199, f.seatWorks[1])
	require.EqualValues(t, 9, f.seatWorks[20])

	// B_central: 2×100×1.2 = 240 H/s → 1 vCPU (at 1,000) × 0.05 × 9 min.
	require.InDelta(t, 1, out.Central.VCPUs, 1e-12)
	require.InDelta(t, 0.05*9.0/60, out.Central.USD, 1e-12)
	// B_low: 2×10 = 20 H/s → 1 vCPU × 0.01 × 7 min.
	require.InDelta(t, 0.01*7.0/60, out.Low.USD, 1e-12)

	// Within the recheck interval nothing is asked of the node.
	tips, headers, sw := f.tips, f.headers, len(f.seatWorks)
	again, err := r.get(context.Background(), f, d, now.Add(budgetRecheck/2))
	require.NoError(t, err)
	require.Same(t, out, again)
	require.Equal(t, tips, f.tips)

	// After it, in the same epoch, only the height.
	f.height = 208
	again, err = r.get(context.Background(), f, d, now.Add(2*budgetRecheck))
	require.NoError(t, err)
	require.Same(t, out, again)
	require.Equal(t, tips+1, f.tips)
	require.Equal(t, headers, f.headers)
	require.Len(t, f.seatWorks, sw)

	// A new epoch: the live window and the one epoch that just finished.
	f.height = 212
	next, err := r.get(context.Background(), f, d, now.Add(4*budgetRecheck))
	require.NoError(t, err)
	require.EqualValues(t, 21, next.Epoch)
	require.EqualValues(t, 20, next.HashRate.LastEpoch)
	require.Equal(t, []int64{0, 209}, f.seatWorks[sw:])
	require.Equal(t, headers+1, f.headers, "one new boundary's time")

	// The node goes away: the last answer stands.
	f.down = true
	f.height = 225
	stale, err := r.get(context.Background(), f, d, now.Add(6*budgetRecheck))
	require.NoError(t, err)
	require.True(t, stale.Stale, "an earlier answer says so")
	require.False(t, next.Stale)
	require.Equal(t, next.GeneratedAt, stale.GeneratedAt)
	require.Equal(t, next.Central.USD, stale.Central.USD)
	// A down node is asked again after the usual wait, not by every request.
	tipsBefore := f.tips
	_, err = r.get(context.Background(), f, d, now.Add(6*budgetRecheck+time.Second))
	require.NoError(t, err)
	require.Equal(t, tipsBefore, f.tips)
	// Back again: a fresh answer, no longer stale.
	f.down = false
	back, err := r.get(context.Background(), f, d, now.Add(8*budgetRecheck))
	require.NoError(t, err)
	require.False(t, back.Stale)
	require.EqualValues(t, 22, back.Epoch)
}

func TestBudgetReader_FallsBackToTheLiveWindowWithoutHistory(t *testing.T) {
	d := testBudgetData(t)
	// A node that keeps no past state at all.
	f := &fakeBudgetNode{chainID: "aether-1", height: 205, noHistoryBelow: math.MaxInt64}
	r := &budgetReader{}
	out, err := r.get(context.Background(), f, d, time.Now())
	require.NoError(t, err)
	require.Equal(t, "window", out.HashRate.Source)
	require.False(t, out.HashRate.LookbackComplete)
	require.Equal(t, 0, out.HashRate.EpochsRead)
	require.Empty(t, out.HashRate.Epochs)
	require.EqualValues(t, 18, out.HashRate.FirstEpoch)
	require.EqualValues(t, 20, out.HashRate.LastEpoch)
	// Epochs 18 and 19 whole and 6 of 10 blocks of epoch 20: 15,600 hashes
	// over blocks 180..205 (150 s).
	require.InDelta(t, 15_600/150.0, out.HashRate.SeatedHashesPerSecond, 1e-9)
	require.InDelta(t, out.HashRate.SeatedHashesPerSecond, out.HashRate.LowHashesPerSecond, 1e-9, "no lookback: the low is the same rate")
	require.InDelta(t, 60, out.HashRate.EpochSeconds, 1e-9)
	require.InDelta(t, 9.0/60, out.Central.Hours, 1e-12)

	// It isn't settled: the next refresh asks again, and takes history
	// once the node has it.
	f.noHistoryBelow = 0
	out, err = r.get(context.Background(), f, d, time.Now().Add(2*budgetRecheck))
	require.NoError(t, err)
	require.Equal(t, "epochs", out.HashRate.Source)
	require.Equal(t, 20, out.HashRate.EpochsRead)
}

func TestBudgetReader_PartialHistoryIsNotCalledComplete(t *testing.T) {
	d := testBudgetData(t)
	// State kept only from block 150 on: epochs 15..19 can be read.
	f := &fakeBudgetNode{chainID: "aether-1", height: 205, noHistoryBelow: 150}
	r := &budgetReader{}
	out, err := r.get(context.Background(), f, d, time.Now())
	require.NoError(t, err)
	require.Equal(t, "epochs", out.HashRate.Source)
	require.Equal(t, 5, out.HashRate.EpochsRead)
	require.False(t, out.HashRate.LookbackComplete)
}

func TestBudgetReader_NodeDownWithNothingKept(t *testing.T) {
	r := &budgetReader{}
	_, err := r.get(context.Background(), &fakeBudgetNode{down: true}, testBudgetData(t), time.Now())
	require.Error(t, err)
}

func TestSecurityBudgetAPI(t *testing.T) {
	defer func(n budgetSource, r *budgetReader) { budgetNode, securityBudget = n, r }(budgetNode, securityBudget)
	budgetNode = &fakeBudgetNode{chainID: "aether-1", height: 205}
	securityBudget = &budgetReader{}

	rec := httptest.NewRecorder()
	handleSecurityBudget(rec, httptest.NewRequest(http.MethodGet, "/api/security-budget", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	var got struct {
		ChainID     string `json:"chainId"`
		Epoch       int64  `json:"epoch"`
		Applies     bool   `json:"applies"`
		DataUpdated string `json:"dataUpdated"`
		Rule        struct {
			ControlBoundaries int64 `json:"controlBoundaries"`
		} `json:"rule"`
		HashRate struct {
			Seated float64 `json:"seatedHashesPerSecond"`
		} `json:"hashRate"`
		Lines struct {
			Control float64 `json:"controlHashesPerSecond"`
			Halt    float64 `json:"haltHashesPerSecond"`
		} `json:"lines"`
		Central, Low struct {
			USD            float64 `json:"usd"`
			VCPUs          float64 `json:"vcpus"`
			USDPerVCPUHour float64 `json:"usdPerVcpuHour"`
			Hours          float64 `json:"hours"`
			PriceChecked   string  `json:"priceChecked"`
			Measured       string  `json:"hashRateMeasured"`
		}
		Prices []struct {
			Provider string  `json:"provider"`
			Checked  string  `json:"checked"`
			PerVCPU  float64 `json:"onDemandUsdPerVcpuHour"`
		} `json:"prices"`
		HashRates []struct {
			Measured string `json:"measured"`
		} `json:"hashRates"`
		Caveats []string `json:"caveats"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "aether-1", got.ChainID)
	require.EqualValues(t, 20, got.Epoch)
	require.True(t, got.Applies)
	require.EqualValues(t, 7, got.Rule.ControlBoundaries)
	require.InDelta(t, 100, got.HashRate.Seated, 1e-9)
	require.InDelta(t, 200, got.Lines.Control, 1e-9)
	require.InDelta(t, 50, got.Lines.Halt, 1e-9)
	d, err := securityBudgetData()
	require.NoError(t, err)
	require.Equal(t, d.Updated, got.DataUpdated)
	require.Len(t, got.Prices, len(d.Prices))
	require.Len(t, got.HashRates, len(d.HashRates))
	for _, b := range []struct {
		USD, VCPUs, USDPerVCPUHour, Hours float64
		PriceChecked, Measured            string
	}{
		{got.Central.USD, got.Central.VCPUs, got.Central.USDPerVCPUHour, got.Central.Hours, got.Central.PriceChecked, got.Central.Measured},
		{got.Low.USD, got.Low.VCPUs, got.Low.USDPerVCPUHour, got.Low.Hours, got.Low.PriceChecked, got.Low.Measured},
	} {
		require.Positive(t, b.USD)
		require.InDelta(t, b.VCPUs*b.USDPerVCPUHour*b.Hours, b.USD, 1e-9, "cost = vCPUs × price × time")
		require.NotEmpty(t, b.PriceChecked, "every bound names the date of its price")
		require.NotEmpty(t, b.Measured, "and of its hash rate")
	}
	require.Less(t, got.Low.USD, got.Central.USD)
	require.GreaterOrEqual(t, len(got.Caveats), 5)

	// A node that can't answer and nothing kept: 502, as the other routes.
	budgetNode = &fakeBudgetNode{down: true}
	securityBudget = &budgetReader{}
	rec = httptest.NewRecorder()
	handleSecurityBudget(rec, httptest.NewRequest(http.MethodGet, "/api/security-budget", nil))
	require.Equal(t, http.StatusBadGateway, rec.Code)
}

func TestSecurityBudget_ListedForAgentsAndCrawlers(t *testing.T) {
	req := httptest.NewRequest("GET", "/llms.txt", nil)
	req.Host = "explorer.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	handleLLMsTxt(rec, req)
	require.Contains(t, rec.Body.String(), "https://explorer.example/api/security-budget")
	require.Contains(t, sitemapPaths, "/security")
}

// The ramp: power may rise only 10 points a boundary, so the newcomer's
// window share has to be over 6.7, 16.7, ... 66.7% at boundaries 1..7.
func TestBudget_RampIsTheLeastWorkTheRuleAllows(t *testing.T) {
	ramp := budgetRamp(2, 3, 1000, 3)
	require.Len(t, ramp, 7)
	need := func(s float64) float64 { return 3 * s / (1 - s) }
	// Every boundary's window holds just what its share needs.
	for k := range ramp {
		var window float64
		for i := max(k-2, 0); i <= k; i++ {
			window += ramp[i]
		}
		require.InDelta(t, need(2.0/3-float64(6-k)*0.1), window, 1e-9, "boundary %d", k+1)
	}
	// And no schedule does less: windows 1, 2..4 and 5..7 don't overlap,
	// so the total is at least what those three need.
	total, peak := sumOf(ramp)
	require.InDelta(t, need(2.0/3-0.6)+need(2.0/3-0.3)+need(2.0/3), total, 1e-9)
	require.InDelta(t, 7.951, total, 0.001)
	require.Less(t, total, 14.0, "the full rate for seven epochs")
	require.InDelta(t, 2.937, peak, 0.001)

	halt := budgetRamp(1, 3, 1000, 3)
	require.Len(t, halt, 4)
	total, _ = sumOf(halt)
	require.InDelta(t, need(1.0/3-0.3)+need(1.0/3), total, 1e-9)
	require.InDelta(t, 1.603, total, 0.001)
}

func TestBudget_HaltAndRampArePriced(t *testing.T) {
	d := testBudgetData(t)
	// One epoch of an hour at 1,000,000 H/s seated.
	e := epochOf(3, 3_600_000_000, 0, 0)
	out := computeSecurityBudget("aether-1", 50, 4, 1440, e.End.Add(time.Minute), []budgetEpoch{e}, "epochs", true, 0, d)
	require.True(t, out.Measured)
	// Central halt: 1e6/2 × 1.2 = 600,000 H/s → 600 vCPUs × $0.05 × 6 h.
	require.EqualValues(t, 600, out.CentralHalt.VCPUs)
	require.EqualValues(t, 6, out.CentralHalt.Epochs)
	require.InDelta(t, 180, out.CentralHalt.USD, 1e-6)
	// Cheaper halt: 500,000 H/s → 125 vCPUs × $0.01 × 4 h.
	require.InDelta(t, 5, out.LowHalt.USD, 1e-6)
	require.Less(t, out.CentralHalt.USD, out.Central.USD)
	// One epoch of the seated rate: 1e6/4000 vCPUs × 1 h × $0.01 = $2.50.
	require.InDelta(t, out.Ramp.ControlWork*2.5, out.Ramp.ControlUSD, 1e-6)
	require.InDelta(t, out.Ramp.HaltWork*2.5, out.Ramp.HaltUSD, 1e-6)
	require.Less(t, out.Ramp.ControlUSD, out.Low.USD)
	require.Less(t, out.Ramp.HaltUSD, out.LowHalt.USD)
	require.EqualValues(t, 14, out.Ramp.ControlFlatWork)
}

func TestBudget_NoSeatedWorkIsNotAZeroDollarBudget(t *testing.T) {
	e := epochOf(3, 0, 0, 0)
	out := computeSecurityBudget("aether-1", 50, 4, 1440, e.End.Add(time.Minute), []budgetEpoch{e}, "epochs", true, 0, testBudgetData(t))
	require.False(t, out.Measured)
	require.Zero(t, out.Central.USD)
}

func TestBudget_OldPricesAreMarked(t *testing.T) {
	d := testBudgetData(t)
	e := epochOf(3, 1e9, 1e9, 0)
	at := func(s string) time.Time {
		ts, err := time.Parse("2006-01-02", s)
		require.NoError(t, err)
		return ts
	}
	old := e
	old.Start, old.End = at("2027-05-01").Add(-time.Hour), at("2027-05-01")
	out := computeSecurityBudget("aether-1", 50, 4, 1440, at("2027-05-01"), []budgetEpoch{old}, "epochs", true, 0, d)
	require.Equal(t, 122, out.Central.PriceAgeDays) // checked 2026-12-30
	require.True(t, out.Central.PriceStale)
	out = computeSecurityBudget("aether-1", 50, 4, 1440, at("2027-01-10"), []budgetEpoch{e}, "epochs", true, 0, d)
	require.False(t, out.Central.PriceStale)
	d.Prices[1].Checked = "soon"
	out = computeSecurityBudget("aether-1", 50, 4, 1440, at("2027-01-10"), []budgetEpoch{e}, "epochs", true, 0, d)
	require.True(t, out.Central.PriceStale, "a date that can't be read")
}

// A slow node holds up nobody past their own context, and one refresh
// serves everyone waiting.
func TestBudgetReader_WaitersGiveUpOnTheirOwnContext(t *testing.T) {
	d := testBudgetData(t)
	f := &fakeBudgetNode{chainID: "aether-1", height: 205, block: make(chan struct{})}
	r := &budgetReader{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := r.get(ctx, f, d, f.at(f.height))
	require.ErrorIs(t, err, context.DeadlineExceeded)

	// Two more callers join the refresh already running.
	type res struct {
		out *securityBudgetDTO
		err error
	}
	got := make(chan res, 2)
	for range 2 {
		go func() {
			out, err := r.get(context.Background(), f, d, f.at(f.height))
			got <- res{out, err}
		}()
	}
	time.Sleep(20 * time.Millisecond)
	close(f.block)
	for range 2 {
		g := <-got
		require.NoError(t, g.err)
		require.EqualValues(t, 20, g.out.Epoch)
	}
	require.Equal(t, 1, f.tips, "one refresh for all three")
}

// A miner over the 1% bar but past the top_k cut holds no seat, so its
// work is not seated work. Entries come in seating order.
func TestBudget_SeatedStopsAtTheTopKCut(t *testing.T) {
	sw := &pow.QuerySeatWorkResponse{Epoch: 4, TopK: 2, Entries: []*pow.SeatWorkInfo{
		{Address: "a", EpochWork: "500", Eligible: true, MeetsBar: true},
		{Address: "idle", EpochWork: "0", Eligible: true, MeetsBar: true}, // holds the second seat on earlier work
		{Address: "c", EpochWork: "300", Eligible: true, MeetsBar: true},  // over the bar, not seated
		{Address: "u", EpochWork: "900"},
	}}
	e := epochFromSeatWork(sw, budgetT0, budgetT0.Add(time.Hour))
	require.Equal(t, int64(500), e.Seated.Int64())
	require.Equal(t, int64(1700), e.All.Int64())
	require.NotContains(t, e.BySeated, "c")

	// The live-window fallback keeps the cut.
	require.Equal(t, int64(2), windowAsEpoch(sw).TopK)

	// A node that reports no top_k is taken to have no cut.
	sw.TopK = 0
	require.Equal(t, int64(800), epochFromSeatWork(sw, budgetT0, budgetT0.Add(time.Hour)).Seated.Int64())
}

// Every figure says it is a CPU estimate, in the API and not only in the
// caveats.
func TestBudget_EveryFigureIsLabelledCPUOnly(t *testing.T) {
	d := testBudgetData(t)
	out := computeSecurityBudget("aether-1", 100, 3, 1440, budgetT0, []budgetEpoch{epochOf(3, 3_600_000_000, 0, 0)}, "epochs", true, 3600, d)
	require.Equal(t, "CPU-only estimate: GPUs not measured", budgetHardware)
	for name, got := range map[string]string{
		"lines": out.Lines.Hardware, "central": out.Central.Hardware, "low": out.Low.Hardware,
		"centralHalt": out.CentralHalt.Hardware, "lowHalt": out.LowHalt.Hardware, "ramp": out.Ramp.Hardware,
	} {
		require.Equal(t, budgetHardware, got, name)
	}
}
