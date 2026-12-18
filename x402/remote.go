package x402

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Facilitators for the EVM exact scheme. Aether's paywalls settle Base
// USDC through one, never themselves: it submits the payer's signed
// authorization and pays the gas.
const (
	// CDPFacilitatorURL is Coinbase's facilitator (Base mainnet; needs a
	// Coinbase Developer Platform API key, CDPKey). Payments it settles
	// are what Coinbase's Bazaar indexes.
	CDPFacilitatorURL = "https://api.cdp.coinbase.com/platform/v2/x402"
	// PublicTestFacilitatorURL is the x402 project's free facilitator,
	// for Base Sepolia.
	PublicTestFacilitatorURL = "https://x402.org/facilitator"
)

// SettlementPending is the spec's non-terminal settle error: the
// transaction was broadcast but its confirmation couldn't be established.
const SettlementPending = "settlement_pending"

// RemoteFacilitator calls a facilitator's POST /verify and /settle.
type RemoteFacilitator struct {
	URL  string // base URL, without /verify
	HTTP *http.Client
	// Authorize, if set, adds credentials to each request (CDPKey.Authorize).
	Authorize func(*http.Request) error
}

const maxFacilitatorResponse = 1 << 20

func (f *RemoteFacilitator) post(ctx context.Context, path string, p PaymentPayload, req PaymentRequirements, out any) error {
	body, err := json.Marshal(VerifyRequest{X402Version: Version, PaymentPayload: p, PaymentRequirements: req})
	if err != nil {
		return err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(f.URL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Accept", "application/json")
	if f.Authorize != nil {
		if err := f.Authorize(hr); err != nil {
			return fmt.Errorf("authorizing: %w", err)
		}
	}
	client := f.HTTP
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	resp, err := client.Do(hr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	bz, err := io.ReadAll(io.LimitReader(resp.Body, maxFacilitatorResponse))
	if err != nil {
		return err
	}
	// A refusal comes back as the response type with a reason, whatever
	// the status; anything else that won't parse is an error.
	if err := json.Unmarshal(bz, out); err != nil {
		return fmt.Errorf("%s answered %d: %s", path, resp.StatusCode, excerpt(bz))
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%s answered %d: %s", path, resp.StatusCode, excerpt(bz))
	}
	return nil
}

func excerpt(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// Verify asks the facilitator whether p pays req.
func (f *RemoteFacilitator) Verify(ctx context.Context, p PaymentPayload, req PaymentRequirements) (VerifyResponse, error) {
	var out VerifyResponse
	if err := f.post(ctx, "/verify", p, req, &out); err != nil {
		return VerifyResponse{}, err
	}
	if !out.IsValid && out.InvalidReason == "" {
		out.InvalidReason = ReasonUnexpectedVerify
	}
	return out, nil
}

// Settle has the facilitator settle p. An error means the answer was
// lost: the payment may or may not have settled.
func (f *RemoteFacilitator) Settle(ctx context.Context, p PaymentPayload, req PaymentRequirements) (SettleResponse, error) {
	var out SettleResponse
	if err := f.post(ctx, "/settle", p, req, &out); err != nil {
		return SettleResponse{}, err
	}
	if !out.Success && out.ErrorReason == "" {
		out.ErrorReason = ReasonUnexpectedSettle
	}
	return out, nil
}
