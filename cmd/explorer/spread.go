package main

import (
	"context"
	"fmt"
	"math/big"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/governance"
	"github.com/whoyoujoshin/aether/x/pow"
)

// --- GET /api/spread ---
//
// The spread lock (x/governance/spread_lock.go, docs/SOLO-LAUNCH.md):
// on a fresh chain, treasury spends and param changes wait until at
// least governance.SpreadMinValidators validators are active and none
// holds more than 1/governance.SpreadMaxShareDenom of the voting power.
// This reports how far the chain is from that, and the miners who could
// close the gap: their seat work over the window the next boundary
// reads, and whether each has a registered key and clears the 1% bar.
//
// It applies the governance keeper's rule to what the node reports: the
// count from x/pow's active set, the powers from CometBFT's validator
// set. For a block or two after a boundary CometBFT hasn't applied the
// new powers yet, so the share can trail the keeper's by that long.

type spreadValidatorDTO struct {
	Account     string `json:"account"`
	VotingPower int64  `json:"votingPower"`
}

type spreadMinerDTO struct {
	Address    string `json:"address"`
	WindowWork string `json:"windowWork"`
	// A registered consensus key and no ban: work that counts toward a seat.
	Eligible bool `json:"eligible"`
	// Eligible and at least the bar's share of the eligible work.
	MeetsBar bool `json:"meetsBar"`
	// In x/pow's active set now.
	Seated bool `json:"seated"`
}

type spreadSeatWorkDTO struct {
	Epoch           int64  `json:"epoch"`
	FirstEpoch      int64  `json:"firstEpoch"`
	SelectionHeight int64  `json:"selectionHeight"`
	WindowTotal     string `json:"windowTotal"`
	BarTotal        string `json:"barTotal"`
	MinShareBps     int64  `json:"minShareBps"`
	TopK            int64  `json:"topK"`
	// Window work from addresses with no eligible key: it earns rewards
	// but seats nobody.
	UnregisteredWork string           `json:"unregisteredWork"`
	Miners           []spreadMinerDTO `json:"miners"`
	// Miners with window work beyond those listed.
	MoreMiners int `json:"moreMiners"`
}

type spreadDTO struct {
	ChainID string `json:"chainId"`
	Height  int64  `json:"height"`
	// False off fresh chains (the retired testnet, devnets): no lock there.
	Applies          bool                 `json:"applies"`
	Locked           bool                 `json:"locked"`
	Reason           string               `json:"reason,omitempty"`
	MinValidators    int                  `json:"minValidators"`
	MaxShareDenom    int                  `json:"maxShareDenom"`
	ActiveValidators int                  `json:"activeValidators"`
	TotalPower       int64                `json:"totalPower"`
	TopPower         int64                `json:"topPower"`
	Validators       []spreadValidatorDTO `json:"validators"`
	// x/pow's top_k_size: the most validators the seat rule seats.
	// Zero when the node can't answer the params or SeatWork query.
	TopK int64 `json:"topK"`
	// Absent when the node can't answer x/pow's SeatWork query.
	SeatWork *spreadSeatWorkDTO `json:"seatWork,omitempty"`
}

// spreadMaxMiners caps the miners listed; the rest are counted.
const spreadMaxMiners = 25

// spreadLock is governance's SpreadLocked over active validators and
// their powers. Kept in step with it by spread_test.go.
func spreadLock(active []string, power map[string]int64) (locked bool, reason string, total, top int64) {
	for _, a := range active {
		p := power[a]
		total += p
		if p > top {
			top = p
		}
	}
	if len(active) < governance.SpreadMinValidators {
		return true, fmt.Sprintf("%d of %d validators active", len(active), governance.SpreadMinValidators), total, top
	}
	if total <= 0 || top*governance.SpreadMaxShareDenom > total {
		return true, fmt.Sprintf("the largest validator holds %s of the voting power, over 1/%d", sharePct(top, total), governance.SpreadMaxShareDenom), total, top
	}
	return false, "", total, top
}

func sharePct(part, total int64) string {
	if total <= 0 {
		return "all"
	}
	return fmt.Sprintf("%.1f%%", float64(part)*100/float64(total))
}

var (
	spreadMu      sync.Mutex
	spreadCache   *spreadDTO
	spreadFetched time.Time
)

// spreadTTL keeps the panel's reads to one every few seconds however
// many people have the page open.
const spreadTTL = 10 * time.Second

