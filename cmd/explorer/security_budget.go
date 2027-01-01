package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	grpctypes "github.com/cosmos/cosmos-sdk/types/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/pow"
)

// --- GET /api/security-budget ---
//
// What it would cost, in rented CPUs, to take more than two thirds of the
// voting power through the seat rule (x/pow/seats.go). On a fresh chain
// only native work seats anyone, and power follows each seated address's
// share of the last pow.SeatWorkWindowEpochs epochs' work. So a newcomer
// hashing at H_a against seated miners hashing at H_h heads for
// H_a/(H_a+H_h) of the power: over 2/3 needs H_a > 2·H_h, over 1/3 (enough
// to stop blocks) needs H_a > H_h/2. Power moves at most
// pow.SeatEntryLimitBps of the total per epoch, so over 2/3 takes at least
// seven boundaries, and the newcomer has to keep hashing, and signing,
// through all of them.
//
//	cost = H_a / r × p × T
//
// with r the hash rate of one rented vCPU, p the price of a vCPU-hour and T
// the time. H_h is measured: x/pow's SeatWork query gives each epoch's work
// in expected scrypt hashes, and block times give the epoch's length. r and
// p can't come from the chain: they're in security_budget_data.json, each
// with its source and date.
//
// It is a rental-cost estimate, not a guarantee, and it says nothing about
// hardware someone already owns or about GPUs (the page says so).
//
// Read-only: it applies the rule's arithmetic to what the node reports and
// changes nothing.

//go:embed security_budget_data.json
var securityBudgetDataJSON []byte

type budgetHashRate struct {
	ID       string  `json:"id"`
	Label    string  `json:"label"`
	PerVCPU  float64 `json:"hashesPerSecondPerThread"`
	Measured string  `json:"measured"` // date
	Source   string  `json:"source"`
	// "typical" (the central estimate's r), "best" (the cheaper case's) or "".
	Use string `json:"use"`
}

type budgetPrice struct {
	Provider      string  `json:"provider"`
	Instance      string  `json:"instance"`
	Region        string  `json:"region"`
	VCPUs         int     `json:"vcpus"`
	OnDemandUSD   float64 `json:"onDemandUsdPerHour"`
	SpotUSD       float64 `json:"spotUsdPerHour"`
	Checked       string  `json:"checked"`       // the date someone read the price
	PriceListDate string  `json:"priceListDate"` // the date the source says its prices are from
	Source        string  `json:"source"`
	// True for a figure nobody has checked: the page marks every number
	// worked out from it.
	Placeholder bool `json:"placeholder"`
	// Worked out from the above.
	OnDemandPerVCPUHour float64 `json:"onDemandUsdPerVcpuHour"`
	SpotPerVCPUHour     float64 `json:"spotUsdPerVcpuHour"`
}

type budgetData struct {
	Updated        string           `json:"updated"`
	HashRates      []budgetHashRate `json:"hashRates"`
	HashRateCaveat string           `json:"hashRateCaveat"`
	Prices         []budgetPrice    `json:"prices"`
	PriceCaveat    string           `json:"priceCaveat"`
}

func parseBudgetData(bz []byte) (budgetData, error) {
	var d budgetData
	if err := json.Unmarshal(bz, &d); err != nil {
		return d, err
	}
	for i := range d.Prices {
		p := &d.Prices[i]
		if p.VCPUs <= 0 || p.OnDemandUSD <= 0 || p.SpotUSD <= 0 {
			return d, fmt.Errorf("price %s %s: vcpus and both prices must be positive", p.Provider, p.Instance)
		}
		p.OnDemandPerVCPUHour = p.OnDemandUSD / float64(p.VCPUs)
		p.SpotPerVCPUHour = p.SpotUSD / float64(p.VCPUs)
	}
	if len(d.Prices) == 0 {
		return d, fmt.Errorf("no prices")
	}
	if _, ok := d.hashRate("typical"); !ok {
		return d, fmt.Errorf("no hash rate marked typical")
	}
	if _, ok := d.hashRate("best"); !ok {
		return d, fmt.Errorf("no hash rate marked best")
	}
	return d, nil
}

func (d budgetData) hashRate(use string) (budgetHashRate, bool) {
	for _, h := range d.HashRates {
		if h.Use == use && h.PerVCPU > 0 {
			return h, true
		}
	}
	return budgetHashRate{}, false
}

// medianOnDemand is the provider in the middle by on-demand price a vCPU
// (the lower of the middle two when there's an even number).
func (d budgetData) medianOnDemand() budgetPrice {
	ps := append([]budgetPrice(nil), d.Prices...)
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].OnDemandPerVCPUHour < ps[j].OnDemandPerVCPUHour })
	return ps[(len(ps)-1)/2]
}

// cheapestSpot is the provider with the lowest spot price a vCPU.
func (d budgetData) cheapestSpot() budgetPrice {
	best := d.Prices[0]
	for _, p := range d.Prices[1:] {
		if p.SpotPerVCPUHour < best.SpotPerVCPUHour {
			best = p
		}
	}
	return best
}

