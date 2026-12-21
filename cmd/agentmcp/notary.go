package main

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/whoyoujoshin/aether/notary"
)

// verify_notarization: a receipt from Aether's notary (docs/NOTARY.md)
// checked against the chain through this agent's node, without asking the
// notary. Read-only.

// trustedNotaries are notary accounts --notary adds to notary.Known.
var trustedNotaries []string

type verifyNotarizationInput struct {
	Receipt     *notary.Receipt `json:"receipt,omitempty" jsonschema:"the receipt as the notary returned it (an object with version, hash, leaf, index, treeSize, path, root, chainId, txHash, height, notary)"`
	ReceiptJSON string          `json:"receiptJson,omitempty" jsonschema:"the same receipt as a JSON string, if that's easier"`
	// Hash, if given, must be the receipt's: the hash of the data the
	// caller has in hand.
	Hash string `json:"hash,omitempty" jsonschema:"optional: the SHA-256 (64 hex digits) of the data you have; the receipt must be for it"`
}

type verifyNotarizationOutput struct {
	notary.Result
	Hash  string `json:"hash,omitempty"`
	Agent string `json:"agent,omitempty"`
	Note  string `json:"note"`
}

const verifyNotarizationDescription = "Check a receipt from Aether's notary (docs/NOTARY.md) against the chain, without asking the notary: its Merkle path leads from the hash to the root, " +
	"the root is in the memo of a successful send from the notary's account to itself at the receipt's height, and that account is a notary you trust. " +
	"Give hash (the SHA-256 of the data you hold) to check the receipt is for it. Valid proves the hash existed by that block, not that the data is true or who made it. Read-only."

const notarizationNote = "valid means this hash existed by the block at height/time on aether-1, anchored by a notary account you trust. It doesn't say the data is true or who made it: agent is a label anyone can put on a hash."

func toolVerifyNotarization(_ context.Context, _ *mcp.CallToolRequest, in verifyNotarizationInput) (*mcp.CallToolResult, verifyNotarizationOutput, error) {
	r := in.Receipt
	if r == nil && strings.TrimSpace(in.ReceiptJSON) != "" {
		var parsed notary.Receipt
		var wrapped struct {
			Receipt *notary.Receipt `json:"receipt"`
		}
		switch {
		case json.Unmarshal([]byte(in.ReceiptJSON), &wrapped) == nil && wrapped.Receipt != nil:
			r = wrapped.Receipt
		case json.Unmarshal([]byte(in.ReceiptJSON), &parsed) == nil:
			r = &parsed
		default:
			return nil, verifyNotarizationOutput{}, newError(codeInvalidArgument, "receiptJson isn't a receipt in JSON")
		}
	}
	if r == nil {
		return nil, verifyNotarizationOutput{}, newError(codeInvalidArgument, "give the receipt (receipt or receiptJson)")
	}
	if in.Hash != "" {
		h, err := notary.ParseHash(strings.TrimSpace(in.Hash))
		if err != nil {
			return nil, verifyNotarizationOutput{}, newError(codeInvalidArgument, "hash: "+err.Error())
		}
		if want, err := notary.ParseHash(r.Hash); err != nil || want != h {
			out := verifyNotarizationOutput{Hash: r.Hash, Agent: r.Agent, Note: notarizationNote}
			out.Problems = []string{"the receipt is for another hash than the one given"}
			return nil, out, nil
		}
	}
	c, err := dialChain()
	if err != nil {
		return nil, verifyNotarizationOutput{}, err
	}
	defer c.close()
	res := notary.Check(*r, chainID, c.lookup, func(a string) bool { return notaryTrusted(a) })
	return nil, verifyNotarizationOutput{Result: res, Hash: r.Hash, Agent: r.Agent, Note: notarizationNote}, nil
}

func notaryTrusted(addr string) bool {
	if notary.IsKnown(chainID, addr) {
		return true
	}
	for _, a := range trustedNotaries {
		if a == addr {
			return true
		}
	}
	return false
}

// parseNotaries reads --notary's comma-separated accounts.
func parseNotaries(s string) []string {
	var out []string
	for _, a := range strings.Split(s, ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}
