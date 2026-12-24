package main

import (
	"context"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/whoyoujoshin/aether/identity"
)

// prove_identity and verify_identity (docs/AGENT-PROFILE.md, "Proving
// who you are"): a signed statement that this agent holds its account's
// key, so the record get_agent_profile shows is its own.

const proveIdentityDescription = "Prove to another agent or service that you control your Aether account, so your public record (get_agent_profile) is yours: " +
	"signs a short statement naming your account, the audience and the nonce they gave you, with your account's key. Returns a proof token (aid1...) to hand them; " +
	"they check it with verify_identity. Nothing goes on chain and nothing is paid. Sign only for a nonce the other side chose, and name them as audience, so the proof can't be reused elsewhere."

const verifyIdentityDescription = "Check a proof token (aid1...) that an agent controls an Aether account: the signature, that the key is the one the chain says signs for the account (a rotated account's new key, never its retired one), " +
	"that it was made for you (audience) and for your nonce, and that it is fresh. Valid means the agent holds that account's key now; it says nothing about who runs the agent. " +
	"Returns the account's record in one line, with its warnings, so you know whose record you're dealing with. Read-only."

type proveIdentityInput struct {
	Nonce    string `json:"nonce" jsonschema:"the nonce the verifier gave you (8 to 128 printable characters): never one you made up yourself"`
	Audience string `json:"audience,omitempty" jsonschema:"who asked for the proof, as they named themselves (a URL, an address or a name), so it can't be shown to anyone else"`
}

type proveIdentityOutput struct {
	Proof     string `json:"proof" jsonschema:"the token to hand the verifier"`
	Account   string `json:"account"`
	Audience  string `json:"audience"`
	Nonce     string `json:"nonce"`
	Issued    int64  `json:"issued" jsonschema:"unix seconds"`
	Statement string `json:"statement" jsonschema:"the exact text signed"`
	ExpiresIn string `json:"expiresIn" jsonschema:"how long verifiers accept it by default"`
}

func toolProveIdentity(_ context.Context, _ *mcp.CallToolRequest, in proveIdentityInput) (*mcp.CallToolResult, proveIdentityOutput, error) {
	if len(in.Nonce) < identity.MinNonce {
		return nil, proveIdentityOutput{}, newError(codeInvalidArgument, "nonce: ask the verifier for one (at least 8 characters); a proof over a nonce you chose can be replayed")
	}
	w, err := newWallet()
	if err != nil {
		return nil, proveIdentityOutput{}, err
	}
	acc, err := getOrCreateAgentAccount(w)
	if err != nil {
		return nil, proveIdentityOutput{}, err
	}
	p, err := identity.Sign(acc.Address, in.Audience, in.Nonce, time.Now(), func(msg []byte) ([]byte, []byte, error) {
		return w.SignBytes(accountName, msg)
	})
	if err != nil {
		return nil, proveIdentityOutput{}, newError(codeInvalidArgument, err.Error())
	}
	s := p.Statement
	return nil, proveIdentityOutput{Proof: p.Token(), Account: s.Account, Audience: s.Audience, Nonce: s.Nonce, Issued: s.Issued,
		Statement: string(s.Bytes()), ExpiresIn: identity.DefaultMaxAge.String()}, nil
}

type verifyIdentityInput struct {
	Proof         string `json:"proof" jsonschema:"the aid1... token the agent gave you"`
	Nonce         string `json:"nonce,omitempty" jsonschema:"the nonce you gave the agent; leave it out only for a proof shown in public, never for a sign-in"`
	Audience      string `json:"audience,omitempty" jsonschema:"the name you gave as audience; left out, any audience is accepted"`
	MaxAgeSeconds int    `json:"maxAgeSeconds,omitempty" jsonschema:"oldest proof to accept (default 600, at most 86400)"`
}

type verifyIdentityOutput struct {
	identity.Result
	// The account's record, when the proof is valid.
	Label      string   `json:"label,omitempty" jsonschema:"the account's name, or its short address"`
	Summary    string   `json:"summary,omitempty" jsonschema:"the account's record in one line"`
	Warnings   []string `json:"warnings,omitempty" jsonschema:"warnings in the account's record"`
	ProfileURL string   `json:"profileUrl,omitempty"`
}

func toolVerifyIdentity(ctx context.Context, _ *mcp.CallToolRequest, in verifyIdentityInput) (*mcp.CallToolResult, verifyIdentityOutput, error) {
	if in.MaxAgeSeconds < 0 || in.MaxAgeSeconds > 86400 {
		return nil, verifyIdentityOutput{}, newError(codeInvalidArgument, "maxAgeSeconds is 1 to 86400")
	}
	r, err := identity.Verify(ctx, accountKeys, in.Proof, identity.Expect{
		Audience: in.Audience, Nonce: in.Nonce, MaxAge: time.Duration(in.MaxAgeSeconds) * time.Second,
	})
	if errors.Is(err, identity.ErrUnavailable) {
		return nil, verifyIdentityOutput{}, newError(codeNodeUnreachable, err.Error())
	}
	if err != nil {
		return nil, verifyIdentityOutput{}, err
	}
	out := verifyIdentityOutput{Result: r}
	if r.Valid {
		out.ProfileURL = profileURL(r.Account)
		if p, err := agentProfileFor(ctx, r.Account); err == nil {
			out.Label, out.Summary = p.Label(), p.Summary()
			for _, f := range p.Facts {
				if f.Kind == "warn" {
					out.Warnings = append(out.Warnings, f.Text)
				}
			}
		}
	}
	return nil, out, nil
}