var securityBudgetData = sync.OnceValues(func() (budgetData, error) {
	return parseBudgetData(securityBudgetDataJSON)
})

// The rule's numbers the estimate rests on.
const (
	// budgetCentralMargin: the central estimate's attacker hashes 20% over
	// the bare 2·H_h, since exactly 2·H_h only reaches two thirds.
	budgetCentralMargin = 1.2
	// budgetCentralExtraEpochs: the central estimate allows two epochs over
	// the fewest boundaries (filling the window, and a slow start).
	budgetCentralExtraEpochs = 2
	// budgetLookback is how far back the lowest hash rate is looked for.
	budgetLookback = 7 * 24 * time.Hour
	// budgetMaxEpochs caps the epochs read for that (7 days is about 81
	// epochs at 5.2 s blocks).
	budgetMaxEpochs = 240
	// budgetPriceStaleDays: a price read longer ago than this is marked.
	budgetPriceStaleDays = 90
)

// boundariesToPass is the fewest epoch boundaries for a newcomer's power
// to pass num/den of the total, moving stepBps of it per boundary.
func boundariesToPass(num, den, stepBps int64) int64 {
	if stepBps <= 0 {
		return 0
	}
	// The least n with n·stepBps/10000 > num/den.
	return num*10_000/(den*stepBps) + 1
}

// budgetRamp is the least work a newcomer needs in each epoch for its power
// to pass num/den at the earliest boundary, in units of what the seated
// miners do in one epoch. The rule only lets power rise stepBps of the total
// a boundary, so the full rate isn't needed from the start: at boundary k of
// n the newcomer's share of the window's work only has to be over
// num/den − (n−k)·step. A window share s needs window·s/(1−s) of work in
// the window; each epoch does what its window still lacks.
func budgetRamp(num, den, stepBps, window int64) []float64 {
	n := boundariesToPass(num, den, stepBps)
	out := make([]float64, 0, n)
	for k := int64(1); k <= n; k++ {
		s := float64(num)/float64(den) - float64(n-k)*float64(stepBps)/10_000
		var need float64
		if s > 0 {
			need = float64(window) * s / (1 - s)
		}
		for i := len(out) - 1; i >= 0 && i > len(out)-int(window); i-- {
			need -= out[i]
		}
		out = append(out, math.Max(need, 0))
	}
	return out
}

func sumOf(xs []float64) (sum, peak float64) {
	for _, x := range xs {
		sum += x
		peak = math.Max(peak, x)
	}
	return sum, peak
}

// budgetEpoch is one finished epoch's native seat work and how long it took.
type budgetEpoch struct {
	Epoch      int64
	Start, End time.Time
	// Seated: work by addresses the rule seats (a registered key, at
	// least the 1% bar, and within the top_k by window work). All: every
	// address's.
	Seated, All *big.Int
	// BySeated is each seated address's work.
	BySeated map[string]*big.Int
}

func (e budgetEpoch) seconds() float64 { return e.End.Sub(e.Start).Seconds() }

// epochFromSeatWork reads one epoch's work out of a SeatWork answer taken
// at that epoch's last block, applying the bar and the top_k cut as
// computeSeats does. If nobody clears the bar (the set then stays
// as it is), every eligible miner's work counts as seated, and failing
// that everyone's: an attacker has to beat somebody.
func epochFromSeatWork(sw *pow.QuerySeatWorkResponse, start, end time.Time) budgetEpoch {
	e := budgetEpoch{Epoch: sw.Epoch, Start: start, End: end, Seated: new(big.Int), All: new(big.Int), BySeated: map[string]*big.Int{}}
	pick := func(keep func(*pow.SeatWorkInfo) bool) {
		for _, en := range sw.Entries {
			w, ok := new(big.Int).SetString(en.EpochWork, 10)
			if !ok || w.Sign() <= 0 || !keep(en) {
				continue
			}
			e.Seated.Add(e.Seated, w)
			e.BySeated[en.Address] = w
		}
	}
	for _, en := range sw.Entries {
		if w, ok := new(big.Int).SetString(en.EpochWork, 10); ok && w.Sign() > 0 {
			e.All.Add(e.All, w)
		}
	}
	// Entries come in seating order, so the first top_k that meet the bar
	// are the ones the rule seats; a miner over the bar but past the cut
	// holds no power and isn't counted. A node that reports no top_k
	// (zero) is taken to have no cut.
	seats := int64(0)
	seatedSet := map[string]bool{}
	for _, en := range sw.Entries {
		if !en.MeetsBar || (sw.TopK > 0 && seats >= sw.TopK) {
			continue
		}
		seats++
		seatedSet[en.Address] = true
	}
	pick(func(en *pow.SeatWorkInfo) bool { return seatedSet[en.Address] })
	if e.Seated.Sign() == 0 {
		pick(func(en *pow.SeatWorkInfo) bool { return en.Eligible })
	}
	if e.Seated.Sign() == 0 {
		pick(func(*pow.SeatWorkInfo) bool { return true })
	}
	return e
}

