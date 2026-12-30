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

	calls   paywall.CallOutcomes // how settled call escrows ended
	settled sync.Map             // escrow id -> jobs.EscrowState, settled ones only
	specs   sync.Map             // spec hash -> *jobs.Spec
	misses  sync.Map             // spec hash -> time of the host's 404
}

// marketReadTimeout bounds each chain read a market makes.
const marketReadTimeout = 20 * time.Second

func newLiveMarket(dial func() (*wallet.Client, error), chainID, jobsHost, baseRPC string) *liveMarket {
	m := &liveMarket{dial: dial, board: jobs.FromClient(dial), jobsHost: strings.TrimRight(jobsHost, "/")}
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
			return withClient(dial, func(c *wallet.Client) ([]wallet.IncomingPayment, error) {
				return c.GetIncomingPayments(directory.Address(), 1, 5000)
			})
		},
		ScanPayee: func(address string, since int64) ([]wallet.IncomingPayment, error) {
			return withClient(dial, func(c *wallet.Client) ([]wallet.IncomingPayment, error) {
				return c.GetIncomingPayments(address, since, 5000)
			})
		},
		LatestHeight: func() (int64, error) {
			return withClient(dial, func(c *wallet.Client) (int64, error) { return c.GetLatestHeight() })
		},
		SellerBonds: func(sellers []string) (map[string]jobs.SellerBonds, error) {
			return m.SellerBonds(context.Background(), sellers)
		},
		SellerCalls: m.sellerCalls,
	}
	return m
}

// withClient dials, runs f and closes, with marketReadTimeout.
func withClient[T any](dial func() (*wallet.Client, error), f func(*wallet.Client) (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := dial()
		if err != nil {
			ch <- result{err: err}
			return
		}
		defer c.Close()
		v, err := f(c)
		ch <- result{v, err}
	}()
	t := time.NewTimer(marketReadTimeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-t.C:
		var zero T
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
		if v, ok := m.settled.Load(h.EscrowID); ok {
			return v.(jobs.EscrowState), nil
		}
		st, err := withClient(m.dial, func(c *wallet.Client) (jobs.EscrowState, error) {
			return jobs.EscrowStatus(ctx, c, h.EscrowID)
		})
		if err == nil && (st.Status == jobs.EscrowReleased || st.Status == jobs.EscrowRefunded) {
			m.settled.Store(h.EscrowID, st)
		}
		return st, err
	}
}

func (m *liveMarket) SellerBonds(ctx context.Context, sellers []string) (map[string]jobs.SellerBonds, error) {
	return withClient(m.dial, func(c *wallet.Client) (map[string]jobs.SellerBonds, error) {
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
	return withClient(m.dial, func(c *wallet.Client) (map[string]paywall.CallDisputes, error) {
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
	if v, ok := m.specs.Load(hash); ok {
		return v.(*jobs.Spec)
	}
	if v, ok := m.misses.Load(hash); ok && time.Since(v.(time.Time)) < specMissTTL {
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
		m.misses.Store(hash, time.Now())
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
	m.specs.Store(hash, &s)
	m.misses.Delete(hash)
	return &s
}
