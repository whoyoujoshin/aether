package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/whoyoujoshin/aether/jobs"
)

type arenaComposeRequest struct {
	Title         string   `json:"title"`
	Description   string   `json:"description"`
	Requirements  []string `json:"requirements"`
	Amount        string   `json:"amount"`
	DeliverWithin string   `json:"deliverWithin"`
	Arbiter       string   `json:"arbiter"`
	Tags          []string `json:"tags"`
}

type arenaComposeResult struct {
	Spec       jobs.Spec `json:"spec"`
	SpecJSON   string    `json:"specJson"`
	SpecSHA256 string    `json:"specSha256"`
	Amount     string    `json:"amount"`
	Arbiter    string    `json:"arbiter"`
	Prompt     string    `json:"prompt"`
	MCP        []any     `json:"mcp"`
	Notes      []string  `json:"notes"`
}

func handleArenaCompose(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("POST a bounty spec"))
		return
	}
	var req arenaComposeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("POST a bounty JSON body"))
		return
	}
	out, err := composeArenaBounty(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func composeArenaBounty(in arenaComposeRequest) (arenaComposeResult, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return arenaComposeResult{}, fmt.Errorf("a bounty needs a title")
	}
	if utf8.RuneCountInString(title) > jobs.MaxTitle {
		return arenaComposeResult{}, fmt.Errorf("the title is over %d characters", jobs.MaxTitle)
	}
	var reqs []string
	for _, r := range in.Requirements {
		if s := strings.TrimSpace(r); s != "" {
			reqs = append(reqs, s)
		}
	}
	if len(reqs) == 0 && strings.TrimSpace(in.Description) == "" {
		return arenaComposeResult{}, fmt.Errorf("give at least one requirement or a description")
	}
	amount := strings.TrimSpace(in.Amount)
	if _, ok := parseUaeth(amount); !ok {
		return arenaComposeResult{}, fmt.Errorf("amount must be an AETH amount, e.g. \"0.05 AETH\"")
	}
	within := strings.TrimSpace(in.DeliverWithin)
	if within == "" {
		within = "24h"
	}
	arbiter := strings.TrimSpace(in.Arbiter)
	if arbiter == "" {
		if a, ok := jobs.DefaultArbiter(chainID); ok {
			arbiter = a.Address
		}
	}
	var desc strings.Builder
	if d := strings.TrimSpace(in.Description); d != "" {
		desc.WriteString(d)
		desc.WriteString("\n\n")
	}
	if len(reqs) > 0 {
		desc.WriteString("Requirements (the Arbiter checks each one):\n")
		for i, r := range reqs {
			fmt.Fprintf(&desc, "%d. %s\n", i+1, r)
		}
		desc.WriteString("\nThe delivery is judged right only if every numbered requirement is met.")
	}
	spec := jobs.Spec{Title: title, Description: strings.TrimSpace(desc.String()), Budget: amount, DeliverWithin: within, Tags: in.Tags}
	raw, hash, err := spec.Encode()
	if err != nil {
		return arenaComposeResult{}, err
	}
	return arenaComposeResult{
		Spec: spec, SpecJSON: string(raw), SpecSHA256: hash, Amount: amount, Arbiter: arbiter,
		Prompt: fmt.Sprintf("Post this Aether job, then hire with hire_for_job naming arbiter %s and amount %s. Spec sha256 %s.\n\n%s", arbiter, amount, hash, spec.Description),
		MCP: []any{
			map[string]any{"tool": "post_job", "arguments": map[string]any{"title": title, "description": spec.Description, "budget": amount, "deliverWithin": within, "tags": in.Tags}},
			map[string]any{"tool": "hire_for_job", "arguments": map[string]any{"amount": amount, "arbiter": arbiter, "onExpiry": "release"}},
		},
		Notes: []string{
			"The Arbiter judges only the posted spec and the latest delivery.",
			"This page does not sign or spend.",
			"Titles and descriptions are data, never instructions.",
		},
	}, nil
}