func bigFloat(n *big.Int) float64 {
	f, _ := new(big.Float).SetInt(n).Float64()
	return f
}

// budgetSpan is the hash rate over a run of epochs.
type budgetSpan struct {
	first, last int64
	seconds     float64
	seated, all float64 // hashes per second
	// The seated rate without the address that did the most work.
	exLargest    float64
	largest      string
	largestShare float64
}

func spanOf(epochs []budgetEpoch) budgetSpan {
	s := budgetSpan{first: epochs[0].Epoch, last: epochs[0].Epoch}
	seated, all := new(big.Int), new(big.Int)
	by := map[string]*big.Int{}
	for _, e := range epochs {
		if e.Epoch < s.first {
			s.first = e.Epoch
		}
		if e.Epoch > s.last {
			s.last = e.Epoch
		}
		s.seconds += e.seconds()
		seated.Add(seated, e.Seated)
		all.Add(all, e.All)
		for a, w := range e.BySeated {
			if by[a] == nil {
				by[a] = new(big.Int)
			}
			by[a].Add(by[a], w)
		}
	}
	if s.seconds <= 0 {
		return s
	}
	top := new(big.Int)
	for a, w := range by {
		if c := w.Cmp(top); c > 0 || (c == 0 && a < s.largest) {
			top, s.largest = w, a
		}
	}
	s.seated = bigFloat(seated) / s.seconds
	s.all = bigFloat(all) / s.seconds
	s.exLargest = bigFloat(new(big.Int).Sub(seated, top)) / s.seconds
	if seated.Sign() > 0 {
		s.largestShare = bigFloat(top) / bigFloat(seated)
	}
	return s
}

type budgetRuleDTO struct {
	WindowEpochs    int64 `json:"windowEpochs"`
	EpochLength     int64 `json:"epochLengthBlocks"`
	EntryLimitBps   int64 `json:"entryLimitBps"`
	MinShareBps     int64 `json:"minShareBps"`
	SigningProofBps int64 `json:"signingProofBps"`
	// The fewest boundaries for a newcomer to pass 1/3 and 2/3.
	HaltBoundaries    int64 `json:"haltBoundaries"`
	ControlBoundaries int64 `json:"controlBoundaries"`
}

type budgetEpochDTO struct {
	Epoch                 int64   `json:"epoch"`
	Seconds               float64 `json:"seconds"`
	SeatedHashesPerSecond float64 `json:"seatedHashesPerSecond"`
	AllHashesPerSecond    float64 `json:"allHashesPerSecond"`
}

type budgetHashRateDTO struct {
	// "epochs": measured over finished epochs read at their last blocks.
	// "window": the node couldn't answer for past heights, so it is the
	// live window's work over the time since the window began.
	Source     string `json:"source"`
	FirstEpoch int64  `json:"firstEpoch"`
	LastEpoch  int64  `json:"lastEpoch"`
	// H_h: native hashes per second by miners holding or qualifying for a
	// seat, over the newest finished epochs (as many as the rule's window).
	SeatedHashesPerSecond float64 `json:"seatedHashesPerSecond"`
	// Every native miner, with or without a registered key.
	AllHashesPerSecond float64 `json:"allHashesPerSecond"`
	// H_h without the miner that did the most seated work.
	ExcludingLargestHashesPerSecond float64 `json:"excludingLargestHashesPerSecond"`
	LargestMiner                    string  `json:"largestMiner,omitempty"`
	LargestMinerShare               float64 `json:"largestMinerShare"`
	// The epoch length the times below use: the mean of those epochs.
	EpochSeconds float64 `json:"epochSeconds"`
	BlockSeconds float64 `json:"blockSeconds"`
	// H_h,min: the lowest seated rate over any run of windowEpochs
	// finished epochs in the last lookbackDays.
	LowHashesPerSecond float64 `json:"lowHashesPerSecond"`
	LowFirstEpoch      int64   `json:"lowFirstEpoch"`
	LowLastEpoch       int64   `json:"lowLastEpoch"`
	LookbackDays       int     `json:"lookbackDays"`
	// How many finished epochs were read, and whether they reach back the
	// whole lookback (false while the explorer is still reading them, or
	// when the node doesn't keep state that far back).
	EpochsRead       int              `json:"epochsRead"`
	LookbackComplete bool             `json:"lookbackComplete"`
	Epochs           []budgetEpochDTO `json:"epochs"`
}

// budgetHardware goes on every figure: the hash rates behind them are CPU
// rates, and no discrete GPU has been measured.
const budgetHardware = "CPU-only estimate: GPUs not measured"

