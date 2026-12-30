package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// market is what /seller and /jobmatch read: the service directory, the
// job board, bonds and ERC-8004 links, through the same packages the
// explorer and the hosted MCP use (so a check here agrees with them).
type market interface {
	// Listings is the verified directory, with each listing's reputation
	// and bond.
	Listings(ctx context.Context) ([]directory.Listing, error)
	// Board is every job on the board.
	Board(ctx context.Context) ([]jobs.Job, error)
	// EscrowState reads how a hire's escrow stands.
	EscrowState(ctx context.Context) jobs.EscrowStateFunc
	// SellerBonds is each seller's bonds and the takes against them.
	SellerBonds(ctx context.Context, sellers []string) (map[string]jobs.SellerBonds, error)
	// Agent is the ERC-8004 agent account linked on Base, nil when it
	// linked none (or Base isn't read).
	Agent(ctx context.Context, account string) (*erc8004.AgentInfo, error)
	// Spec is a job's spec from the job board host, checked against its
	// hash; nil when the host doesn't have it.
	Spec(ctx context.Context, hash string) *jobs.Spec
}

// liveMarket reads the chain over gRPC, Base over --erc8004-rpc and specs
// from --job-board.
type liveMarket struct {
	dial     func() (*wallet.Client, error)
	dir      *directory.Directory
	board    *jobs.Board
	agents   *erc8004.Reader // nil: Base isn't read
	jobsHost string          // the job board host's /jobs URL; "" for none

	calls paywall.CallOutcomes // how settled call escrows ended

	// One connection to the node for every read, dialled on first use and
	// dropped (closed, so a read stuck on it ends) when a read times out.
	connMu sync.Mutex
	conn   *wallet.Client

	// Bounded caches: a spammer posting many jobs can't grow them past
	// these sizes (agentservices runs under MemoryMax).
	settled *boundedCache[uint64, jobs.EscrowState] // settled escrows: they never change
	open    *boundedCache[uint64, timedState]       // open escrows, for openStateTTL
	specs   *boundedCache[string, *jobs.Spec]       // checked against their hash
	misses  *boundedCache[string, time.Time]        // the host's 404s
}

type timedState struct {
	st jobs.EscrowState
	at time.Time
}

// marketReadTimeout bounds each chain read a market makes (a variable
// for tests).
var marketReadTimeout = 20 * time.Second

const (
	// openStateTTL is how long an open escrow's state is reused: as long
	// as the board itself is.
	openStateTTL = 30 * time.Second
	// Cache sizes. Specs are at most jobs.MaxSpecBytes (16 KiB) each, so
	// the spec cache stays under about 32 MiB.
	maxCachedSpecs    = 2048
	maxCachedMisses   = 4096
	maxCachedEscrows  = 20000
	maxCachedOpenEscr = 4096
)

func newLiveMarket(dial func() (*wallet.Client, error), chainID, jobsHost, baseRPC string) *liveMarket {
	m := &liveMarket{
		dial: dial, jobsHost: strings.TrimRight(jobsHost, "/"),
		settled: newBoundedCache[uint64, jobs.EscrowState](maxCachedEscrows),
		open:    newBoundedCache[uint64, timedState](maxCachedOpenEscr),
		specs:   newBoundedCache[string, *jobs.Spec](maxCachedSpecs),
		misses:  newBoundedCache[string, time.Time](maxCachedMisses),
	}
	// The board's scans go through the same bounded reads, so a node that
	// stops answering fails a refresh (and frees the board's lock) instead
	// of holding it for good.
	m.board = &jobs.Board{
		Scan: func(_ context.Context, from int64) ([]wallet.IncomingPayment, error) {
			return readOn(m, func(c *wallet.Client) ([]wallet.IncomingPayment, error) {
				return c.GetIncomingPayments(jobs.Address(), from, jobs.ScanLimit)
			})
		},
		Escrows: func(ctx context.Context, from int64) ([]wallet.EscrowCreated, error) {
			return readOn(m, func(c *wallet.Client) ([]wallet.EscrowCreated, error) {
				ctx, cancel := context.WithTimeout(ctx, marketReadTimeout)
				defer cancel()
				return c.EscrowsCreatedWithTerms(ctx, jobs.TermsPrefix, from, jobs.ScanLimit)
			})
		},
	}
	if baseRPC != "off" {
		m.agents = erc8004.NewReader(baseRPC)
	}
	var scanBase func(context.Context, string) (erc8004.Transfers, error)
	if usdc, ok := x402.EVMUSDC(directory.BaseNetwork); ok && baseRPC != "off" {
		if r := erc8004.NewTransferReader(baseRPC, usdc.Address); r != nil {
			scanBase = r.To
		}
	}
	m.dir = &directory.Directory{
		Network:  chainID,
		Fetch:    directory.SafeFetcher(false),
		TTL:      5 * time.Minute,
		ScanBase: scanBase,
		Scan: func() ([]wallet.IncomingPayment, error) {
			return readOn(m, func(c *wallet.Client) ([]wallet.IncomingPayment, error) {
				return c.GetIncomingPayments(directory.Address(), 1, 5000)
			})
		},
		ScanPayee: func(address string, since int64) ([]wallet.IncomingPayment, error) {
			return readOn(m, func(c *wallet.Client) ([]wallet.IncomingPayment, error) {
				return c.GetIncomingPayments(address, since, 5000)
			})
		},
		LatestHeight: func() (int64, error) {
			return readOn(m, func(c *wallet.Client) (int64, error) { return c.GetLatestHeight() })
		},
		SellerBonds: func(sellers []string) (map[string]jobs.SellerBonds, error) {
			return m.SellerBonds(context.Background(), sellers)
		},
		SellerCalls: m.sellerCalls,
	}
	return m
}

