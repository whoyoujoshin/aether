// Package session is a background native miner for one account: threads
// hash the current header, a fresh header replaces it when the work moves
// on, and each find is signed from the account's key and sent to the
// node, one at a time, fee-free (a lone native MsgSubmitPoW needs no
// fee). The desktop app's Mine tab and agentmcp's mining tools run it.
package session

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/miner"
	"github.com/whoyoujoshin/aether/wallet"
	pow "github.com/whoyoujoshin/aether/x/pow"
)

// Config is what a session needs.
// DefaultGas is a find's gas limit unless Config says otherwise. A find
// pays a share of its reward to every active validator, so its gas grows
// with the set: at six validators on aether-1 it passed 400,000 (about
// block 207,000). 1,000,000 is the most a lone native submission may ask
// for and still need no fee (app/mining_fee.go's miningSubmissionMaxGas).
const DefaultGas = 1_000_000

type Config struct {
	Name    string // the account's name in Wallet
	Address string // its bech32 address
	Threads int
	Wallet  *wallet.Wallet
	GRPC    string // node for account lookups, broadcasts and results
	ChainID string // used when the work names no chain
	// ReadWork reads the work to mine on (the explorer's cached answer, or
	// the node's own).
	ReadWork func(context.Context) (miner.Work, error)

	WorkEvery   time.Duration   // how often to read the work again; 5 s by default
	Gas         uint64          // gas limit of a submission; DefaultGas when 0
	LookupWaits []time.Duration // pauses before asking again for the account; LookupWaits by default
	NoAccount   string          // why a find can't be sent from an account the chain doesn't have
	NodeError   func(error) error
	// Sequence, if set, picks each submission's sequence. It gets the
	// chain's sequence and a send that signs and broadcasts at a given
	// sequence and says whether the node took it; it calls send once,
	// holding whatever keeps the account's other signers out meanwhile,
	// and counts a taken sequence as used. Without it the session keeps
	// its own count, which is right only while nothing else signs from
	// the account: two signers counting apart reuse each other's
	// sequences, and the node refuses the second (code 32).
	Sequence func(chainSeq uint64, send func(seq uint64) (taken bool))
	// SequenceMismatch, if set, is told the sequence the node expected
	// when it refuses a submission's (code 32), before the one retry: a
	// Sequence that counts transactions it believes are in the mempool
	// learns that some of them aren't (dropped without landing) and must
	// stop counting them, or every later submission repeats the refusal.
	SequenceMismatch func(expected uint64)
}

var expectedSeq = regexp.MustCompile(`account sequence mismatch, expected (\d+)`)

// ExpectedSequence is the sequence a node's code-32 refusal says it
// expected ("account sequence mismatch, expected N, got M"). CheckTx
// counts the account's transactions already in that node's mempool, so N
// is the right next sequence there.
func ExpectedSequence(rawLog string) (uint64, bool) {
	m := expectedSeq.FindStringSubmatch(rawLog)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseUint(m[1], 10, 64)
	return n, err == nil
}

// Submission is one find and what became of it.
type Submission struct {
	Hash   string `json:"hash,omitempty"`
	Height int64  `json:"height"`
	Nonce  string `json:"nonce"`
	At     int64  `json:"at"`     // unix ms
	Status string `json:"status"` // waiting, sending, pending, accepted, refused, dropped
	Reason string `json:"reason,omitempty"`
}

// Status is a session's state.
type Status struct {
	Running     bool         `json:"running"`
	Name        string       `json:"name,omitempty"`
	Address     string       `json:"address,omitempty"`
	Threads     int          `json:"threads"`
	MaxThreads  int          `json:"maxThreads"`
	Hashes      uint64       `json:"hashes"`
	Rate        float64      `json:"rate"` // hashes a second, about the last 10 s
	Height      int64        `json:"height,omitempty"`
	Difficulty  string       `json:"difficulty,omitempty"`
	Finds       int          `json:"finds"`
	Accepted    int          `json:"accepted"`
	Submissions []Submission `json:"submissions"`
	Error       string       `json:"error,omitempty"`
}

// Session is one running miner.
type Session struct {
	cfg       Config
	addrBytes []byte
	cancel    context.CancelFunc
	hashes    atomic.Uint64

	mu          sync.Mutex
	work        miner.Work
	finds       int
	accepted    int
	submissions []*Submission
	err         string
	samples     []rateSample
	nextSeq     uint64
	haveSeq     bool
	queued      *Submission // the newest find, waiting for the one in flight to reach a block
	queuedH     miner.Header
	sending     bool

	stopped chan struct{} // closed when run returns
}

type rateSample struct {
	at time.Time
	n  uint64
}

// LookupWaits are the default pauses before asking the node again for the
// account a find is signed from. A find can be hours of hashing on a home
// computer and stays valid for a few blocks, so a node that drops one
// request (a lost connection, a slow answer) is worth asking again.
var LookupWaits = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}