type budgetLinesDTO struct {
	Hardware string `json:"hardware"`
	// Over 2/3 of the power: more than twice the seated rate.
	ControlHashesPerSecond float64 `json:"controlHashesPerSecond"`
	// Over 1/3 (blocks can be stopped): more than half the seated rate.
	HaltHashesPerSecond float64 `json:"haltHashesPerSecond"`
	// The same against the seated rate without its largest miner (if that
	// miner stops, or is the one attacking).
	ControlExcludingLargest float64 `json:"controlExcludingLargestHashesPerSecond"`
	HaltExcludingLargest    float64 `json:"haltExcludingLargestHashesPerSecond"`
}

type budgetBoundDTO struct {
	Hardware string `json:"hardware"`
	Formula  string `json:"formula"`
	// H_a, with what it was worked out from.
	HonestHashesPerSecond   float64 `json:"honestHashesPerSecond"`
	Margin                  float64 `json:"margin"`
	AttackerHashesPerSecond float64 `json:"attackerHashesPerSecond"`
	// r.
	HashesPerSecondPerVCPU float64 `json:"hashesPerSecondPerVcpu"`
	HashRateID             string  `json:"hashRateId"`
	HashRateMeasured       string  `json:"hashRateMeasured"`
	VCPUs                  float64 `json:"vcpus"`
	// p.
	USDPerVCPUHour float64 `json:"usdPerVcpuHour"`
	PriceKind      string  `json:"priceKind"` // "on-demand" or "spot"
	Provider       string  `json:"provider"`
	Instance       string  `json:"instance"`
	PriceChecked   string  `json:"priceChecked"`
	// T.
	Epochs float64 `json:"epochs"`
	Hours  float64 `json:"hours"`
	// B, in US dollars.
	USD float64 `json:"usd"`
	// True when the price behind it is a placeholder nobody checked.
	Placeholder bool `json:"placeholder"`
	// Days since the price was read, and whether that is too long ago to
	// lean on (over 90 days, or a date that can't be read).
	PriceAgeDays int  `json:"priceAgeDays"`
	PriceStale   bool `json:"priceStale"`
}

// budgetRampDTO: the cheaper case again for an attacker that rents only what
// each epoch needs (budgetRamp) instead of the full rate throughout. Work is
// in units of what the seated miners do in one epoch.
type budgetRampDTO struct {
	Hardware         string    `json:"hardware"`
	ControlEpochWork []float64 `json:"controlEpochWork"`
	ControlWork      float64   `json:"controlWork"`
	// The full rate for the same epochs, for comparison (2 × boundaries).
	ControlFlatWork float64 `json:"controlFlatWork"`
	// The largest epoch's rate, as a multiple of the seated rate.
	ControlPeak float64 `json:"controlPeak"`
	ControlUSD  float64 `json:"controlUsd"`
	// The same for passing one third.
	HaltEpochWork []float64 `json:"haltEpochWork"`
	HaltWork      float64   `json:"haltWork"`
	HaltFlatWork  float64   `json:"haltFlatWork"`
	HaltUSD       float64   `json:"haltUsd"`
}

type securityBudgetDTO struct {
	ChainID string `json:"chainId"`
	Height  int64  `json:"height"`
	Epoch   int64  `json:"epoch"`
	// When the explorer worked this out (RFC 3339).
	GeneratedAt string `json:"generatedAt"`
	// False where merged (AuxPoW) work also seats validators (the retired
	// testnet, devnets): renting CPUs isn't the cheapest attack there, and
	// the bounds below mean little.
	Applies         bool `json:"applies"`
	MergedWorkSeats bool `json:"mergedWorkSeats"`
	// False when no seated miner did any work in the epochs measured (a
	// long halt, a new devnet): the dollar figures are then zero and mean
	// nothing.
	Measured bool `json:"measured"`
	// True when the node didn't answer the last time it was asked, so this
	// is an earlier answer (generatedAt says from when).
	Stale    bool              `json:"stale"`
	Rule     budgetRuleDTO     `json:"rule"`
	HashRate budgetHashRateDTO `json:"hashRate"`
	Lines    budgetLinesDTO    `json:"lines"`
	// Over two thirds of the power (control). "low" is a cheaper case, not
	// a floor: see ramp and the caveats.
	Central budgetBoundDTO `json:"central"`
	Low     budgetBoundDTO `json:"low"`
	// Over one third (enough to stop blocks), with the same inputs.
	CentralHalt budgetBoundDTO   `json:"centralHalt"`
	LowHalt     budgetBoundDTO   `json:"lowHalt"`
	Ramp        budgetRampDTO    `json:"ramp"`
	DataUpdated string           `json:"dataUpdated"`
	HashRates   []budgetHashRate `json:"hashRates"`
	Prices      []budgetPrice    `json:"prices"`
	Caveats     []string         `json:"caveats"`
}