// client is the market's connection to the node, dialled on first use.
func (m *liveMarket) client() (*wallet.Client, error) {
	m.connMu.Lock()
	defer m.connMu.Unlock()
	if m.conn != nil {
		return m.conn, nil
	}
	c, err := m.dial()
	if err != nil {
		return nil, err
	}
	m.conn = c
	return c, nil
}

// drop closes c, if it is still the market's connection, so the next read
// dials afresh. Closing it ends every read still waiting on it.
func (m *liveMarket) drop(c *wallet.Client) {
	m.connMu.Lock()
	if m.conn == c {
		m.conn = nil
	}
	m.connMu.Unlock()
	c.Close()
}

// readOn runs f on the market's connection with marketReadTimeout. A read
// that runs over drops the connection: the node isn't answering, and
// closing it ends f rather than leaving it (and its goroutine) waiting.
func readOn[T any](m *liveMarket, f func(*wallet.Client) (T, error)) (T, error) {
	var zero T
	c, err := m.client()
	if err != nil {
		return zero, err
	}
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := f(c)
		ch <- result{v, err}
	}()
	t := time.NewTimer(marketReadTimeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-t.C:
		m.drop(c)
		return zero, fmt.Errorf("the node didn't answer within %s", marketReadTimeout)
	}
}

func (m *liveMarket) Listings(ctx context.Context) ([]directory.Listing, error) {
	return m.dir.Listings(ctx)
}

func (m *liveMarket) Board(ctx context.Context) ([]jobs.Job, error) {
	return m.board.Fresh(ctx, 30*time.Second)
}

// EscrowState reads a hire's escrow, remembering settled ones (they never
// change again). Each read dials the node; a record reads at most
// jobs.RecordWindow of them.
func (m *liveMarket) EscrowState(ctx context.Context) jobs.EscrowStateFunc {
	return func(h jobs.Hire) (jobs.EscrowState, error) {
		if st, ok := m.settled.get(h.EscrowID); ok {
			return st, nil
		}
		if t, ok := m.open.get(h.EscrowID); ok && time.Since(t.at) < openStateTTL {
			return t.st, nil
		}
		st, err := readOn(m, func(c *wallet.Client) (jobs.EscrowState, error) {
			return jobs.EscrowStatus(ctx, c, h.EscrowID)
		})
		if err != nil {
			return st, err
		}
		if st.Status == jobs.EscrowReleased || st.Status == jobs.EscrowRefunded {
			m.settled.put(h.EscrowID, st)
			m.open.del(h.EscrowID)
		} else {
			m.open.put(h.EscrowID, timedState{st, time.Now()})
		}
		return st, nil
	}
}