func handleSpread(w http.ResponseWriter, r *http.Request) {
	spreadMu.Lock()
	defer spreadMu.Unlock()
	if spreadCache != nil && time.Since(spreadFetched) < spreadTTL {
		writeJSON(w, http.StatusOK, spreadCache)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	out, err := readSpread(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	spreadCache, spreadFetched = out, time.Now()
	writeJSON(w, http.StatusOK, out)
}

func readSpread(ctx context.Context) (*spreadDTO, error) {
	rpc, err := newRPC()
	if err != nil {
		return nil, err
	}
	st, err := rpc.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch chain status: %w", err)
	}
	latest := st.SyncInfo.LatestBlockHeight
	perPage := 100
	vals, err := rpc.Validators(ctx, &latest, nil, &perPage)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch validator set: %w", err)
	}
	miners, _ := consensusMiners(ctx, rpc)
	power := map[string]int64{}
	for _, v := range vals.Validators {
		if acct, _ := minerFor(miners, v.Address.String()); acct != "" {
			power[acct] += v.VotingPower
		}
	}

	conn, err := newGRPC()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	q := pow.NewQueryClient(conn)
	act, err := q.ActiveValidators(ctx, &pow.QueryActiveValidatorsRequest{})
	if err != nil {
		return nil, fmt.Errorf("failed to fetch active validators: %w", err)
	}

	out := &spreadDTO{
		ChainID:          st.NodeInfo.Network,
		Height:           latest,
		Applies:          gates.Fresh(st.NodeInfo.Network),
		MinValidators:    governance.SpreadMinValidators,
		MaxShareDenom:    governance.SpreadMaxShareDenom,
		ActiveValidators: len(act.Validators),
		Validators:       []spreadValidatorDTO{},
	}
	locked, reason, total, top := spreadLock(act.Validators, power)
	out.TotalPower, out.TopPower = total, top
	if out.Applies {
		out.Locked, out.Reason = locked, reason
	}
	seated := map[string]bool{}
	for _, a := range act.Validators {
		seated[a] = true
		out.Validators = append(out.Validators, spreadValidatorDTO{Account: a, VotingPower: power[a]})
	}
	sort.SliceStable(out.Validators, func(i, j int) bool {
		return out.Validators[i].VotingPower > out.Validators[j].VotingPower
	})

	var paramsTopK int64
	if p, err := q.Params(ctx, &pow.QueryParamsRequest{}); err == nil {
		paramsTopK = p.TopKSize
	}
	var seatWorkTopK int64
	if sw, err := q.SeatWork(ctx, &pow.QuerySeatWorkRequest{}); err == nil {
		out.SeatWork = toSpreadSeatWork(sw, seated)
		seatWorkTopK = sw.TopK
	}
	out.TopK = spreadSeatCap(paramsTopK, seatWorkTopK)
	return out, nil
}

// spreadSeatCap is x/pow's top_k_size from params, or from SeatWork if
// the params query didn't answer.
func spreadSeatCap(paramsTopK, seatWorkTopK int64) int64 {
	if paramsTopK > 0 {
		return paramsTopK
	}
	if seatWorkTopK > 0 {
		return seatWorkTopK
	}
	return 0
}

func toSpreadSeatWork(sw *pow.QuerySeatWorkResponse, seated map[string]bool) *spreadSeatWorkDTO {
	d := &spreadSeatWorkDTO{
		Epoch:           sw.Epoch,
		FirstEpoch:      sw.FirstEpoch,
		SelectionHeight: sw.SelectionHeight,
		WindowTotal:     orZero(sw.WindowTotal),
		BarTotal:        orZero(sw.BarTotal),
		MinShareBps:     sw.MinShareBps,
		TopK:            sw.TopK,
		Miners:          []spreadMinerDTO{},
	}
	unregistered := new(big.Int)
	for _, e := range sw.Entries {
		if !e.Eligible {
			if n, ok := new(big.Int).SetString(e.WindowWork, 10); ok {
				unregistered.Add(unregistered, n)
			}
		}
		if len(d.Miners) >= spreadMaxMiners {
			d.MoreMiners++
			continue
		}
		d.Miners = append(d.Miners, spreadMinerDTO{
			Address:    e.Address,
			WindowWork: orZero(e.WindowWork),
			Eligible:   e.Eligible,
			MeetsBar:   e.MeetsBar,
			Seated:     seated[e.Address],
		})
	}
	d.UnregisteredWork = unregistered.String()
	return d
}

func orZero(s string) string {
	if s == "" {
		return "0"
	}
	return s
}