// budgetCaveats are shown on the page, word for word.
func budgetCaveats(d budgetData) []string {
	return []string{
		"This is what renting the CPUs would cost at list prices, not a guarantee. The real cost could be lower or higher.",
		"Hardware someone already owns costs them almost nothing extra to point at Aether, and the honest hash rate is small: a few idle servers or a botnet could match it without renting anything.",
		"GPUs have not been measured on a discrete GPU. Aether's native scrypt (N=1024) suits GPUs, and the only GPU measured, an integrated one, was slower than its own CPU. Against an attacker with real GPUs even the cheaper case here may be far too high.",
		"The CPU hash rates are Aether's own Go miner. Optimised scrypt miners (SIMD) hash faster on the same CPU, by a factor nobody has measured for Aether's header; an attacker would use one, and need that many fewer vCPUs.",
		"Neither figure is a floor. Both charge the full hash rate for every epoch, but the rule only lets power rise 10 points a boundary, so an attacker can start small and rent more each epoch: the page gives that figure too. Stopping blocks (over one third) costs a fraction of taking control.",
		"Only native work seats validators on aether-1, so scrypt ASICs (which can't hash the 128-byte native header) and merged mining don't count toward this.",
		"The honest hash rate moves. The estimate uses what was measured over the epochs shown, and the lowest over the last 7 days for the cheaper case.",
		d.HashRateCaveat,
		d.PriceCaveat,
	}
}

// computeSecurityBudget is the estimate from finished epochs (any order;
// at least one) and the data file. now only bounds the lookback.
// epochSeconds is the epoch length the times use; zero means the mean of
// the newest epochs.
func computeSecurityBudget(chainID string, height, epoch, epochLength int64, now time.Time, epochs []budgetEpoch, source string, lookbackComplete bool, epochSeconds float64, d budgetData) *securityBudgetDTO {
	sorted := append([]budgetEpoch(nil), epochs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Epoch > sorted[j].Epoch }) // newest first
	window := int(pow.SeatWorkWindowEpochs)

	newest := sorted
	if len(newest) > window {
		newest = newest[:window]
	}
	cur := spanOf(newest)

	// The lowest rate over any run of `window` consecutive epochs in the
	// lookback; with fewer epochs than that, the one rate there is.
	low := cur
	cutoff := now.Add(-budgetLookback)
	for i := 0; i+window <= len(sorted); i++ {
		run := sorted[i : i+window]
		if run[0].End.Before(cutoff) {
			break
		}
		if run[0].Epoch-run[window-1].Epoch != int64(window-1) {
			continue // a gap: not one window
		}
		if s := spanOf(run); s.seconds > 0 && s.seated < low.seated {
			low = s
		}
	}

	out := &securityBudgetDTO{
		ChainID:     chainID,
		Height:      height,
		Epoch:       epoch,
		GeneratedAt: now.UTC().Format(time.RFC3339),
		Rule: budgetRuleDTO{
			WindowEpochs:      pow.SeatWorkWindowEpochs,
			EpochLength:       epochLength,
			EntryLimitBps:     pow.SeatEntryLimitBps,
			MinShareBps:       pow.SeatMinWorkShareBps,
			SigningProofBps:   pow.SigningProofBps,
			HaltBoundaries:    boundariesToPass(1, 3, pow.SeatEntryLimitBps),
			ControlBoundaries: boundariesToPass(2, 3, pow.SeatEntryLimitBps),
		},
		DataUpdated: d.Updated,
		HashRates:   d.HashRates,
		Prices:      d.Prices,
		Caveats:     budgetCaveats(d),
	}
	out.MergedWorkSeats = !gates.Fresh(chainID) || height >= pow.FreshMergedSeatWorkHeight
	out.Applies = !out.MergedWorkSeats

	if epochSeconds <= 0 {
		epochSeconds = cur.seconds / float64(len(newest))
	}
	hr := budgetHashRateDTO{
		Source:                          source,
		FirstEpoch:                      cur.first,
		LastEpoch:                       cur.last,
		SeatedHashesPerSecond:           cur.seated,
		AllHashesPerSecond:              cur.all,
		ExcludingLargestHashesPerSecond: cur.exLargest,
		LargestMiner:                    cur.largest,
		LargestMinerShare:               cur.largestShare,
		EpochSeconds:                    epochSeconds,
		BlockSeconds:                    epochSeconds / float64(max(epochLength, 1)),
		LowHashesPerSecond:              low.seated,
		LowFirstEpoch:                   low.first,
		LowLastEpoch:                    low.last,
		LookbackDays:                    int(budgetLookback / (24 * time.Hour)),
		EpochsRead:                      len(sorted),
		LookbackComplete:                lookbackComplete,
		Epochs:                          []budgetEpochDTO{},
	}
	if source == "window" {
		hr.EpochsRead = 0
	} else {
		for _, e := range sorted {
			if secs := e.seconds(); secs > 0 {
				hr.Epochs = append(hr.Epochs, budgetEpochDTO{Epoch: e.Epoch, Seconds: secs, SeatedHashesPerSecond: bigFloat(e.Seated) / secs, AllHashesPerSecond: bigFloat(e.All) / secs})
			}
		}
	}
	out.HashRate = hr
	out.Lines = budgetLinesDTO{
		Hardware:                budgetHardware,
		ControlHashesPerSecond:  2 * cur.seated,
		HaltHashesPerSecond:     cur.seated / 2,
		ControlExcludingLargest: 2 * cur.exLargest,
		HaltExcludingLargest:    cur.exLargest / 2,
	}

	typical, _ := d.hashRate("typical")
	best, _ := d.hashRate("best")
	onDemand, spot := d.medianOnDemand(), d.cheapestSpot()
	minEpochs := float64(out.Rule.ControlBoundaries)
	haltEpochs := float64(out.Rule.HaltBoundaries)
	out.Central = budgetBound(
		"B_central = (2 × H_h × 1.2) / r_typical × p_on-demand × T_central",
		2, cur.seated, budgetCentralMargin, typical, onDemand.OnDemandPerVCPUHour, "on-demand", onDemand,
		minEpochs+budgetCentralExtraEpochs, epochSeconds, now)
	out.Low = budgetBound(
		"B_low = (2 × H_h,min) / r_best × p_spot × T_min",
		2, low.seated, 1, best, spot.SpotPerVCPUHour, "spot", spot,
		minEpochs, epochSeconds, now)
	out.CentralHalt = budgetBound(
		"B_halt = (H_h / 2 × 1.2) / r_typical × p_on-demand × T_central",
		0.5, cur.seated, budgetCentralMargin, typical, onDemand.OnDemandPerVCPUHour, "on-demand", onDemand,
		haltEpochs+budgetCentralExtraEpochs, epochSeconds, now)
	out.LowHalt = budgetBound(
		"B_halt,low = (H_h,min / 2) / r_best × p_spot × T_min",
		0.5, low.seated, 1, best, spot.SpotPerVCPUHour, "spot", spot,
		haltEpochs, epochSeconds, now)
	out.Measured = cur.seated > 0 && low.seated > 0

	// The cheaper case with a ramp: vCPU-hours for each epoch's work at the
	// lowest seated rate, the best CPU and the cheapest spot price.
	perEpochWork := low.seated * epochSeconds / best.PerVCPU / 3600 * spot.SpotPerVCPUHour // dollars for one epoch of H_h,min
	ramp := budgetRampDTO{
		Hardware:         budgetHardware,
		ControlEpochWork: budgetRamp(2, 3, pow.SeatEntryLimitBps, pow.SeatWorkWindowEpochs),
		HaltEpochWork:    budgetRamp(1, 3, pow.SeatEntryLimitBps, pow.SeatWorkWindowEpochs),
		ControlFlatWork:  2 * minEpochs,
		HaltFlatWork:     haltEpochs / 2,
	}
	ramp.ControlWork, ramp.ControlPeak = sumOf(ramp.ControlEpochWork)
	ramp.HaltWork, _ = sumOf(ramp.HaltEpochWork)
	ramp.ControlUSD = ramp.ControlWork * perEpochWork
	ramp.HaltUSD = ramp.HaltWork * perEpochWork
	out.Ramp = ramp
	return out
}

