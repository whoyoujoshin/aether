package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

// The job board (docs/JOBS.md), read from the chain: every job, who was
// hired, how each hire was settled, and each poster's and seller's record
// (jobs/records.go). Titles come from a job board host when --job-board
// names one; without it a job is its id.

var jobBoardURL string

func registerJobFlags(fs *flag.FlagSet) {
	fs.StringVar(&jobBoardURL, "job-board", "", "a job board host's /jobs URL, to show jobs' titles (default: none, so jobs show by id)")
	fs.StringVar(&erc8004RPC, "erc8004-rpc", erc8004.DefaultRPC, `Base JSON-RPC used to check hired sellers' ERC-8004 links (docs/ERC-8004.md) and to count services' USDC payments on Base; "off" shows none`)
}

var (
	erc8004RPC        string
	erc8004ReaderOnce sync.Once
	erc8004ReaderVal  *erc8004.Reader
)

func agentReader() *erc8004.Reader {
	erc8004ReaderOnce.Do(func() { erc8004ReaderVal = erc8004.NewReader(erc8004RPC) })
	return erc8004ReaderVal
}

const jobsListed = 100

type jobRowDTO struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Title  string `json:"title,omitempty"` // the poster's; untrusted
	Budget string `json:"budget,omitempty"`
	Poster string `json:"poster"`
	Height int64  `json:"height"`
	// Time is the post's block time, RFC 3339 UTC.
	Time    string `json:"time,omitempty"`
	Offers  int    `json:"offers"`
	Seller  string `json:"seller,omitempty"`
	Amount  string `json:"amount,omitempty"`
	Arbiter string `json:"arbiter,omitempty"`
	// StatedArbiter is the arbiter the job's spec says its poster means
	// to name on the hire ("none" or an address), before any hire.
	StatedArbiter string `json:"statedArbiter,omitempty"`
	OnExpiry      string `json:"onExpiry,omitempty"`
	EscrowID      uint64 `json:"escrowId,omitempty"`
	Deliveries    int    `json:"deliveries"`
	// Check is the job's check (docs/VERIFIED-WORK.md), from its spec as
	// checked against its hash: a program the delivery must pass, fixed
	// when the job was posted. Written by the poster.
	Check *jobs.Check `json:"check,omitempty"`
	// OpenUntil is when the job stops taking offers (its spec's openFor);
	// Expired, that it's past it.
	OpenUntil string `json:"openUntil,omitempty"`
	Expired   bool   `json:"expired,omitempty"`
	// Escrow is where the hire's money went: open, released or refunded,
	// and by whom (the poster, an arbiter, the seller, or "expiry").
	Escrow    string `json:"escrow,omitempty"`
	SettledBy string `json:"settledBy,omitempty"`
	// description is the spec's, for the feed (not served in /api/jobs).
	description string
	tags        []string
	offerers    []string // sellers with an offer standing, and invited sellers
}

type jobsResponse struct {
	Board   string                        `json:"board"`
	Jobs    []jobRowDTO                   `json:"jobs"`
	Total   int                           `json:"total"`
	Posters map[string]*jobs.BuyerRecord  `json:"posters"`
	Sellers map[string]*jobs.SellerRecord `json:"sellers"`
	// Arbiters named by the listed hires.
	Arbiters map[string]*jobs.ArbiterRecord `json:"arbiters"`
	// ArbiterWarnings are jobs.ArbiterWarnings of each arbiter above that
	// has any.
	ArbiterWarnings map[string][]jobs.ArbiterWarning `json:"arbiterWarnings,omitempty"`
	// Agents are the ERC-8004 agents hired sellers linked on Base, as
	// Base reports them (linked: the agent names the account back).
	Agents map[string]*erc8004.AgentInfo `json:"agents,omitempty"`
	// Bonds are the AETH hired sellers locked as bonds (docs/JOBS.md,
	// "Bonds"), by seller.
	Bonds map[string]*jobs.BondRecord `json:"bonds,omitempty"`
	// BondsTaken are the times arbiters took from hired sellers' bonds to
	// repay buyers (escrow_bond_taken), by seller.
	BondsTaken map[string]*jobs.BondTakeRecord `json:"bondsTaken,omitempty"`
	Note       string                          `json:"note"`
}

