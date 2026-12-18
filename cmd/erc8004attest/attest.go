package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"

	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
)

// Outcomes posted, as tag2. Only settlements someone decided are posted:
// a buyer releasing, or an arbiter that is neither the buyer nor the
// seller ruling. A deadline settling an escrow, or a seller refunding its
// own hire, says nothing about the work.
const (
	Tag1              = "aether-job"
	OutcomeBuyer      = "released-by-buyer"
	OutcomeArbiterYes = "released-by-arbiter"
	OutcomeArbiterNo  = "refunded-by-arbiter"
)

// Evidence is what a feedback entry commits to: its keccak256 (over this
// JSON, keys sorted, no spaces) is the entry's feedbackHash, and every
// field can be read back from Aether by anyone.
type Evidence struct {
	Chain        string `json:"chain"`
	Job          string `json:"job"`
	EscrowID     uint64 `json:"escrowId"`
	Poster       string `json:"poster"`
	Seller       string `json:"seller"`
	Outcome      string `json:"outcome"`
	SettledBy    string `json:"settledBy"`
	SettleTx     string `json:"settleTx,omitempty"`
	Delivered    bool   `json:"delivered"`
	LinkTx       string `json:"linkTx"`
	AgentChainID uint64 `json:"agentChainId"`
	AgentID      string `json:"agentId"`
}

// Canonical is the evidence as hashed: JSON with sorted keys.
func (e Evidence) Canonical() []byte {
	bz, _ := json.Marshal(e)
	var m map[string]any
	_ = json.Unmarshal(bz, &m)
	out, _ := json.Marshal(m) // encoding/json sorts map keys
	return out
}

// Decision is what a run does about one settled job.
type Decision struct {
	Job          string    `json:"job"`
	Seller       string    `json:"seller"`
	Action       string    `json:"action"` // "would-post", "posted", "pending", "skip", "error"
	Reason       string    `json:"reason,omitempty"`
	AgentID      string    `json:"agentId,omitempty"`
	Value        *int64    `json:"value,omitempty"`
	Tag2         string    `json:"tag2,omitempty"`
	FeedbackURI  string    `json:"feedbackURI,omitempty"`
	FeedbackHash string    `json:"feedbackHash,omitempty"`
	Evidence     *Evidence `json:"evidence,omitempty"`
	Tx           string    `json:"tx,omitempty"`

	feedback *erc8004.Feedback
}

// Chain is what deciding needs from the EVM chain.
type Chain interface {
	TokenURI(ctx context.Context, identity string, agentID *big.Int) (string, error)
	MayGiveFeedback(ctx context.Context, identity, from string, agentID *big.Int) (bool, error)
}

// Deciding inputs.
type Inputs struct {
	AetherChain string // "aether-1"
	Explorer    string // https://explorer.aethchain.org
	ChainID     uint64 // the EVM chain feedback goes to
	Identity    string // its identity registry
	Reporter    string // the EVM address posting feedback ("" in a dry run without a key)

	Board  []jobs.Job
	Links  map[string][]jobs.Link
	Escrow jobs.EscrowStateFunc
	Chain  Chain
	// Registration reads an agent's registration file from its URI.
	Registration func(ctx context.Context, uri string) (*erc8004.Registration, error)
	// Done says whether a job's feedback was already posted (or is
	// pending).
	Done func(job string) bool
}

// outcome maps a settled hire to what is posted, or a reason not to.
func outcome(j jobs.Job, st jobs.EscrowState) (value int64, tag2, skip string) {
	h := j.Hire
	switch {
	case st.Status == jobs.EscrowOpen:
		return 0, "", "escrow still open"
	case st.Status != jobs.EscrowReleased && st.Status != jobs.EscrowRefunded:
		return 0, "", "escrow outcome unknown"
	case j.Poster == h.Seller:
		return 0, "", "poster and seller are the same account"
	case st.By == "expiry":
		return 0, "", "settled by its deadline: nobody judged the work"
	case st.Status == jobs.EscrowReleased && st.By == j.Poster:
		return 100, OutcomeBuyer, ""
	case st.By == h.Seller:
		return 0, "", "the seller settled it"
	case h.Arbiter != "" && st.By == h.Arbiter:
		if h.Arbiter == j.Poster || h.Arbiter == h.Seller {
			return 0, "", "the arbiter is a party to the job"
		}
		if st.Status == jobs.EscrowReleased {
			return 100, OutcomeArbiterYes, ""
		}
		return 0, OutcomeArbiterNo, ""
	}
	return 0, "", "settled by " + st.By + ", not the buyer or the job's arbiter"
}