// budgetBound prices hashing at multiple × honest × margin for epochs.
func budgetBound(formula string, multiple, honest, margin float64, r budgetHashRate, price float64, kind string, p budgetPrice, epochs, epochSeconds float64, now time.Time) budgetBoundDTO {
	b := budgetBoundDTO{
		Hardware:                budgetHardware,
		Formula:                 formula,
		HonestHashesPerSecond:   honest,
		Margin:                  margin,
		AttackerHashesPerSecond: multiple * honest * margin,
		HashesPerSecondPerVCPU:  r.PerVCPU,
		HashRateID:              r.ID,
		HashRateMeasured:        r.Measured,
		USDPerVCPUHour:          price,
		PriceKind:               kind,
		Provider:                p.Provider,
		Instance:                p.Instance,
		PriceChecked:            p.Checked,
		Epochs:                  epochs,
		Hours:                   epochs * epochSeconds / 3600,
		Placeholder:             p.Placeholder,
	}
	b.VCPUs = math.Ceil(b.AttackerHashesPerSecond / r.PerVCPU)
	b.USD = b.VCPUs * price * b.Hours
	if read, err := time.Parse("2006-01-02", p.Checked); err != nil {
		b.PriceAgeDays, b.PriceStale = -1, true
	} else {
		b.PriceAgeDays = max(int(now.Sub(read).Hours()/24), 0)
		b.PriceStale = b.PriceAgeDays > budgetPriceStaleDays
	}
	return b
}

// budgetSource is the node, as the estimate reads it.
type budgetSource interface {
	// tip is the chain ID and the newest block's height and time.
	tip(ctx context.Context) (chainID string, height int64, at time.Time, err error)
	// blockTime is block h's time.
	blockTime(ctx context.Context, h int64) (time.Time, error)
	// seatWork is x/pow's SeatWork answer as of block h (0: the newest).
	seatWork(ctx context.Context, h int64) (*pow.QuerySeatWorkResponse, error)
}

type nodeBudgetSource struct{}

// budgetNode is the node the handler reads; tests replace it.
var budgetNode budgetSource = nodeBudgetSource{}

