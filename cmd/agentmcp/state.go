package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/miner/session"
)

// Persisted to disk, not just memory: a restart must not reset the
// rolling spend window (turning "daily limit" into "limit per process
// lifetime") or forget which idempotency keys already produced a
// transaction (turning a retried call into a second payment).

const (
	spendWindow = 24 * time.Hour
	// idempotencyRetention is how long a key stays bound to its
	// transaction. A retry after this builds a new payment.
	idempotencyRetention = 7 * 24 * time.Hour
)

type spendEvent struct {
	Time time.Time `json:"time"`
	// Amount is in Denom's base unit; the JSON name is from when
	// everything was AETH.
	Amount int64 `json:"amountUaeth"`
	// Denom is "" for AETH.
	Denom  string `json:"denom,omitempty"`
	TxHash string `json:"txHash,omitempty"`
}

func (e spendEvent) denom() string {
	if e.Denom == "" {
		return baseDenom
	}
	return e.Denom
}

// sendRecord binds an idempotency key to one signed transaction. The
// signed bytes are kept so a retry re-broadcasts the identical
// transaction rather than building a new one: its account sequence is
// signed in, so the chain can include it at most once however many
// times it is broadcast.
type sendRecord struct {
	// Kind is "" for a payment, sendKindPullGrant for an aether-pull
	// allowance (not a payment: nothing moves until the seller collects),
	// sendKindEscrowCreate / sendKindEscrowSettle, or sendKindSwap.
	Kind      string    `json:"kind,omitempty"`
	From      string    `json:"from"`              // the signer: this agent
	Granter   string    `json:"granter,omitempty"` // whose funds, in grant mode
	To        string    `json:"to"`
	Amount    string    `json:"amountUaeth"`     // in Denom's base unit
	Denom     string    `json:"denom,omitempty"` // "" for AETH
	Memo      string    `json:"memo,omitempty"`
	TxHash    string    `json:"txHash"`
	TxBase64  string    `json:"txBase64"`
	Sequence  uint64    `json:"sequence"`
	Accepted  bool      `json:"accepted"` // passed CheckTx at least once
	CreatedAt time.Time `json:"createdAt"`
	// Escrow is set for create_escrow / release_escrow / refund_escrow.
	Escrow *escrowParams `json:"escrow,omitempty"`
	// Swap is set for swap_aeth.
	Swap *swapParams `json:"swap,omitempty"`
}

type agentState struct {
	Events  []spendEvent            `json:"events"`
	Sends   map[string]*sendRecord  `json:"sends,omitempty"`
	Fetches map[string]*fetchRecord `json:"fetches,omitempty"` // fetch_paid's quoted invoices
	// Prepaid holds a deposit per seller (payTo, and its service's
	// deposit memo; payTo alone for a seller that names no service) not
	// yet known to be credited.
	Prepaid map[string]*prepaidDeposit `json:"prepaid,omitempty"`
	// PrepaidBalances is each seller's (payTo) last report of what this
	// agent has left with it.
	PrepaidBalances map[string]*prepaidBalance `json:"prepaidBalances,omitempty"`
	// Purchases logs paid responses and their receipts, oldest first.
	Purchases []purchaseRecord `json:"purchases,omitempty"`
	// Ratings is this agent's latest rating of each service (by URL).
	Ratings map[string]int `json:"ratings,omitempty"`
	// Approvals are payments waiting for the owner, by idempotency key.
	Approvals map[string]*approvalRequest `json:"approvals,omitempty"`
	// PoolTrades are swap, buy_aeth and sell_aeth trades, by idempotency key.
	PoolTrades map[string]*poolTrade `json:"poolTrades,omitempty"`
	// PullAllowances are the aether-pull allowances this agent granted
	// and counted against the daily limit, by grantee (pull.go).
	PullAllowances map[string]*pullAllowance `json:"pullAllowances,omitempty"`
	// Disputes are the requests dispute_call made of an arbiter, by
	// idempotency key: a retry sends the same signed claim.
	Disputes map[string]string `json:"disputes,omitempty"`
}

// stateMu serializes every read-modify-write of the state file, and
// is held across send_aeth's whole check-sign-broadcast-record
// sequence so two concurrent calls can't both pass the budget check.
var stateMu sync.Mutex

func loadState() (*agentState, error) {
	st := &agentState{Sends: map[string]*sendRecord{}, Fetches: map[string]*fetchRecord{}, Prepaid: map[string]*prepaidDeposit{}, Approvals: map[string]*approvalRequest{},
		PrepaidBalances: map[string]*prepaidBalance{}, Ratings: map[string]int{}, PoolTrades: map[string]*poolTrade{}}
	bz, err := os.ReadFile(stateFile)
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read agent state: %w", err)
	}
	if err := json.Unmarshal(bz, st); err != nil {
		return nil, fmt.Errorf("failed to parse agent state: %w", err)
	}
	if st.Sends == nil {
		st.Sends = map[string]*sendRecord{}
	}
	if st.Fetches == nil {
		st.Fetches = map[string]*fetchRecord{}
	}
	if st.Prepaid == nil {
		st.Prepaid = map[string]*prepaidDeposit{}
	}
	if st.Approvals == nil {
		st.Approvals = map[string]*approvalRequest{}
	}
	if st.PrepaidBalances == nil {
		st.PrepaidBalances = map[string]*prepaidBalance{}
	}
	if st.Ratings == nil {
		st.Ratings = map[string]int{}
	}
	if st.PoolTrades == nil {
		st.PoolTrades = map[string]*poolTrade{}
	}
	return st, nil
}

func (st *agentState) save() error {
	st.prune(time.Now())
	bz, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(stateFile); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	// Write-then-rename so a crash mid-write can't leave a truncated
	// file that would lose every idempotency record.
	tmp := stateFile + ".tmp"
	if err := os.WriteFile(tmp, bz, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, stateFile)
}

