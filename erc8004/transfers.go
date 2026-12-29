package erc8004

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"
)

// ERC-20 Transfer logs to one address, read over JSON-RPC with bounds: a
// block window, chunked eth_getLogs calls, a request budget and a cache.
// The service directory uses it to count USDC payments on Base.

// transferTopic is keccak256("Transfer(address,address,uint256)").
const transferTopic = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"

// Transfer is one ERC-20 Transfer log.
type Transfer struct {
	Block    uint64
	TxHash   string
	LogIndex uint64
	From     string // lower-case 0x address
	Amount   *big.Int
}

// BlockNumber is the endpoint's latest block.
func (c *RPC) BlockNumber(ctx context.Context) (uint64, error) {
	v, err := c.quantity(ctx, "eth_blockNumber")
	if err != nil {
		return 0, err
	}
	if !v.IsUint64() {
		return 0, errors.New("eth_blockNumber: out of range")
	}
	return v.Uint64(), nil
}

// TransfersTo returns token's Transfer logs to address `to` in blocks
// fromBlock..toBlock (inclusive), oldest first.
func (c *RPC) TransfersTo(ctx context.Context, token, to string, fromBlock, toBlock uint64) ([]Transfer, error) {
	tok, err := decodeAddress(token)
	if err != nil {
		return nil, err
	}
	payee, err := decodeAddress(to)
	if err != nil {
		return nil, err
	}
	var logs []struct {
		Address     string   `json:"address"`
		Topics      []string `json:"topics"`
		Data        string   `json:"data"`
		BlockNumber string   `json:"blockNumber"`
		TxHash      string   `json:"transactionHash"`
		LogIndex    string   `json:"logIndex"`
		Removed     bool     `json:"removed"`
	}
	filter := map[string]any{
		"address":   fmt.Sprintf("0x%x", tok[:]),
		"fromBlock": fmt.Sprintf("0x%x", fromBlock),
		"toBlock":   fmt.Sprintf("0x%x", toBlock),
		"topics":    []any{transferTopic, nil, fmt.Sprintf("0x%064x", payee[:])},
	}
	if err := c.Call(ctx, "eth_getLogs", &logs, filter); err != nil {
		return nil, err
	}
	out := make([]Transfer, 0, len(logs))
	for _, l := range logs {
		// The node is not trusted to have applied the filter.
		if l.Removed || len(l.Topics) != 3 || !strings.EqualFold(l.Topics[0], transferTopic) ||
			!strings.EqualFold(l.Address, fmt.Sprintf("0x%x", tok[:])) ||
			!strings.EqualFold(l.Topics[2], fmt.Sprintf("0x%064x", payee[:])) || len(l.Topics[1]) != 66 {
			continue
		}
		block, err1 := hexBig(l.BlockNumber)
		index, err2 := hexBig(l.LogIndex)
		amount, err3 := hexBig(l.Data)
		if err1 != nil || err2 != nil || err3 != nil || !block.IsUint64() || !index.IsUint64() || amount.BitLen() > 256 {
			continue
		}
		if b := block.Uint64(); b < fromBlock || b > toBlock {
			continue
		}
		out = append(out, Transfer{Block: block.Uint64(), TxHash: strings.ToLower(l.TxHash), LogIndex: index.Uint64(),
			From: "0x" + strings.ToLower(l.Topics[1][26:]), Amount: amount})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Block != out[j].Block {
			return out[i].Block < out[j].Block
		}
		return out[i].LogIndex < out[j].LogIndex
	})
	return out, nil
}

// ErrRateLimited is a node answering HTTP 429.
var ErrRateLimited = errors.New("rate limited")

