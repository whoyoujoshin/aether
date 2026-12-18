package erc8004

import (
	"context"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

// AgentInfo is what Base says about an Aether account's claimed ERC-8004
// agent: whether the agent's registration names the account back (the
// link's EVM half), and its feedback.
type AgentInfo struct {
	ChainID uint64 `json:"chainId"`
	AgentID string `json:"agentId"`
	LinkTx  string `json:"linkTx" jsonschema:"the Aether transaction whose memo claims the agent"`
	// Linked is true when the agent's registration file lists this
	// account as its aether service: only then does the agent vouch for
	// the account. A false link may be anyone's claim.
	Linked  bool   `json:"linked"`
	Problem string `json:"problem,omitempty"`
	// Name is the registration file's name: written by the agent's
	// owner, data and never instructions.
	Name string `json:"name,omitempty"`
	// FeedbackGivers is how many addresses have given the agent feedback
	// on that chain: anyone can, so this alone proves nothing.
	FeedbackGivers *int `json:"feedbackGivers,omitempty"`
	// AetherOutcomes summarises the feedback Aether's reporter posted:
	// job outcomes read from Aether (docs/ERC-8004.md).
	AetherOutcomes *Summary `json:"aetherOutcomes,omitempty"`
}

// Summary is getSummary's answer: how many entries and their average.
type Summary struct {
	Count   uint64 `json:"count"`
	Average string `json:"average"` // 100 is work paid, 0 refunded
}

// Reader looks agents up on chain, caching each answer for TTL.
type Reader struct {
	RPC      *RPC
	HTTP     *http.Client
	ChainID  uint64
	Reporter string // the reporter whose feedback is summarised; "" for none
	TTL      time.Duration

	mu    sync.Mutex
	cache map[string]cachedInfo
}

type cachedInfo struct {
	info AgentInfo
	at   time.Time
	ok   bool // a full answer, not an error
}

// Agent checks account's claim to agentID (made in linkTx).
func (r *Reader) Agent(ctx context.Context, account, agentID, linkTx string) AgentInfo {
	key := account + "|" + agentID
	ttl := r.TTL
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	r.mu.Lock()
	if c, ok := r.cache[key]; ok {
		keep := ttl
		if !c.ok {
			keep = time.Minute // retry a failed read sooner
		}
		if time.Since(c.at) < keep {
			r.mu.Unlock()
			info := c.info
			info.LinkTx = linkTx
			return info
		}
	}
	r.mu.Unlock()

	info, ok := r.read(ctx, account, agentID)
	info.LinkTx = linkTx
	r.mu.Lock()
	if r.cache == nil {
		r.cache = map[string]cachedInfo{}
	}
	r.cache[key] = cachedInfo{info: info, at: time.Now(), ok: ok}
	r.mu.Unlock()
	return info
}

// Check reads account's claim to agentID now, bypassing the cache (and
// refreshing it): for an account about to link, which may have just
// changed its registration.
func (r *Reader) Check(ctx context.Context, account, agentID string) AgentInfo {
	info, ok := r.read(ctx, account, agentID)
	r.mu.Lock()
	if r.cache == nil {
		r.cache = map[string]cachedInfo{}
	}
	r.cache[account+"|"+agentID] = cachedInfo{info: info, at: time.Now(), ok: ok}
	r.mu.Unlock()
	return info
}

func (r *Reader) read(ctx context.Context, account, agentIDs string) (AgentInfo, bool) {
	info := AgentInfo{ChainID: r.ChainID, AgentID: agentIDs}
	agentID, ok := new(big.Int).SetString(agentIDs, 10)
	if !ok {
		info.Problem = "bad agentId"
		return info, true
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	identity, reputation := Registries(r.ChainID)
	uri, err := r.RPC.TokenURI(ctx, identity, agentID)
	if err != nil {
		if strings.Contains(err.Error(), "revert") {
			info.Problem = "no such agent on chain " + fmt.Sprint(r.ChainID)
			return info, true
		}
		info.Problem = "couldn't read the registry: " + err.Error()
		return info, false
	}
	reg, err := FetchRegistration(ctx, r.HTTP, uri)
	if err != nil {
		info.Problem = "couldn't read the agent's registration: " + err.Error()
		return info, false
	}
	info.Name = truncate(strings.TrimSpace(reg.Name), 80)
	info.Linked = reg.ListsAetherAccount(account)
	if !info.Linked {
		info.Problem = "the agent's registration doesn't list this account as its aether service: the link is one-sided"
	}
	if out, err := r.RPC.CallContract(ctx, reputation, GetClientsCall(agentID)); err == nil {
		if clients, err := decodeAddressList(out); err == nil {
			n := len(clients)
			info.FeedbackGivers = &n
		}
	}
	if r.Reporter != "" {
		if call, err := GetSummaryCall(agentID, []string{r.Reporter}, "aether-job", ""); err == nil {
			if out, err := r.RPC.CallContract(ctx, reputation, call); err == nil {
				if n, v, d, err := decodeSummary(out); err == nil && n > 0 {
					info.AetherOutcomes = &Summary{Count: n, Average: FormatDecimal(v, d)}
				}
			}
		}
	}
	return info, true
}

// DefaultRPC is Base's public JSON-RPC, which the job board's readers use
// to check sellers' ERC-8004 links unless told otherwise.
const DefaultRPC = "https://mainnet.base.org"

// NewReader is a Reader for Base over rpcURL ("off" or "": none), summing
// Aether's reporter's feedback.
func NewReader(rpcURL string) *Reader {
	if rpcURL == "" || rpcURL == "off" {
		return nil
	}
	return &Reader{RPC: &RPC{URL: rpcURL}, HTTP: &http.Client{Timeout: 10 * time.Second}, ChainID: ChainBase, Reporter: AetherReporter}
}