func (st *agentState) prune(now time.Time) {
	kept := st.Events[:0]
	for _, e := range st.Events {
		if e.Time.After(now.Add(-spendWindow)) {
			kept = append(kept, e)
		}
	}
	st.Events = kept
	for key, rec := range st.Sends {
		if rec.CreatedAt.Before(now.Add(-idempotencyRetention)) {
			delete(st.Sends, key)
		}
	}
	for key, req := range st.Approvals {
		if req.CreatedAt.Before(now.Add(-idempotencyRetention)) {
			delete(st.Approvals, key)
		}
	}
	for key, t := range st.PoolTrades {
		if t.CreatedAt.Before(now.Add(-idempotencyRetention)) {
			delete(st.PoolTrades, key)
		}
	}
	for key, rec := range st.Fetches {
		if rec.CreatedAt.Before(now.Add(-idempotencyRetention)) {
			delete(st.Fetches, key)
		}
	}
	for grantee, pa := range st.PullAllowances {
		if !pa.Expires.After(now) {
			delete(st.PullAllowances, grantee)
		}
	}
}

// spentInWindow is the rolling 24h total of denom.
func (st *agentState) spentInWindow(now time.Time, denom string) int64 {
	var total int64
	for _, e := range st.Events {
		if e.denom() == denom && e.Time.After(now.Add(-spendWindow)) {
			total += e.Amount
		}
	}
	return total
}

// retryAfter is how long until enough of the window's spending ages
// out for amount to fit under limit; ok is false if it never will.
func (st *agentState) retryAfter(now time.Time, amount, limit int64, denom string) (time.Duration, bool) {
	if amount > limit {
		return 0, false
	}
	var live []spendEvent
	for _, e := range st.Events {
		if e.denom() == denom && e.Time.After(now.Add(-spendWindow)) {
			live = append(live, e)
		}
	}
	sort.Slice(live, func(i, j int) bool { return live[i].Time.Before(live[j].Time) })
	excess := st.spentInWindow(now, denom) + amount - limit
	for _, e := range live {
		if excess <= 0 {
			break
		}
		excess -= e.Amount
		if excess <= 0 {
			return e.Time.Add(spendWindow).Sub(now), true
		}
	}
	return 0, excess <= 0
}

// releaseSpend drops the budget reservation for a transaction that
// definitively did not spend anything (rejected, or failed on-chain).
func (st *agentState) releaseSpend(txHash string) bool {
	for i, e := range st.Events {
		if e.TxHash == txHash {
			st.Events = append(st.Events[:i], st.Events[i+1:]...)
			return true
		}
	}
	return false
}

func (st *agentState) hasSpend(txHash string) bool {
	for _, e := range st.Events {
		if e.TxHash == txHash {
			return true
		}
	}
	return false
}

// nextSequence accounts for this server's own transactions still in
// the mempool: the chain reports the committed sequence, so without
// this a second payment within one block time (~6s) would reuse the
// first one's sequence and be rejected.
func (st *agentState) nextSequence(from string, chainSeq uint64) uint64 {
	next := chainSeq
	reset, hasReset := seqResets[from]
	for _, rec := range st.Sends {
		if rec.From != from || !rec.Accepted || rec.Sequence < next {
			continue
		}
		// A node refused a later transaction saying it expected a lower
		// sequence: this one, made before that, left the mempool without
		// landing (a losing find's sender's later transactions fail the
		// recheck after the next block). Counting it would repeat the
		// refusal on every transaction from now on.
		if hasReset && rec.Sequence >= reset.next && !rec.CreatedAt.After(reset.at) {
			continue
		}
		next = rec.Sequence + 1
	}
	// The miner (start_mining) signs from the same account; its
	// submissions take sequences too.
	if m := minerNextSeq[from]; m > next {
		next = m
	}
	return next
}

// seqResets is, by address, the last sequence a node said it expected
// when it refused one of this agent's transactions (code 32), and when.
// Read and written only under stateMu.
var seqResets = map[string]seqReset{}

type seqReset struct {
	next uint64
	at   time.Time
}

// noteSequenceRefusal records what a refusal says about from's sequence:
// a code-32 refusal names the sequence the node expected, which counts
// what is in its mempool, so local counts above it are of transactions
// that were dropped. Callers hold stateMu.
func noteSequenceRefusal(from string, code uint32, rawLog string) {
	if code != 32 {
		return
	}
	if n, ok := session.ExpectedSequence(rawLog); ok {
		resetSequence(from, n)
	}
}

// resetSequence makes n from's next sequence, forgetting this agent's
// own counts above it. Callers hold stateMu.
func resetSequence(from string, n uint64) {
	seqResets[from] = seqReset{next: n, at: time.Now()}
	if minerNextSeq[from] > n {
		minerNextSeq[from] = n
	}
}

// minerNextSeq is, by address, the sequence after the last submission
// the agent's miner got into the node's mempool. Read and written only
// under stateMu, so the miner and the payment tools count together.
var minerNextSeq = map[string]uint64{}

// minerSequence is the miner's session.Config.Sequence: each submission
// is signed and broadcast under stateMu, at the sequence every other
// signing path would pick next, and counts as used once the node takes
// it.
func minerSequence(address string) func(chainSeq uint64, send func(uint64) bool) {
	return func(chainSeq uint64, send func(uint64) bool) {
		stateMu.Lock()
		defer stateMu.Unlock()
		next := chainSeq
		if st, err := loadState(); err == nil {
			next = st.nextSequence(address, chainSeq)
		} else if m := minerNextSeq[address]; m > next {
			next = m
		}
		if send(next) {
			minerNextSeq[address] = next + 1
		}
	}
}
