package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/whoyoujoshin/aether/identity"
)

// identityVerifyResponse is /api/agent/verify's answer: the proof's check
// and, when it's valid, the account's record in one line.
type identityVerifyResponse struct {
	identity.Result
	Label    string   `json:"label,omitempty"`
	Summary  string   `json:"summary,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Profile  string   `json:"profile,omitempty"` // the record's page on this explorer
}

// handleAgentVerify checks an identity proof (identity.Verify) posted as
// {"proof", "nonce", "audience", "maxAgeSeconds"}.
func handleAgentVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("POST a proof to verify"))
		return
	}
	if !verifyLimit.allow(callerIP(r)) {
		w.Header().Set("Retry-After", "20")
		writeError(w, http.StatusTooManyRequests, fmt.Errorf("too many verification requests from this address"))
		return
	}
	var req struct {
		Proof         string `json:"proof"`
		Nonce         string `json:"nonce"`
		Audience      string `json:"audience"`
		MaxAgeSeconds int    `json:"maxAgeSeconds"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil || req.Proof == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf(`POST {"proof": "aid1...", "nonce": "<the nonce you gave>"}`))
		return
	}
	if req.MaxAgeSeconds < 0 || req.MaxAgeSeconds > 86400 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("maxAgeSeconds is 1 to 86400"))
		return
	}
	client, err := newWalletClient()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	defer client.Close()
	res, err := identity.Verify(r.Context(), client, req.Proof, identity.Expect{
		Audience: req.Audience, Nonce: req.Nonce, MaxAge: time.Duration(req.MaxAgeSeconds) * time.Second,
	})
	if errors.Is(err, identity.ErrUnavailable) {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	out := identityVerifyResponse{Result: res}
	if res.Valid {
		out.Profile = "/agent/" + res.Account
		if p, err := agentProfile(r.Context(), res.Account); err == nil {
			out.Label, out.Summary = p.Label(), p.Summary()
			for _, f := range p.Facts {
				if f.Kind == "warn" {
					out.Warnings = append(out.Warnings, f.Text)
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}
