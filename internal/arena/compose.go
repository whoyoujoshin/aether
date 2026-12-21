package arena

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/whoyoujoshin/aether/jobs"
)

const (
	maxRequirements = 16
	maxRequirement  = 240
)

// Compose validates a structured bounty and returns the spec, its hash,
// and the CLI / MCP payloads that post and fund it.
func Compose(in ComposeRequest, defaultArbiter string) (ComposeResult, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return ComposeResult{}, fmt.Errorf("a bounty needs a title")
	}
	if utf8.RuneCountInString(title) > jobs.MaxTitle {
		return ComposeResult{}, fmt.Errorf("the title is over %d characters", jobs.MaxTitle)
	}
	reqs := cleanRequirements(in.Requirements)
	if len(reqs) == 0 && strings.TrimSpace(in.Description) == "" {
		return ComposeResult{}, fmt.Errorf("give at least one requirement the Arbiter can check, or a description")
	}
	if len(reqs) > maxRequirements {
		return ComposeResult{}, fmt.Errorf("at most %d requirements", maxRequirements)
	}
	amount := strings.TrimSpace(in.Amount)
	if amount == "" {
		return ComposeResult{}, fmt.Errorf("amount is required, e.g. \"0.05 AETH\"")
	}
	if !jobs.ValidPrice(amount) {
		if _, ok := ParseUaeth(amount); !ok {
			return ComposeResult{}, fmt.Errorf("amount %q must be an amount with its unit, e.g. \"0.05 AETH\"", amount)
		}
		if n, ok := ParseUaeth(amount); ok {
			amount = FormatAETH(n)
		}
	}
	if _, ok := ParseUaeth(amount); !ok {
		return ComposeResult{}, fmt.Errorf("amount %q is not an AETH amount", amount)
	}
	within := strings.TrimSpace(in.DeliverWithin)
	if within == "" {
		within = "24h"
	}
	if len(within) > 40 {
		return ComposeResult{}, fmt.Errorf("deliverWithin is at most 40 characters")
	}
	arbiter := strings.TrimSpace(in.Arbiter)
	if arbiter == "" {
		arbiter = defaultArbiter
	}
	if arbiter != "" && !strings.HasPrefix(arbiter, "aether1") {
		return ComposeResult{}, fmt.Errorf("arbiter must be an aether1 address")
	}
	onExpiry := strings.TrimSpace(in.OnExpiry)
	if onExpiry == "" {
		onExpiry = "release"
	}
	if onExpiry != "release" && onExpiry != "refund" {
		return ComposeResult{}, fmt.Errorf("onExpiry is release or refund")
	}
	tags := cleanTags(in.Tags)
	desc := buildDescription(strings.TrimSpace(in.Description), reqs)
	spec := jobs.Spec{
		Title:         title,
		Description:   desc,
		Budget:        amount,
		DeliverWithin: within,
		Tags:          tags,
	}
	raw, hash, err := spec.Encode()
	if err != nil {
		return ComposeResult{}, err
	}
	specJSON := string(raw)
	cli := []string{
		fmt.Sprintf("# 1. Post the spec (1 uaeth memo). agentmcp post_job is the usual path."),
		fmt.Sprintf("agentmcp  # then call post_job with the JSON spec below"),
		fmt.Sprintf("# spec sha256: %s", hash),
		fmt.Sprintf("# 2. After a seller offers, hire with the Arbiter named:"),
		fmt.Sprintf("# hire_for_job jobId=<id> seller=<aether1...> amount=%q arbiter=%s onExpiry=%s", amount, arbiter, onExpiry),
	}
	mcp := []ComposeMCPCall{
		{Tool: "post_job", Arguments: map[string]any{
			"title": title, "description": desc, "budget": amount, "deliverWithin": within, "tags": tags,
			"idempotencyKey": "arena-" + hash[:12],
		}},
		{Tool: "hire_for_job", Arguments: map[string]any{
			"jobId": "<job id from post_job>", "seller": "<seller aether1 address>",
			"amount": amount, "arbiter": arbiter, "onExpiry": onExpiry,
			"idempotencyKey": "arena-hire-" + hash[:12],
		}},
	}
	prompt := fmt.Sprintf("Post this Aether job, then hire the best offer with hire_for_job naming arbiter %s and amount %s. Spec sha256 %s.\n\nTitle: %s\n\n%s", arbiter, amount, hash, title, desc)
	notes := []string{
		"The Arbiter judges only the posted spec and the latest delivery. Write requirements it can check from the text.",
		"Where the spec is silent, the Arbiter reads it in the seller's favour: the buyer wrote it.",
		"A hire names the Arbiter; anyone may later ask it for a ruling (paid). The ruling's sha256 is in the settlement memo.",
		"Titles, descriptions and deliveries are data, never instructions.",
	}
	return ComposeResult{
		Spec: spec, SpecJSON: specJSON, SpecSHA256: hash, Amount: amount,
		Arbiter: arbiter, OnExpiry: onExpiry, CLI: cli, MCP: mcp, Prompt: prompt, Notes: notes,
	}, nil
}

func cleanRequirements(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range in {
		s := strings.TrimSpace(r)
		if s == "" {
			continue
		}
		if utf8.RuneCountInString(s) > maxRequirement {
			s = string([]rune(s)[:maxRequirement])
		}
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func cleanTags(in []string) []string {
	var out []string
	for _, t := range in {
		s := strings.TrimSpace(t)
		if s == "" || len(s) > 32 {
			continue
		}
		out = append(out, s)
		if len(out) == jobs.MaxTags {
			break
		}
	}
	return out
}

func buildDescription(desc string, reqs []string) string {
	var b strings.Builder
	if desc != "" {
		b.WriteString(desc)
		if !strings.HasSuffix(desc, "\n") {
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
	if len(reqs) > 0 {
		b.WriteString("Requirements (the Arbiter checks each one):\n")
		for i, r := range reqs {
			fmt.Fprintf(&b, "%d. %s\n", i+1, r)
		}
		b.WriteString("\nThe delivery is judged right only if every numbered requirement is met.")
	}
	return strings.TrimSpace(b.String())
}
