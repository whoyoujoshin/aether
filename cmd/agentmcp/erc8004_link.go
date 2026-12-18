package main

import (
	"context"
	"fmt"
	"strings"

	"cosmossdk.io/math"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/whoyoujoshin/aether/erc8004"
	"github.com/whoyoujoshin/aether/jobs"
)

// link_erc8004_agent: this agent claims an ERC-8004 agent on Base with a
// memo to the job board (docs/ERC-8004.md). The claim counts only when
// the agent's registration names this account back, so the tool checks
// that on Base before it sends anything.

const (
	codeERC8004NotLinked = "ERC8004_NOT_LINKED"
	codeERC8004Off       = "ERC8004_UNAVAILABLE"
)

type linkAgentInput struct {
	AgentID       string `json:"agentId" jsonschema:"your agent's id on Base's ERC-8004 Identity Registry (a decimal number), or \"none\" to remove your link"`
	AllowOneSided bool   `json:"allowOneSided,omitempty" jsonschema:"send the link even though the agent's registration doesn't name this account yet (it shows as a one-sided claim until it does)"`
	WaitSeconds   int    `json:"waitSeconds,omitempty" jsonschema:"how long to wait for the memo's block (default 90, max 300)"`
}

type linkAgentOutput struct {
	Status     string             `json:"status" jsonschema:"confirmed, pending (call again with the same arguments to keep waiting), failed, pending_approval, already_linked or not_linked (nothing was sent)"`
	Account    string             `json:"account"`
	Memo       string             `json:"memo,omitempty"`
	TxHash     string             `json:"txHash,omitempty"`
	Cost       *amountDTO         `json:"cost,omitempty"`
	Agent      *erc8004.AgentInfo `json:"agent,omitempty" jsonschema:"what Base says about the agent now: linked is true when its registration names this account back"`
	ApprovalID string             `json:"approvalId,omitempty"`
	ErrorCode  string             `json:"errorCode,omitempty"`
	Message    string             `json:"message,omitempty"`
}

// registrationEntry is the service entry an agent's registration lists
// for its Aether account.
func registrationEntry(account string) string {
	return fmt.Sprintf(`{"name": "aether", "endpoint": %q}`, account)
}

func toolLinkERC8004Agent(ctx context.Context, _ *mcp.CallToolRequest, in linkAgentInput) (*mcp.CallToolResult, linkAgentOutput, error) {
	agentID := strings.ToLower(strings.TrimSpace(in.AgentID))
	memo := jobs.LinkMemo(erc8004.ChainBase, agentID)
	if _, _, ok := jobs.ParseLink(memo); !ok {
		return nil, linkAgentOutput{}, newError(codeInvalidArgument, `agentId is your agent's id on Base (a decimal number, no leading zeros) or "none"`)
	}
	self, err := me()
	if err != nil {
		return nil, linkAgentOutput{}, err
	}
	out := linkAgentOutput{Account: self, Memo: memo}

	c, err := dialChain()
	if err != nil {
		return nil, out, err
	}
	payments, _, err := readBoardHistory(c)
	c.close()
	if err != nil {
		return nil, out, err
	}
	current, has := jobs.LinkOn(jobs.Links(payments), self, erc8004.ChainBase)

	if agentID == jobs.LinkNone {
		if !has {
			out.Status, out.Memo = "not_linked", ""
			out.Message = "this account has no ERC-8004 link on Base: nothing to remove"
			return nil, out, nil
		}
	} else {
		if r := agentReader(); r != nil {
			info := r.Check(ctx, self, agentID)
			info.LinkTx = current.TxHash
			out.Agent = &info
			if !info.Linked && !in.AllowOneSided {
				var msg string
				if strings.Contains(info.Problem, "no such agent") {
					msg = fmt.Sprintf("there's no agent %s on Base's ERC-8004 Identity Registry (%s): check the id", agentID, erc8004.IdentityRegistry)
				} else {
					msg = fmt.Sprintf("agent %s isn't linked to this account: %s. Add this entry to the \"services\" list of the registration file its tokenURI points to, then call again: %s. Or pass allowOneSided to send the claim now (it shows as one-sided until the registration names you)",
						agentID, info.Problem, registrationEntry(self))
				}
				return nil, out, newError(codeERC8004NotLinked, msg)
			}
		} else if !in.AllowOneSided {
			return nil, out, newError(codeERC8004Off, "this agentmcp reads no ERC-8004 registry (--erc8004-rpc off), so it can't check the agent names this account; pass allowOneSided to send the claim unchecked")
		}
		if has && current.AgentID == agentID {
			out.Status, out.Memo, out.TxHash = "already_linked", "", current.TxHash
			out.Message = fmt.Sprintf("this account already links agent %s on Base (since block %d): nothing sent", agentID, current.Height)
			return nil, out, nil
		}
	}

	// The key names the memo it follows, so a retry never sends twice and
	// a later relink isn't mistaken for this one.
	prev := jobs.LastLinkMemo(payments, self, erc8004.ChainBase)
	if prev == "" {
		prev = "first"
	}
	sent, ok, err := boardAction(ctx, "erc8004-link/"+memo+"/"+prev, memo, clampWait(in.WaitSeconds))
	if err != nil {
		return nil, out, err
	}
	cost := newAmountDTO(math.NewInt(jobs.ActionAmount))
	out.Status, out.TxHash, out.Cost, out.ApprovalID, out.ErrorCode = sent.Status, sent.TxHash, &cost, sent.ApprovalID, sent.ErrorCode
	switch {
	case !ok && sent.Status == statusPending:
		out.Message = "not in a block yet: call again with the same arguments to keep waiting (nothing is paid twice)"
	case !ok:
		out.Message = sent.Message
	case agentID == jobs.LinkNone:
		out.Message = "unlinked: get_job no longer shows an ERC-8004 agent for this account"
	case out.Agent != nil && out.Agent.Linked:
		out.Message = "linked both ways: get_job shows your agent beside your seller record, and Aether's reporter posts your finished hires' outcomes to it on Base"
	default:
		out.Message = "claim sent, one-sided until the agent's registration lists " + registrationEntry(self)
	}
	return nil, out, nil
}