// Start begins mining on work, which the caller has just read (so a node
// that can't answer is reported before anything starts).
func Start(cfg Config, work miner.Work) (*Session, error) {
	if cfg.Threads < 1 {
		return nil, fmt.Errorf("threads must be at least 1")
	}
	addr, err := sdk.AccAddressFromBech32(cfg.Address)
	if err != nil {
		return nil, err
	}
	if cfg.WorkEvery <= 0 {
		cfg.WorkEvery = 5 * time.Second
	}
	if cfg.Gas == 0 {
		cfg.Gas = DefaultGas
	}
	if cfg.LookupWaits == nil {
		cfg.LookupWaits = LookupWaits
	}
	if cfg.NoAccount == "" {
		cfg.NoAccount = "this account doesn't exist on chain yet: open it first, or have someone send it AETH"
	}
	if cfg.NodeError == nil {
		cfg.NodeError = func(err error) error { return err }
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Session{cfg: cfg, addrBytes: addr, cancel: cancel, work: work,
		samples: []rateSample{{time.Now(), 0}}, stopped: make(chan struct{})}
	go s.run(ctx)
	return s, nil
}

// Stop asks the session to stop; a find already on its way still lands.
func (s *Session) Stop() { s.cancel() }

// Done is closed once the hashing has stopped.
func (s *Session) Done() <-chan struct{} { return s.stopped }

// Status is the session's state now; maxThreads is what the caller allows.
func (s *Session) Status(maxThreads int) Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	n := s.hashes.Load()
	s.samples = append(s.samples, rateSample{now, n})
	for len(s.samples) > 2 && now.Sub(s.samples[0].at) > 10*time.Second {
		s.samples = s.samples[1:]
	}
	var rate float64
	if first := s.samples[0]; now.Sub(first.at) > 500*time.Millisecond {
		rate = float64(n-first.n) / now.Sub(first.at).Seconds()
	}
	st := Status{Name: s.cfg.Name, Address: s.cfg.Address, Threads: s.cfg.Threads, MaxThreads: maxThreads, Hashes: n,
		Height: s.work.Height, Finds: s.finds, Accepted: s.accepted, Error: s.err, Submissions: []Submission{}}
	select {
	case <-s.stopped:
	default:
		st.Running, st.Rate = true, rate
	}
	if s.work.Difficulty > 0 {
		st.Difficulty = fmt.Sprint(s.work.Difficulty)
	}
	for _, sub := range s.submissions {
		st.Submissions = append(st.Submissions, *sub)
	}
	return st
}

// run mines until ctx ends.
func (s *Session) run(ctx context.Context) {
	defer close(s.stopped)
	threads := s.cfg.Threads
	for ctx.Err() == nil {
		s.mu.Lock()
		work := s.work
		s.mu.Unlock()
		h := work.Header(s.addrBytes, time.Now().Unix())
		jobCtx, stopJob := context.WithCancel(ctx)
		found := make(chan miner.Header, threads)
		var wg sync.WaitGroup
		for i := 0; i < threads; i++ {
			wg.Add(1)
			go func(start uint64) {
				defer wg.Done()
				if f, ok := miner.Search(jobCtx, h, start, uint64(threads), ^uint64(0), &s.hashes); ok {
					found <- f
				}
			}(uint64(i))
		}
		tick := time.NewTicker(s.cfg.WorkEvery)
	wait:
		for {
			select {
			case <-ctx.Done():
				break wait
			case f := <-found:
				s.enqueue(f)
				if next, err := s.cfg.ReadWork(ctx); err == nil {
					s.setWork(next, "")
				}
				break wait
			case <-tick.C:
				next, err := s.cfg.ReadWork(ctx)
				if err != nil {
					s.setWork(work, "can't read the chain: "+err.Error())
					continue
				}
				s.setWork(next, "")
				if work.Stale(next) {
					break wait
				}
			}
		}
		tick.Stop()
		stopJob()
		wg.Wait()
	}
}

func (s *Session) setWork(w miner.Work, errText string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.work, s.err = w, errText
}

// enqueue takes a find. The chain takes one native submission a block, so
// one is sent at a time: a find made while another is on its way waits,
// and a newer one replaces it (a find stays good for RecencyWindow/2
// blocks or more, so waiting loses nothing).
func (s *Session) enqueue(h miner.Header) {
	sub := &Submission{Height: int64(h.Height), Nonce: fmt.Sprint(h.Nonce), At: time.Now().UnixMilli(), Status: "waiting"}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finds++
	if s.queued != nil {
		s.queued.Status, s.queued.Reason = "dropped", "a newer find replaced it while another was on its way"
	}
	s.queued, s.queuedH = sub, h
	s.submissions = append([]*Submission{sub}, s.submissions...)
	if len(s.submissions) > 20 {
		s.submissions = s.submissions[:20]
	}
	if !s.sending {
		s.sending = true
		go s.pump()
	}
}

// pump sends queued finds one at a time until none is left.
func (s *Session) pump() {
	for {
		s.mu.Lock()
		sub, h := s.queued, s.queuedH
		s.queued = nil
		if sub == nil {
			s.sending = false
			s.mu.Unlock()
			return
		}
		sub.Status = "sending"
		s.mu.Unlock()
		s.submit(h, sub)
	}
}

