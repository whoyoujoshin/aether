package guarded

import (
	"errors"
	"fmt"
	"github.com/whoyoujoshin/aether/relayer"
	"sort"
	"time"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// Runner relays what is pending from Src onto Dst, one Cycle at a time,
// for an unattended relayer (cmd/outbound, cmd/inbound). It signs on Dst.
//
// What it adds to "plan, then send everything in one transaction":
//
//   - a message Dst refuses doesn't take the rest of the batch, or the
//     client update, down with it: when the batch fails its simulation
//     each message is tried on its own, the refused ones are set aside
//     for a while (ten minutes, doubling to six hours) and the others go
//     out;
//   - when the client is due an update, the update is sent even if
//     nothing else can be;
//   - nothing is signed above MaxGas, and a batch that needs more is cut
//     down;
//   - packets stop being relayed, and only client updates go out, once
//     the signer's balance is down to what ReserveUpdates client updates
//     cost, so relaying other people's packets can't spend the fees the
//     client's own upkeep needs;
//   - a client update with nothing to carry is sent at most four times
//     per RefreshAfter, whatever the nodes say about its being due.
type Runner struct {
	Src, Dst     *relayer.Chain
	ClientID     string
	MaxMsgs      int
	RefreshAfter time.Duration
	// MaxGas is the most gas one transaction may be signed for; zero
	// means DefaultMaxGas.
	MaxGas uint64
	// ReserveUpdates is how many client updates' fees are kept back from
	// relaying packets; zero keeps nothing back.
	ReserveUpdates int
	// Logf, if set, is told what was set aside or left out.
	Logf func(format string, args ...any)

	// The seams tests replace; nil means the real thing.
	PlanFunc     func(opts PlanOptions) (*Batch, error)
	SendFunc     func(maxGas uint64, msgs ...sdk.Msg) (*Sent, error)
	SimulateFunc func(msgs ...sdk.Msg) error
	BalanceFunc  func(denom string) (sdkmath.Int, error)
	Now          func() time.Time

	aside        map[Item]*setAside
	blockFails   int       // sends in a row that failed in their block
	lastRefresh  time.Time // last update-only transaction signed
	updateFee    sdkmath.Int
	updateFeeAt  time.Time
	lastBalance  string
	lowBalance   bool
	lastSkipList string
}

type setAside struct {
	until   time.Time
	strikes int
	reason  string
	seen    time.Time
}

const (
	asideFirst = 10 * time.Minute
	asideMax   = 6 * time.Hour
	asideKeep  = 7 * 24 * time.Hour
	asideLimit = 10_000
)

// Report is what one cycle did.
type Report struct {
	// Batch is what was planned (nil if planning failed).
	Batch *Batch
	// Sent is what went out: counts as in relayer.PlanResult.
	Sent relayer.PlanResult
	// Skipped is everything pending that was left out this cycle: what
	// the planner couldn't build, what Dst refused, what is set aside.
	Skipped []Skipped
	// Balance is the signer's balance of the fee coin, if it was read,
	// and LowBalance whether packets were held back for the reserve.
	Balance    string
	LowBalance bool
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) logf(format string, args ...any) {
	if r.Logf != nil {
		r.Logf(format, args...)
	}
}

func (r *Runner) plan(opts PlanOptions) (*Batch, error) {
	if r.PlanFunc != nil {
		return r.PlanFunc(opts)
	}
	return PlanBatch(r.Src, r.Dst, r.ClientID, r.Dst.FromAddrStr, opts)
}

func (r *Runner) send(msgs ...sdk.Msg) (*Sent, error) {
	if r.SendFunc != nil {
		return r.SendFunc(r.MaxGas, msgs...)
	}
	return Send(r.Dst, r.MaxGas, msgs...)
}

// simulate reports whether Dst would take msgs as one transaction.
func (r *Runner) simulate(msgs ...sdk.Msg) error {
	if r.SimulateFunc != nil {
		return r.SimulateFunc(msgs...)
	}
	setGlobalPrefix(r.Dst)
	txf, err := r.Dst.Factory.Prepare(r.Dst.ClientCtx)
	if err != nil {
		return err
	}
	_, err = SimulateGas(r.Dst, txf, msgs...)
	return err
}

func (r *Runner) excluded(item Item) bool {
	a := r.aside[item]
	if a == nil {
		return false
	}
	a.seen = r.now()
	return r.now().Before(a.until)
}

// setAsideFor leaves item out of the next cycles: ten minutes the first
// time, doubling each time it is refused again, up to six hours.
func (r *Runner) setAsideFor(item Item, reason string) {
	if r.aside == nil {
		r.aside = map[Item]*setAside{}
	}
	now := r.now()
	a := r.aside[item]
	if a == nil {
		if len(r.aside) >= asideLimit {
			for k, v := range r.aside { // make room: drop ones whose time is up, else any
				if now.After(v.until) {
					delete(r.aside, k)
				}
			}
			for k := range r.aside {
				if len(r.aside) < asideLimit {
					break
				}
				delete(r.aside, k)
			}
		}
		a = &setAside{}
		r.aside[item] = a
	}
	wait := asideFirst
	for i := 0; i < a.strikes && wait < asideMax; i++ {
		wait *= 2
	}
	if wait > asideMax {
		wait = asideMax
	}
	a.strikes++
	a.until, a.reason, a.seen = now.Add(wait), reason, now
	r.logf("setting %s aside for %s: %s", item, wait, reason)
}

func (r *Runner) forget() {
	now := r.now()
	for k, v := range r.aside {
		if now.Sub(v.seen) > asideKeep {
			delete(r.aside, k)
		}
	}
}

// asideList is what is set aside right now, as Skipped entries.
func (r *Runner) asideList() []Skipped {
	now := r.now()
	var out []Skipped
	for k, v := range r.aside {
		if now.Before(v.until) {
			out = append(out, Skipped{Item: k, Reason: fmt.Sprintf("set aside until %s: %s", v.until.UTC().Format(time.RFC3339), v.reason)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Item.String() < out[j].Item.String() })
	return out
}

// Cycle relays what's pending once.
func (r *Runner) Cycle() (rep *Report, err error) {
	rep = &Report{}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("cycle: recovered from a panic: %v", p)
		}
		rep.Skipped = append(rep.Skipped, r.asideList()...)
		rep.Balance, rep.LowBalance = r.lastBalance, r.lowBalance
		if list := fmt.Sprint(rep.Skipped); list != r.lastSkipList {
			r.lastSkipList = list
			for _, s := range rep.Skipped {
				r.logf("left out: %s: %s", s.Item, s.Reason)
			}
		}
	}()
	r.forget()
	batch, err := r.plan(PlanOptions{MaxMsgs: r.MaxMsgs, RefreshAfter: r.RefreshAfter, Exclude: r.excluded})
	if err != nil {
		return rep, err
	}
	rep.Batch = batch
	rep.Skipped = append(rep.Skipped, batch.Skipped...)

	items, msgs := batch.Items, batch.Relay()
	if len(items) != len(msgs) {
		return rep, fmt.Errorf("the plan names %d items for %d messages", len(items), len(msgs))
	}
	if len(msgs) > 0 && r.holdBackForReserve(batch) {
		for _, it := range items {
			rep.Skipped = append(rep.Skipped, Skipped{Item: it, Reason: "the signer's balance is down to the reserve kept for client updates"})
		}
		items, msgs = nil, nil
	}
	if len(msgs) == 0 {
		return rep, r.refreshOnly(batch, rep)
	}
	return rep, r.sendBatch(batch, items, msgs, rep)
}

// withUpdate is msgs behind the batch's client update, if it has one.
func withUpdate(batch *Batch, msgs ...sdk.Msg) []sdk.Msg {
	if batch.UpdateMsg == nil {
		return msgs
	}
	return append([]sdk.Msg{batch.UpdateMsg}, msgs...)
}

func record(rep *Report, batch *Batch, items []Item, update bool) {
	rep.Sent.ProofHeight, rep.Sent.DstTip = batch.ProofHeight, batch.DstTip
	rep.Sent.Update = rep.Sent.Update || update
	for _, it := range items {
		switch it.Kind {
		case KindPacket:
			rep.Sent.Packets++
		case KindAck:
			rep.Sent.Acks++
		case KindTimeout:
			rep.Sent.Timeouts++
		}
	}
}

// refreshOnly sends the client update by itself when it is due, at most
// four times per RefreshAfter.
func (r *Runner) refreshOnly(batch *Batch, rep *Report) error {
	if batch.UpdateMsg == nil || !batch.RefreshDue {
		return nil
	}
	every := r.RefreshAfter / 4
	if every <= 0 {
		every = 15 * time.Minute
	}
	if !r.lastRefresh.IsZero() && r.now().Sub(r.lastRefresh) < every {
		return nil
	}
	r.lastRefresh = r.now()
	sent, err := r.send(batch.UpdateMsg)
	if err != nil {
		return err
	}
	r.noteUpdateFee(sent)
	record(rep, batch, nil, true)
	return nil
}

// sendBatch sends msgs behind the client update. If Dst refuses the
// transaction before anything is signed, each message is tried on its
// own and the refused ones are set aside.
func (r *Runner) sendBatch(batch *Batch, items []Item, msgs []sdk.Msg, rep *Report) error {
	// After two sends in a row failed in their block, something in the
	// batch passes simulation and fails for real: send one message per
	// transaction until it shows itself.
	if r.blockFails >= 2 {
		return r.sendOneByOne(batch, items, msgs, rep)
	}
	for len(msgs) > 0 {
		_, err := r.send(withUpdate(batch, msgs...)...)
		if err == nil {
			r.blockFails = 0
			record(rep, batch, items, batch.UpdateMsg != nil)
			return nil
		}
		var se *SendError
		if !errors.As(err, &se) {
			return r.fallBackToRefresh(batch, rep, err)
		}
		switch se.Stage {
		case "gas":
			// Too large for the ceiling: half of it, the rest next cycle.
			if len(msgs) == 1 {
				r.setAsideFor(items[0], err.Error())
				rep.Skipped = append(rep.Skipped, Skipped{Item: items[0], Reason: err.Error()})
				return r.fallBackToRefresh(batch, rep, nil)
			}
			for _, it := range items[len(items)/2:] {
				rep.Skipped = append(rep.Skipped, Skipped{Item: it, Reason: "left for the next cycle: the batch was above the gas ceiling"})
			}
			items, msgs = items[:len(items)/2], msgs[:len(msgs)/2]
			continue
		case "simulate":
			kept, keptMsgs, updateErr := r.isolate(batch, items, msgs, rep)
			if updateErr != nil {
				return fmt.Errorf("%w (and the client update alone: %v)", err, updateErr)
			}
			if len(keptMsgs) == len(msgs) {
				// Each passes alone and together they don't: a fault of
				// the node's, not of a message. Fail the cycle.
				return r.fallBackToRefresh(batch, rep, err)
			}
			if len(keptMsgs) == 0 {
				return r.fallBackToRefresh(batch, rep, nil)
			}
			if _, err := r.send(withUpdate(batch, keptMsgs...)...); err != nil {
				r.noteBlockFailure(err)
				return r.fallBackToRefresh(batch, rep, err)
			}
			r.blockFails = 0
			record(rep, batch, kept, batch.UpdateMsg != nil)
			return nil
		default:
			r.noteBlockFailure(err)
			return r.fallBackToRefresh(batch, rep, err)
		}
	}
	return nil
}

func (r *Runner) noteBlockFailure(err error) {
	var se *SendError
	if errors.As(err, &se) && se.Stage == "block" {
		r.blockFails++
	}
}

// isolate simulates each message on its own behind the client update and
// returns the ones Dst takes, setting the others aside. updateErr is set
// if Dst refuses the client update itself, in which case nothing can be
// said about the messages.
func (r *Runner) isolate(batch *Batch, items []Item, msgs []sdk.Msg, rep *Report) (kept []Item, keptMsgs []sdk.Msg, updateErr error) {
	if batch.UpdateMsg != nil {
		if err := r.simulate(batch.UpdateMsg); err != nil {
			return nil, nil, err
		}
	}
	for i, msg := range msgs {
		if err := r.simulate(withUpdate(batch, msg)...); err != nil {
			reason := fmt.Sprintf("%s refused it: %v", r.dstName(), err)
			r.setAsideFor(items[i], reason)
			continue
		}
		kept, keptMsgs = append(kept, items[i]), append(keptMsgs, msg)
	}
	return kept, keptMsgs, nil
}

func (r *Runner) dstName() string {
	if r.Dst != nil {
		return r.Dst.Name
	}
	return "the destination"
}

// sendOneByOne sends the update, then each message in its own
// transaction, setting aside any that fails.
func (r *Runner) sendOneByOne(batch *Batch, items []Item, msgs []sdk.Msg, rep *Report) error {
	r.blockFails = 0
	if batch.UpdateMsg != nil {
		sent, err := r.send(batch.UpdateMsg)
		if err != nil {
			return err
		}
		r.noteUpdateFee(sent)
		record(rep, batch, nil, true)
	}
	var first error
	for i, msg := range msgs {
		if _, err := r.send(msg); err != nil {
			r.setAsideFor(items[i], err.Error())
			if first == nil {
				first = err
			}
			continue
		}
		record(rep, batch, items[i:i+1], false)
	}
	if first != nil && rep.Sent.Packets+rep.Sent.Acks+rep.Sent.Timeouts == 0 && !rep.Sent.Update {
		return first
	}
	return nil
}

// fallBackToRefresh: the batch didn't go out. If the client is due an
// update, send that alone, so no refused message can keep the client
// from being refreshed. cause, if not nil, is still the cycle's error.
func (r *Runner) fallBackToRefresh(batch *Batch, rep *Report, cause error) error {
	if batch.UpdateMsg != nil && batch.RefreshDue {
		sent, err := r.send(batch.UpdateMsg)
		if err != nil {
			if cause == nil {
				return err
			}
			return fmt.Errorf("%w (and the client update alone: %v)", cause, err)
		}
		r.lastRefresh = r.now()
		r.noteUpdateFee(sent)
		record(rep, batch, nil, true)
	}
	return cause
}

func (r *Runner) noteUpdateFee(sent *Sent) {
	if sent == nil || len(sent.Fee) != 1 {
		return
	}
	r.updateFee, r.updateFeeAt = sent.Fee[0].Amount, r.now()
}

// holdBackForReserve reports whether packets should wait because the
// signer's balance is down to the reserve: ReserveUpdates times what a
// client update costs (the last one's fee, or a simulation's).
func (r *Runner) holdBackForReserve(batch *Batch) bool {
	r.lowBalance = false
	if r.ReserveUpdates <= 0 {
		return false
	}
	denom, price := r.feePrice()
	if denom == "" {
		return false
	}
	balance, err := r.balance(denom)
	if err != nil {
		return false // can't tell: relay as before
	}
	r.lastBalance = balance.String() + denom
	if r.updateFee.IsNil() || r.now().Sub(r.updateFeeAt) > 24*time.Hour {
		fee, ok := r.estimateUpdateFee(batch, price)
		if !ok {
			return false
		}
		r.updateFee, r.updateFeeAt = fee, r.now()
	}
	reserve := r.updateFee.MulRaw(int64(r.ReserveUpdates))
	r.lowBalance = balance.LT(reserve)
	return r.lowBalance
}

func (r *Runner) feePrice() (string, sdkmath.LegacyDec) {
	if r.Dst == nil {
		return "", sdkmath.LegacyDec{}
	}
	prices := r.Dst.Factory.GasPrices()
	if len(prices) != 1 || !prices[0].Amount.IsPositive() {
		return "", sdkmath.LegacyDec{}
	}
	return prices[0].Denom, prices[0].Amount
}

func (r *Runner) balance(denom string) (sdkmath.Int, error) {
	if r.BalanceFunc != nil {
		return r.BalanceFunc(denom)
	}
	coin, err := relayer.Balance(r.Dst, r.Dst.FromAddrStr, denom)
	if err != nil {
		return sdkmath.Int{}, err
	}
	return coin.Amount, nil
}

func (r *Runner) estimateUpdateFee(batch *Batch, price sdkmath.LegacyDec) (sdkmath.Int, bool) {
	if batch.UpdateMsg == nil || r.Dst == nil || r.SimulateFunc != nil {
		return sdkmath.Int{}, false
	}
	setGlobalPrefix(r.Dst)
	txf, err := r.Dst.Factory.Prepare(r.Dst.ClientCtx)
	if err != nil {
		return sdkmath.Int{}, false
	}
	gas, err := SimulateGas(r.Dst, txf, batch.UpdateMsg)
	if err != nil {
		return sdkmath.Int{}, false
	}
	return price.MulInt(sdkmath.NewIntFromUint64(gas)).Ceil().RoundInt(), true
}