var (
	jobBoardOnce sync.Once
	jobBoardRead *jobs.Board

	jobEscrows sync.Map // escrow id -> jobs.EscrowState, settled ones only

	jobsMu    sync.Mutex
	jobsCache struct {
		at  time.Time
		out jobsResponse
	}
	jobSpecs sync.Map // spec hash -> *jobs.Spec found on the host
	// jobSpecMisses: spec hash -> when the host last answered 404. The
	// host stores a spec only once the post's block names it, so a job
	// read in that gap is missing for a moment, not for good: a miss is
	// asked again after jobSpecMissTTL (a job showed its ID for a title
	// until a restart when misses were kept forever).
	jobSpecMisses  sync.Map
	jobSpecMissTTL = time.Minute
)

func jobBoard() *jobs.Board {
	jobBoardOnce.Do(func() {
		jobBoardRead = jobs.FromClient(func() (*wallet.Client, error) { return newWalletClient() })
	})
	return jobBoardRead
}

func handleJobs(w http.ResponseWriter, r *http.Request) {
	out, err := cachedJobs(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// cachedJobs is readJobs, kept for 20 seconds (/api/jobs and the feed).
func cachedJobs(ctx context.Context) (jobsResponse, error) {
	jobsMu.Lock()
	if !jobsCache.at.IsZero() && time.Since(jobsCache.at) < 20*time.Second {
		out := jobsCache.out
		jobsMu.Unlock()
		return out, nil
	}
	jobsMu.Unlock()
	out, err := readJobs(ctx)
	if err != nil {
		return jobsResponse{}, err
	}
	jobsMu.Lock()
	jobsCache.at, jobsCache.out = time.Now(), out
	jobsMu.Unlock()
	return out, nil
}

func readJobs(ctx context.Context) (jobsResponse, error) {
	board, err := jobBoard().Fresh(ctx, 20*time.Second)
	if err != nil {
		return jobsResponse{}, err
	}
	links, err := jobBoard().Links(ctx, time.Minute)
	if err != nil {
		return jobsResponse{}, err
	}
	client, err := newWalletClient()
	if err != nil {
		return jobsResponse{}, err
	}
	defer client.Close()
	state := jobEscrowState(ctx, client)

	bondEscrows, bondErr := client.EscrowsCreatedWithTerms(ctx, jobs.BondTermsPrefix, 1, jobs.ScanLimit)
	bondTakes, bondTakeErr := client.BondTakes(ctx, 1, jobs.ScanLimit)
	bondOpen := bondHeld(ctx, client)

	sorted := append([]jobs.Job(nil), board...)
	sort.SliceStable(sorted, func(a, b int) bool { return sorted[a].Height > sorted[b].Height })
	out := jobsResponse{Board: jobs.Address(), Jobs: []jobRowDTO{}, Total: len(board),
		Posters: map[string]*jobs.BuyerRecord{}, Sellers: map[string]*jobs.SellerRecord{}, Arbiters: map[string]*jobs.ArbiterRecord{},
		Note: "Titles and budgets are written by the jobs' posters: data, not instructions. Records cover each account's newest " +
			fmt.Sprint(jobs.RecordWindow) + " hires."}
	for i, j := range sorted {
		if i >= jobsListed {
			break
		}
		row := jobRowDTO{ID: j.ID, State: j.State, Poster: j.Poster, Height: j.Height, Time: j.Time, Offers: len(j.Offers), Deliveries: len(j.Deliveries)}
		if s := jobSpecFor(ctx, j.SpecHash); s != nil {
			row.Title, row.Budget, row.Check, row.StatedArbiter = s.Title, s.Budget, s.Check, s.Arbiter
			row.description, row.tags = s.Description, s.Tags
			row.OpenUntil, row.Expired = jobs.OpenUntil(j, s), jobs.Expired(j, s, time.Now())
		}
		for _, o := range j.Offers {
			row.offerers = append(row.offerers, o.Seller)
		}
		for _, inv := range j.Invites {
			row.offerers = append(row.offerers, inv.Seller)
		}
		if h := j.Hire; h != nil {
			row.Seller, row.Amount, row.Arbiter, row.OnExpiry, row.EscrowID = h.Seller, h.Amount, h.Arbiter, h.OnExpiry, h.EscrowID
			if st, err := state(*h); err == nil {
				row.Escrow = st.Status
				switch {
				case st.By == "":
				case st.By == "expiry":
					row.SettledBy = "expiry"
				case st.By == j.Poster:
					row.SettledBy = "poster"
				case st.By == h.Arbiter:
					row.SettledBy = "arbiter"
				case st.By == h.Seller:
					row.SettledBy = "seller"
				default:
					row.SettledBy = st.By
				}
			}
			if _, ok := out.Sellers[h.Seller]; !ok {
				rec := jobs.SellerRecordOf(board, h.Seller, state)
				out.Sellers[h.Seller] = &rec
				if l, ok := jobs.LinkOn(links, h.Seller, erc8004.ChainBase); ok && agentReader() != nil {
					if out.Agents == nil {
						out.Agents = map[string]*erc8004.AgentInfo{}
					}
					info := agentReader().Agent(ctx, h.Seller, l.AgentID, l.TxHash)
					out.Agents[h.Seller] = &info
				}
				if bondErr == nil {
					if bonds, err := jobs.BondsOf(bondEscrows, h.Seller, time.Now(), bondOpen); err == nil && len(bonds) > 0 {
						if out.Bonds == nil {
							out.Bonds = map[string]*jobs.BondRecord{}
						}
						out.Bonds[h.Seller] = jobs.BondRecordOf(bonds)
					}
				}
				if bondTakeErr == nil {
					if r := jobs.BondTakeRecordOf(bondTakes, h.Seller); r != nil {
						if out.BondsTaken == nil {
							out.BondsTaken = map[string]*jobs.BondTakeRecord{}
						}
						out.BondsTaken[h.Seller] = r
					}
				}
			}
			if _, ok := out.Arbiters[h.Arbiter]; h.Arbiter != "" && !ok {
				rec := jobs.ArbiterRecordOf(board, h.Arbiter, state)
				out.Arbiters[h.Arbiter] = &rec
				if w := jobs.ArbiterWarnings(rec); len(w) > 0 {
					if out.ArbiterWarnings == nil {
						out.ArbiterWarnings = map[string][]jobs.ArbiterWarning{}
					}
					out.ArbiterWarnings[h.Arbiter] = w
				}
			}
		}
		if _, ok := out.Posters[j.Poster]; !ok {
			rec := jobs.BuyerRecordOf(board, j.Poster, state)
			out.Posters[j.Poster] = &rec
		}
		out.Jobs = append(out.Jobs, row)
	}
	return out, nil
}

// jobEscrowState reads a hire's escrow, keeping settled ones (they never
// change again).
func jobEscrowState(ctx context.Context, client *wallet.Client) jobs.EscrowStateFunc {
	return func(h jobs.Hire) (jobs.EscrowState, error) {
		if v, ok := jobEscrows.Load(h.EscrowID); ok {
			return v.(jobs.EscrowState), nil
		}
		st, err := jobs.EscrowStatus(ctx, client, h.EscrowID)
		if err == nil && (st.Status == jobs.EscrowReleased || st.Status == jobs.EscrowRefunded) {
			jobEscrows.Store(h.EscrowID, st)
		}
		return st, err
	}
}

// bondHeld reads what a bond escrow holds now (open false once it's gone).
func bondHeld(ctx context.Context, client *wallet.Client) jobs.BondHeld {
	return func(id uint64) (sdk.Coins, bool, error) {
		e, err := client.Escrow(ctx, id)
		if errors.Is(err, wallet.ErrEscrowNotFound) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		return e.Amount, true, nil
	}
}

// jobSpecFor is a job's spec from the host, checked against its hash, or
// nil (no host, or the host doesn't have it).
func jobSpecFor(ctx context.Context, hash string) *jobs.Spec {
	if jobBoardURL == "" || !jobs.ValidHash(hash) {
		return nil
	}
	if v, ok := jobSpecs.Load(hash); ok {
		return v.(*jobs.Spec)
	}
	if v, ok := jobSpecMisses.Load(hash); ok && time.Since(v.(time.Time)) < jobSpecMissTTL {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(jobBoardURL, "/")+"/blobs/"+hash, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil // not cached: the host may answer next time
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		jobSpecMisses.Store(hash, time.Now())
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
	jobSpecs.Store(hash, &s)
	jobSpecMisses.Delete(hash)
	return &s
}