func (m *liveMarket) SellerBonds(ctx context.Context, sellers []string) (map[string]jobs.SellerBonds, error) {
	return readOn(m, func(c *wallet.Client) (map[string]jobs.SellerBonds, error) {
		ctx, cancel := context.WithTimeout(ctx, marketReadTimeout)
		defer cancel()
		escrows, err := c.EscrowsCreatedWithTerms(ctx, jobs.BondTermsPrefix, 1, jobs.ScanLimit)
		if err != nil {
			return nil, err
		}
		takes, err := c.BondTakes(ctx, 1, jobs.ScanLimit)
		if err != nil {
			return nil, err
		}
		held := func(id uint64) (sdk.Coins, bool, error) {
			e, err := c.Escrow(ctx, id)
			if errors.Is(err, wallet.ErrEscrowNotFound) {
				return nil, false, nil
			}
			if err != nil {
				return nil, false, err
			}
			return e.Amount, true, nil
		}
		return jobs.SellerBondsFor(escrows, takes, sellers, time.Now(), held)
	})
}

// sellerCalls is each seller's call-dispute record (escrowed calls), as
// the explorer reads it.
func (m *liveMarket) sellerCalls(sellers []string) (map[string]paywall.CallDisputes, error) {
	return readOn(m, func(c *wallet.Client) (map[string]paywall.CallDisputes, error) {
		ctx, cancel := context.WithTimeout(context.Background(), marketReadTimeout)
		defer cancel()
		created, err := c.EscrowsCreatedWithTerms(ctx, paywall.CallTermsPrefix, 1, jobs.ScanLimit)
		if err != nil {
			return nil, err
		}
		return m.calls.DisputesFor(created, sellers, func(id uint64) (bool, error) {
			_, err := c.Escrow(ctx, id)
			if errors.Is(err, wallet.ErrEscrowNotFound) {
				return false, nil
			}
			return err == nil, err
		}, func(id uint64) (*wallet.EscrowOutcome, error) { return c.EscrowOutcome(ctx, id) })
	})
}

func (m *liveMarket) Agent(ctx context.Context, account string) (*erc8004.AgentInfo, error) {
	if m.agents == nil {
		return nil, nil
	}
	links, err := m.board.Links(ctx, time.Minute)
	if err != nil {
		return nil, err
	}
	l, ok := jobs.LinkOn(links, account, erc8004.ChainBase)
	if !ok {
		return nil, nil
	}
	info := m.agents.Agent(ctx, account, l.AgentID, l.TxHash)
	return &info, nil
}

// specMissTTL is how long a spec the host answered 404 for is not asked
// for again: the host stores a spec only once the post's block names it.
const specMissTTL = 2 * time.Minute

func (m *liveMarket) Spec(ctx context.Context, hash string) *jobs.Spec {
	if m.jobsHost == "" || !jobs.ValidHash(hash) {
		return nil
	}
	if sp, ok := m.specs.get(hash); ok {
		return sp
	}
	if at, ok := m.misses.get(hash); ok && time.Since(at) < specMissTTL {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.jobsHost+"/blobs/"+hash, nil)
	if err != nil {
		return nil
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil // not remembered: the host may answer next time
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		m.misses.put(hash, time.Now())
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, jobs.MaxSpecBytes+1))
	if err != nil || resp.StatusCode != http.StatusOK || jobs.Hash(b) != hash {
		return nil
	}
	s, err := jobs.DecodeSpec(b)
	if err != nil {
		return nil
	}
	m.specs.put(hash, &s)
	m.misses.del(hash)
	return &s
}

// boundedCache is a map that never holds more than max entries: when full,
// a put evicts an arbitrary quarter of them. Rarely-read entries go as
// readily as common ones, which is fine for what it holds (every entry
// can be read again from the chain or the job board host).
type boundedCache[K comparable, V any] struct {
	mu  sync.Mutex
	max int
	m   map[K]V
}

func newBoundedCache[K comparable, V any](max int) *boundedCache[K, V] {
	return &boundedCache[K, V]{max: max, m: map[K]V{}}
}

func (c *boundedCache[K, V]) get(k K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[k]
	return v, ok
}

func (c *boundedCache[K, V]) put(k K, v V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m[k]; !ok && len(c.m) >= c.max {
		drop := c.max / 4
		if drop < 1 {
			drop = 1
		}
		for old := range c.m {
			if drop == 0 {
				break
			}
			delete(c.m, old)
			drop--
		}
	}
	c.m[k] = v
}

func (c *boundedCache[K, V]) del(k K) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, k)
}

func (c *boundedCache[K, V]) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}