// submit signs and broadcasts a find, then follows it into a block.
func (s *Session) submit(h miner.Header, sub *Submission) {
	set := func(status, reason string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		sub.Status, sub.Reason = status, reason
		if status == "accepted" {
			s.accepted++
		}
	}

	client, err := wallet.NewClient(s.cfg.GRPC)
	if err != nil {
		set("refused", err.Error())
		return
	}
	defer client.Close()
	msg := &pow.MsgSubmitPoW{Miner: s.cfg.Address, Submission: &pow.MsgSubmitPoW_Native{Native: &pow.NativeSubmission{
		Height: h.Height, Timestamp: h.Timestamp, PrevHash: h.PrevHash, MerkleRoot: h.MerkleRoot, Nonce: h.Nonce, Difficulty: h.Difficulty}}}

	var res wallet.BroadcastResult
	for attempt := 0; attempt < 2; attempt++ {
		num, seq, reason := AccountForFind(client.GetAccountInfo, s.cfg.Address, s.cfg.LookupWaits, s.cfg.NoAccount, s.cfg.NodeError)
		if reason != "" {
			set("refused", reason)
			return
		}
		s.mu.Lock()
		chain := s.work.ChainID
		s.mu.Unlock()
		if chain == "" {
			chain = s.cfg.ChainID
		}
		var sendErr error
		send := func(seq uint64) bool {
			signed, err := s.cfg.Wallet.BuildAndSignMsgTx(s.cfg.Name, msg, wallet.TxParams{ChainID: chain, AccountNumber: num, Sequence: seq, GasLimit: s.cfg.Gas,
				Fees: sdk.NewCoins(sdk.NewCoin("uaeth", math.ZeroInt()))})
			if err != nil {
				sendErr = err
				return false
			}
			res, err = client.BroadcastTx(signed)
			if err != nil {
				sendErr = s.cfg.NodeError(err)
				return false
			}
			return res.Code == 0
		}
		if s.cfg.Sequence != nil {
			s.cfg.Sequence(seq, send)
		} else {
			s.mu.Lock()
			if s.haveSeq && s.nextSeq > seq {
				seq = s.nextSeq
			}
			s.mu.Unlock()
			if send(seq) {
				s.mu.Lock()
				s.nextSeq, s.haveSeq = seq+1, true
				s.mu.Unlock()
			}
		}
		if sendErr != nil {
			set("refused", sendErr.Error())
			return
		}
		if res.Code == 32 && attempt == 0 { // account sequence mismatch: ask the chain again
			if n, ok := ExpectedSequence(res.RawLog); ok && s.cfg.SequenceMismatch != nil {
				s.cfg.SequenceMismatch(n)
			}
			s.mu.Lock()
			s.haveSeq = false
			s.mu.Unlock()
			continue
		}
		break
	}
	s.mu.Lock()
	sub.Hash = res.TxHash
	s.mu.Unlock()
	if res.Code != 0 {
		set("refused", RefusalReason(res.RawLog))
		return
	}
	set("pending", "")
	for i := 0; i < 30; i++ {
		time.Sleep(3 * time.Second)
		d, err := client.GetTransactionByHash(res.TxHash)
		if errors.Is(err, wallet.ErrTransactionNotFound) || err != nil {
			continue
		}
		if d.Code == 0 {
			set("accepted", "")
		} else {
			set("refused", RefusalReason(d.RawLog))
		}
		return
	}
	set("refused", "not in a block after a minute and a half")
}

// IsNotFound reports whether a node's answer means it has no account at
// the address, as opposed to the node not answering.
func IsNotFound(err error) bool {
	return status.Code(err) == codes.NotFound || strings.Contains(err.Error(), "not found")
}

// AccountForFind reads the account number and sequence a find is signed
// with. reason is "" on success; otherwise it says why the find can't be
// sent: the chain has no such account (noAccount), or the node never
// answered. Only the node's own "not found" says the account doesn't
// exist.
func AccountForFind(get func(string) (uint64, uint64, error), address string, waits []time.Duration, noAccount string, nodeError func(error) error) (num, seq uint64, reason string) {
	for i := 0; ; i++ {
		num, seq, err := get(address)
		if err == nil {
			return num, seq, ""
		}
		if IsNotFound(err) {
			return 0, 0, noAccount
		}
		if i == len(waits) {
			return 0, 0, "couldn't read this account from the node, so the find wasn't sent: " + nodeError(err).Error()
		}
		time.Sleep(waits[i])
	}
}

// RefusalReason says in a few words why the chain refused a submission.
func RefusalReason(log string) string {
	switch {
	case strings.Contains(log, "already been accepted at height"):
		return "another miner's find took this block"
	case strings.Contains(log, "blocks behind current height"):
		return "too late: the block it was mined on is too old"
	case strings.Contains(log, "exact mining header has already been accepted"):
		return "already submitted"
	case strings.Contains(log, "below required difficulty"):
		return "difficulty went up before it landed"
	}
	if len(log) > 160 {
		return log[:160] + "…"
	}
	return log
}