// Decide goes through the board's settled hires, oldest first, and says
// for each whose seller has a link on in.ChainID what would be posted.
// Jobs whose seller has no link aren't listed at all: there is nobody to
// post about, and listing them would only be noise.
func Decide(ctx context.Context, in Inputs) []Decision {
	hires := make([]jobs.Job, 0, len(in.Board))
	for _, j := range in.Board {
		if j.Hire != nil {
			hires = append(hires, j)
		}
	}
	sort.SliceStable(hires, func(a, b int) bool { return hires[a].Hire.Height < hires[b].Hire.Height })

	regCache := map[string]*erc8004.Registration{}
	regErr := map[string]error{}
	var out []Decision
	for _, j := range hires {
		h := j.Hire
		link, ok := jobs.LinkOn(in.Links, h.Seller, in.ChainID)
		if !ok {
			continue
		}
		d := Decision{Job: j.ID, Seller: h.Seller, AgentID: link.AgentID}
		skip := func(why string) { d.Action, d.Reason = "skip", why; out = append(out, d) }
		if in.Done(j.ID) {
			continue // already posted: nothing new to say
		}
		st, err := in.Escrow(*h)
		if err != nil {
			d.Action, d.Reason = "error", "reading the escrow: "+err.Error()
			out = append(out, d)
			continue
		}
		value, tag2, why := outcome(j, st)
		if why != "" {
			skip(why)
			continue
		}
		agentID, ok := new(big.Int).SetString(link.AgentID, 10)
		if !ok {
			skip("bad agentId")
			continue
		}
		// The EVM side of the link: the agent's registration names this
		// account. Read once per agent per run.
		reg, seen := regCache[link.AgentID]
		if !seen && regErr[link.AgentID] == nil {
			uri, err := in.Chain.TokenURI(ctx, in.Identity, agentID)
			if err == nil {
				reg, err = in.Registration(ctx, uri)
			}
			if err != nil {
				regErr[link.AgentID] = err
			}
			regCache[link.AgentID] = reg
		}
		if err := regErr[link.AgentID]; err != nil {
			skip("reading the agent's registration: " + err.Error())
			continue
		}
		if !reg.ListsAetherAccount(h.Seller) {
			skip(fmt.Sprintf("agent %s's registration doesn't list %s as its aether service: the link is one-sided", link.AgentID, h.Seller))
			continue
		}
		if in.Reporter != "" {
			may, err := in.Chain.MayGiveFeedback(ctx, in.Identity, in.Reporter, agentID)
			if err != nil {
				d.Action, d.Reason = "error", "checking the registry: "+err.Error()
				out = append(out, d)
				continue
			}
			if !may {
				skip("the reporter owns or operates this agent, so the registry refuses its feedback")
				continue
			}
		}
		ev := Evidence{
			Chain: in.AetherChain, Job: j.ID, EscrowID: h.EscrowID, Poster: j.Poster, Seller: h.Seller,
			Outcome: tag2, SettledBy: st.By, SettleTx: st.TxHash, Delivered: len(j.Deliveries) > 0,
			LinkTx: link.TxHash, AgentChainID: link.ChainID, AgentID: link.AgentID,
		}
		var hash [32]byte
		copy(hash[:], erc8004.Keccak256(ev.Canonical()))
		uri := in.Explorer + "/job-board"
		if st.TxHash != "" {
			uri = in.Explorer + "/tx/" + st.TxHash
		}
		fb := erc8004.Feedback{AgentID: agentID, Value: value, Tag1: Tag1, Tag2: tag2,
			Endpoint: h.Seller, FeedbackURI: uri, Hash: hash}
		d.Action, d.Value, d.Tag2 = "would-post", &value, tag2
		d.FeedbackURI, d.FeedbackHash, d.Evidence = uri, "0x"+hex.EncodeToString(hash[:]), &ev
		d.feedback = &fb
		out = append(out, d)
	}
	return out
}