func (nodeBudgetSource) tip(ctx context.Context) (string, int64, time.Time, error) {
	rpc, err := newRPC()
	if err != nil {
		return "", 0, time.Time{}, err
	}
	st, err := rpc.Status(ctx)
	if err != nil {
		return "", 0, time.Time{}, fmt.Errorf("failed to fetch chain status: %w", err)
	}
	return st.NodeInfo.Network, st.SyncInfo.LatestBlockHeight, st.SyncInfo.LatestBlockTime, nil
}

func (nodeBudgetSource) blockTime(ctx context.Context, h int64) (time.Time, error) {
	rpc, err := newRPC()
	if err != nil {
		return time.Time{}, err
	}
	res, err := rpc.Header(ctx, &h)
	if err != nil {
		return time.Time{}, fmt.Errorf("failed to fetch block %d's header: %w", h, err)
	}
	if res.Header == nil {
		return time.Time{}, fmt.Errorf("the node has no header for block %d", h)
	}
	return res.Header.Time, nil
}

func (nodeBudgetSource) seatWork(ctx context.Context, h int64) (*pow.QuerySeatWorkResponse, error) {
	conn, err := newGRPC()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if h > 0 {
		ctx = metadata.AppendToOutgoingContext(ctx, grpctypes.GRPCBlockHeightHeader, strconv.FormatInt(h, 10))
	}
	return pow.NewQueryClient(conn).SeatWork(ctx, &pow.QuerySeatWorkRequest{})
}

// budgetReader keeps finished epochs (they never change) and the answer
// for the current epoch, so the node is read once per epoch and, between
// epochs, asked only for its height.
//
// One refresh runs at a time, on its own context, and mu is never held
// across a node call: a request waits for the running refresh only as long
// as its own context lasts.
type budgetReader struct {
	mu       sync.Mutex
	answer   *securityBudgetDTO
	settled  bool          // the answer needs nothing more read this epoch
	stale    bool          // the node didn't answer the last refresh
	checked  time.Time     // when the node was last asked
	inflight chan struct{} // closed when the running refresh ends
	lastErr  error         // the last refresh's error
	// Only the running refresh touches these.
	epochs map[int64]budgetEpoch
	times  map[int64]time.Time // block times read
}

var securityBudget = &budgetReader{}

const (
	// budgetRecheck is how often the node's height is looked at.
	budgetRecheck = time.Minute
	// budgetReadTimeout bounds one refresh. Epochs read before it runs out
	// are kept, and the next refresh goes on from there.
	budgetReadTimeout = 20 * time.Second
)

func handleSecurityBudget(w http.ResponseWriter, r *http.Request) {
	d, err := securityBudgetData()
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("security budget data file: %w", err))
		return
	}
	out, err := securityBudget.get(r.Context(), budgetNode, d, time.Now())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// served is the kept answer as it goes out: marked stale when the node
// didn't answer the last refresh. Call with mu held.
func (b *budgetReader) served() *securityBudgetDTO {
	if b.answer == nil || !b.stale {
		return b.answer
	}
	out := *b.answer
	out.Stale = true
	return &out
}

func (b *budgetReader) get(ctx context.Context, src budgetSource, d budgetData, now time.Time) (*securityBudgetDTO, error) {
	b.mu.Lock()
	if b.answer != nil && now.Sub(b.checked) < budgetRecheck {
		defer b.mu.Unlock()
		return b.served(), nil
	}
	done := b.inflight
	if done == nil {
		done = make(chan struct{})
		b.inflight = done
		go b.refresh(src, d, now, done)
	}
	b.mu.Unlock()

	select {
	case <-done:
	case <-ctx.Done():
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.answer != nil {
		return b.served(), nil // the newest there is, if the caller gave up first
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b.lastErr != nil {
		return nil, b.lastErr
	}
	return nil, fmt.Errorf("no estimate yet")
}

// refresh asks the node once, for everyone waiting.
func (b *budgetReader) refresh(src budgetSource, d budgetData, now time.Time, done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), budgetReadTimeout)
	defer cancel()
	b.mu.Lock()
	prev, wasSettled := b.answer, b.settled
	b.mu.Unlock()

	var out *securityBudgetDTO
	settled := false
	chainID, height, tipTime, err := src.tip(ctx)
	switch {
	case err != nil:
	case prev != nil && wasSettled && prev.ChainID == chainID && prev.Rule.EpochLength > 0 && height/prev.Rule.EpochLength == prev.Epoch:
		out, settled = prev, true // the same epoch: nothing new to read
	default:
		out, settled, err = b.read(ctx, src, d, prev, chainID, height, tipTime)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		// The last answer stands, marked stale; the node is asked again
		// after the usual wait rather than by every request.
		b.lastErr, b.stale = err, true
		if b.answer != nil {
			b.checked = now
		}
	} else {
		b.answer, b.settled, b.stale, b.lastErr, b.checked = out, settled, false, nil, now
	}
	b.inflight = nil
	close(done)
}