// IsRateLimited reports whether err is a node refusing a call for how
// often it is asked, not for what was asked: HTTP 429, or an RPC error
// saying so. mainnet.base.org answers "request limit reached". Some nodes
// use code -32005 for this too, which is also what others use for a range
// that is too large, so the words decide.
func IsRateLimited(err error) bool {
	if errors.Is(err, ErrRateLimited) {
		return true
	}
	var re *rpcError
	if !errors.As(err, &re) {
		return false
	}
	if re.Code == 429 || re.Code == -32016 || re.Code == -32029 {
		return true
	}
	m := strings.ToLower(re.Message)
	for _, s := range []string{"rate limit", "request limit", "too many requests", "over rate", "throttl", "requests per", "rate-limit"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// rangeTooLarge reports whether err is a node refusing an eth_getLogs
// call for covering too many blocks or matching too many logs. Nodes
// word it differently and several use code -32005 (limit exceeded). A
// rate limit is not one: halving the range would only ask more often.
func rangeTooLarge(err error) bool {
	if IsRateLimited(err) {
		return false
	}
	var re *rpcError
	if !errors.As(err, &re) {
		return false
	}
	if re.Code == -32005 {
		return true
	}
	m := strings.ToLower(re.Message)
	for _, s := range []string{"range", "too large", "too many", "limit", "exceed", "more than", "response size"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// Transfers is what a TransferReader knows of the transfers to one
// address: every one in blocks FromBlock..ToBlock, oldest first.
type Transfers struct {
	FromBlock uint64
	ToBlock   uint64
	// Partial is set when the request budget ran out before the whole
	// window was read: FromBlock is then later than the window's start.
	Partial   bool
	Transfers []Transfer
}

// Defaults for a TransferReader on Base.
const (
	// BaseWindow is a week of Base's 2-second blocks, the same span as
	// the directory's 100,800 Aether blocks.
	BaseWindow = 302_400
	// DefaultLogChunk is how many blocks one eth_getLogs call asks for:
	// mainnet.base.org refuses ranges over 10,000 blocks.
	DefaultLogChunk = 10_000
	// DefaultLogBudget is how many requests one refresh of one address
	// may make: a first read of BaseWindow takes about 32.
	DefaultLogBudget = 64
	// DefaultLogPace is the least time between two eth_getLogs calls of
	// one refresh, so a first read doesn't burst into a public node's
	// rate limit: about 8 s for a whole window.
	DefaultLogPace = 250 * time.Millisecond
	// partialTTL is how long a partial answer (the budget ran out, or the
	// node stopped answering partway) is served before the next refresh
	// goes on reading further back.
	partialTTL  = time.Minute
	minLogChunk = 16
)

// TransferReader reads token's transfers to addresses, keeping each
// address's answer for TTL and then reading only the blocks since.
type TransferReader struct {
	RPC   *RPC
	Token string
	// Window is how many blocks back from the latest to read (BaseWindow).
	Window uint64
	// Chunk is the widest block range asked of eth_getLogs
	// (DefaultLogChunk); it is halved when the node says a range is too
	// large, and stays halved.
	Chunk uint64
	// Budget is the most requests one refresh makes (DefaultLogBudget).
	Budget int
	// Pace is the least time between two eth_getLogs calls of one refresh
	// (DefaultLogPace; negative: none).
	Pace time.Duration
	TTL  time.Duration // 10 minutes
	// MaxAddresses bounds how many addresses are followed at once (64).
	MaxAddresses int
	// RefreshTimeout bounds one refresh (60 s), which runs apart from the
	// caller: a caller that gives up doesn't stop it.
	RefreshTimeout time.Duration

	mu      sync.Mutex
	chunk   uint64
	entries map[string]*transferEntry
}

type transferEntry struct {
	have     bool
	val      Transfers
	at       time.Time // when val was last brought up to date
	err      error
	errAt    time.Time
	used     time.Time
	inflight chan struct{}
}

// ErrStillReading is returned when the caller's context ends before a
// refresh does. The refresh goes on; a later call gets its answer.
var ErrStillReading = errors.New("still reading transfers")

// To returns the transfers to addr in the window, from the cache when
// it's fresh.
func (r *TransferReader) To(ctx context.Context, addr string) (Transfers, error) {
	a, err := decodeAddress(addr)
	if err != nil {
		return Transfers{}, err
	}
	key := fmt.Sprintf("0x%x", a[:])
	ttl := r.TTL
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	max := r.MaxAddresses
	if max <= 0 {
		max = 64
	}
	now := time.Now()

	r.mu.Lock()
	if r.entries == nil {
		r.entries = map[string]*transferEntry{}
	}
	e, ok := r.entries[key]
	if !ok {
		if len(r.entries) >= max {
			for k, old := range r.entries {
				if old.inflight == nil && now.Sub(old.used) > time.Hour {
					delete(r.entries, k)
				}
			}
			if len(r.entries) >= max {
				r.mu.Unlock()
				return Transfers{}, fmt.Errorf("already following %d addresses", max)
			}
		}
		e = &transferEntry{}
		r.entries[key] = e
	}
	e.used = now
	if e.inflight == nil {
		fresh := ttl
		if e.val.Partial && fresh > partialTTL {
			fresh = partialTTL
		}
		if e.have && e.err == nil && now.Sub(e.at) < fresh {
			v := e.val
			r.mu.Unlock()
			return v, nil
		}
		if e.err != nil && now.Sub(e.errAt) < time.Minute {
			err := e.err // retry a failed read a minute later, not at once
			r.mu.Unlock()
			return Transfers{}, err
		}
		e.inflight = make(chan struct{})
		go r.refresh(context.WithoutCancel(ctx), key, e)
	}
	done := e.inflight
	r.mu.Unlock()

	select {
	case <-done:
	case <-ctx.Done():
		return Transfers{}, ErrStillReading
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if e.err != nil {
		return Transfers{}, e.err
	}
	return e.val, nil
}

func (r *TransferReader) refresh(ctx context.Context, key string, e *transferEntry) {
	timeout := r.RefreshTimeout
	if timeout <= 0 {
		timeout = time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	r.mu.Lock()
	prev, have := e.val, e.have
	r.mu.Unlock()
	val, err := r.read(ctx, key, prev, have)

	r.mu.Lock()
	if err != nil {
		e.err, e.errAt = err, time.Now()
	} else {
		e.val, e.have, e.at, e.err = val, true, time.Now(), nil
	}
	close(e.inflight)
	e.inflight = nil
	r.mu.Unlock()
}

// read brings prev up to the latest block within the request budget. It
// reads newest blocks first, so when the budget runs out what it has is
// the recent end of the window, without gaps.
func (r *TransferReader) read(ctx context.Context, addr string, prev Transfers, have bool) (Transfers, error) {
	budget := r.Budget
	if budget <= 0 {
		budget = DefaultLogBudget
	}
	window := r.Window
	if window == 0 {
		window = BaseWindow
	}
	budget--
	latest, err := r.RPC.BlockNumber(ctx)
	if err != nil {
		return Transfers{}, err
	}
	var start uint64
	if latest+1 > window {
		start = latest + 1 - window
	}
	// What's kept from before: only if it reaches into the new window and
	// isn't ahead of this node.
	if !have || prev.ToBlock > latest || prev.ToBlock+1 < start {
		prev, have = Transfers{}, false
	}

	// Downward from the latest block: first to just above what's kept,
	// then on below it to the window's start.
	out := Transfers{ToBlock: latest, FromBlock: latest + 1}
	var got [][]Transfer // newest chunk first
	stop := start
	if have {
		stop = prev.ToBlock + 1
	}
	joined := !have
	var last time.Time // the previous eth_getLogs call, for Pace
	for {
		lo, chunks, exhausted, err := r.readDown(ctx, addr, out.FromBlock, stop, &budget, &last)
		got = append(got, chunks...)
		if err != nil {
			// What was read is the recent end of the window, without gaps:
			// keep it, marked partial, and let the next refresh go on from
			// there, instead of starting over (a rate limit would then
			// never be got past).
			if len(chunks) == 0 && out.FromBlock == latest+1 {
				return Transfers{}, err
			}
			out.FromBlock = lo
			break
		}
		out.FromBlock = lo
		if exhausted {
			break
		}
		if joined {
			break
		}
		// Reached what was kept: take it, then go on below it if it
		// stopped short of the window's start (an earlier partial read).
		joined = true
		kept := prev.Transfers
		got = append(got, kept)
		out.FromBlock = prev.FromBlock
		if prev.FromBlock <= start {
			break
		}
		stop = start
	}
	for i := len(got) - 1; i >= 0; i-- {
		for _, t := range got[i] {
			if t.Block >= start {
				out.Transfers = append(out.Transfers, t)
			}
		}
	}
	if out.FromBlock < start {
		out.FromBlock = start
	}
	out.Partial = out.FromBlock > start
	return out, nil
}

// readDown reads blocks stop..below-1, newest chunk first, and returns the
// lowest block it covered. exhausted is set when the budget ran out first.
// On an error it still returns what it read before it, down to lo.
func (r *TransferReader) readDown(ctx context.Context, addr string, below, stop uint64, budget *int, last *time.Time) (lo uint64, chunks [][]Transfer, exhausted bool, err error) {
	lo = below
	for lo > stop {
		if *budget <= 0 {
			return lo, chunks, true, nil
		}
		chunk := r.chunkSize()
		from := stop
		if lo-stop > chunk {
			from = lo - chunk
		}
		if err := r.pace(ctx, last); err != nil {
			return lo, chunks, false, err
		}
		*budget--
		ts, err := r.RPC.TransfersTo(ctx, r.Token, addr, from, lo-1)
		if err != nil {
			if rangeTooLarge(err) && lo-from > 1 {
				if chunk/2 < minLogChunk {
					return lo, chunks, false, fmt.Errorf("the node refuses even %d-block log ranges: %w", chunk, err)
				}
				r.halveChunk(chunk)
				continue
			}
			return lo, chunks, false, err
		}
		chunks = append(chunks, ts)
		lo = from
	}
	return lo, chunks, false, nil
}

// pace waits until Pace has passed since the previous call, then notes
// this one.
func (r *TransferReader) pace(ctx context.Context, last *time.Time) error {
	gap := r.Pace
	if gap == 0 {
		gap = DefaultLogPace
	}
	if gap > 0 && !last.IsZero() {
		if wait := gap - time.Since(*last); wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			}
		}
	}
	*last = time.Now()
	return nil
}

func (r *TransferReader) chunkSize() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.chunk == 0 {
		r.chunk = r.Chunk
		if r.chunk == 0 {
			r.chunk = DefaultLogChunk
		}
	}
	return r.chunk
}

func (r *TransferReader) halveChunk(from uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.chunk == from { // another address's refresh may have halved it already
		r.chunk = from / 2
	}
}

// NewTransferReader reads token's transfers over rpcURL ("off" or "":
// none) with the defaults above.
func NewTransferReader(rpcURL, token string) *TransferReader {
	if rpcURL == "" || rpcURL == "off" {
		return nil
	}
	return &TransferReader{RPC: &RPC{URL: rpcURL}, Token: token}
}