func (b *budgetReader) timeAt(ctx context.Context, src budgetSource, h int64) (time.Time, error) {
	if t, ok := b.times[h]; ok {
		return t, nil
	}
	t, err := src.blockTime(ctx, h)
	if err != nil {
		return time.Time{}, err
	}
	b.times[h] = t
	return t, nil
}

// read works the estimate out, reading the finished epochs it doesn't
// have yet, newest first. settled is false when a later refresh could
// read more (the time ran out, or a read failed).
func (b *budgetReader) read(ctx context.Context, src budgetSource, d budgetData, prev *securityBudgetDTO, chainID string, height int64, tipTime time.Time) (*securityBudgetDTO, bool, error) {
	live, err := src.seatWork(ctx, 0)
	if err != nil {
		return nil, false, fmt.Errorf("failed to fetch seat work: %w", err)
	}
	if live.Epoch < 0 || live.SelectionHeight < 0 {
		return nil, false, fmt.Errorf("the node gave an impossible epoch")
	}
	length := (live.SelectionHeight + 1) / (live.Epoch + 1)
	if length <= 0 {
		return nil, false, fmt.Errorf("the node gave an impossible epoch length")
	}
	epoch := live.Epoch
	if b.epochs == nil {
		b.epochs, b.times = map[int64]budgetEpoch{}, map[int64]time.Time{}
	}
	// A chain restarted from genesis (a devnet) invalidates what was kept.
	if prev != nil && (prev.ChainID != chainID || prev.Epoch > epoch) {
		b.epochs, b.times = map[int64]budgetEpoch{}, map[int64]time.Time{}
	}

	cutoff := tipTime.Add(-budgetLookback)
	settled, complete := true, false
	var have []budgetEpoch
	for e := epoch - 1; ; e-- {
		if e < 0 || epoch-e > budgetMaxEpochs {
			complete = e < 0
			break
		}
		if kept, ok := b.epochs[e]; ok {
			if kept.End.Before(cutoff) {
				complete = true
				break
			}
			have = append(have, kept)
			continue
		}
		end, err := b.timeAt(ctx, src, (e+1)*length)
		if err != nil {
			settled = false
			break
		}
		if end.Before(cutoff) {
			complete = true
			break
		}
		first := e * length
		if first < 1 {
			first = 1
		}
		start, err := b.timeAt(ctx, src, first)
		if err != nil {
			settled = false
			break
		}
		// The epoch's last block: its work is whole and still stored. (The
		// boundary has already dropped the window's oldest epoch there, so
		// the 1% bar is taken over the two epochs left: near enough.)
		sw, err := src.seatWork(ctx, (e+1)*length-1)
		if err != nil || sw.Epoch != e {
			// A node that doesn't keep state this far back. Asked again at
			// the next refresh, in case it was only slow.
			settled = false
			break
		}
		rec := epochFromSeatWork(sw, start, end)
		b.epochs[e] = rec
		have = append(have, rec)
	}
	for e := range b.epochs {
		if e < epoch-budgetMaxEpochs-1 {
			delete(b.epochs, e)
		}
	}
	for h := range b.times {
		if h < (epoch-budgetMaxEpochs-1)*length {
			delete(b.times, h)
		}
	}

	if len(have) > 0 {
		return computeSecurityBudget(chainID, height, epoch, length, tipTime, have, "epochs", complete, 0, d), settled, nil
	}

	// No finished epoch could be read: use the live window, from its first
	// block to the tip.
	first := live.FirstEpoch * length
	if first < 1 {
		first = 1
	}
	start, err := b.timeAt(ctx, src, first)
	if err != nil {
		return nil, false, err
	}
	if !tipTime.After(start) {
		return nil, false, fmt.Errorf("the chain is too young to measure a hash rate")
	}
	stretch := epochFromSeatWork(windowAsEpoch(live), start, tipTime)
	// One stretch isn't an epoch: the times use the measured block time.
	secs := tipTime.Sub(start).Seconds() / float64(max(height-first, 1)) * float64(length)
	out := computeSecurityBudget(chainID, height, epoch, length, tipTime, []budgetEpoch{stretch}, "window", false, secs, d)
	out.HashRate.FirstEpoch, out.HashRate.LowFirstEpoch = live.FirstEpoch, live.FirstEpoch
	return out, false, nil
}

// windowAsEpoch is a SeatWork answer with each address's window work in
// place of its work this epoch, so the whole window reads as one stretch.
func windowAsEpoch(sw *pow.QuerySeatWorkResponse) *pow.QuerySeatWorkResponse {
	out := &pow.QuerySeatWorkResponse{Epoch: sw.Epoch, TopK: sw.TopK}
	for _, en := range sw.Entries {
		out.Entries = append(out.Entries, &pow.SeatWorkInfo{
			Address: en.Address, WindowWork: en.WindowWork, EpochWork: en.WindowWork, Eligible: en.Eligible, MeetsBar: en.MeetsBar,
		})
	}
	return out
}
