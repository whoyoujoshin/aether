package x402gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// SandboxPayload is the dry-run payment body. Tests and the dashboard
// send it as a standard PAYMENT-SIGNATURE; the sandbox settlers accept
// it once and refuse a replay. Production settlers never look at it.
type SandboxPayload struct {
	Sandbox bool   `json:"sandbox"`
	ID      string `json:"id"`
	Payer   string `json:"payer"`
	Rail    string `json:"rail"`
}

// SandboxHeader builds a PAYMENT-SIGNATURE for dry-run mode.
func SandboxHeader(id, payer, rail string, accepted x402.PaymentRequirements) (string, error) {
	payload, err := json.Marshal(SandboxPayload{Sandbox: true, ID: id, Payer: payer, Rail: rail})
	if err != nil {
		return "", err
	}
	return paywall.EncodeHeader(x402.PaymentPayload{
		X402Version: x402.Version,
		Accepted:    accepted,
		Payload:     payload,
	})
}

type sandboxSettler struct{}

func (sandboxSettler) Settle(_ context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) x402.SettleResponse {
	var sp SandboxPayload
	if err := json.Unmarshal(p.Payload, &sp); err != nil || !sp.Sandbox || sp.ID == "" {
		return x402.SettleResponse{ErrorReason: x402.ReasonPayload, Network: req.Network}
	}
	payer := sp.Payer
	if payer == "" {
		payer = "sandbox"
	}
	return x402.SettleResponse{Success: true, Payer: payer, Transaction: "sandbox-" + sp.ID, Network: req.Network, Amount: req.Amount}
}

type sandboxEVM struct{}

func (sandboxEVM) Verify(_ context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) (x402.VerifyResponse, error) {
	var sp SandboxPayload
	if err := json.Unmarshal(p.Payload, &sp); err != nil || !sp.Sandbox || sp.ID == "" {
		return x402.VerifyResponse{InvalidReason: x402.ReasonPayload}, nil
	}
	payer := sp.Payer
	if payer == "" {
		payer = "0x0000000000000000000000000000000000000001"
	}
	return x402.VerifyResponse{IsValid: true, Payer: payer}, nil
}

func (sandboxEVM) Settle(_ context.Context, p x402.PaymentPayload, req x402.PaymentRequirements) (x402.SettleResponse, error) {
	var sp SandboxPayload
	if err := json.Unmarshal(p.Payload, &sp); err != nil || !sp.Sandbox || sp.ID == "" {
		return x402.SettleResponse{ErrorReason: x402.ReasonPayload, Network: req.Network}, nil
	}
	payer := sp.Payer
	if payer == "" {
		payer = "0x0000000000000000000000000000000000000001"
	}
	tx := "0x" + strings.Repeat("ab", 32)
	if len(sp.ID) >= 8 {
		tx = "0x" + fmt.Sprintf("%064s", sp.ID)
		tx = strings.ReplaceAll(tx, " ", "0")
		if len(tx) > 66 {
			tx = tx[:66]
		}
	}
	return x402.SettleResponse{Success: true, Payer: payer, Transaction: tx, Network: req.Network, Amount: req.Amount}, nil
}

func sandboxLookup(string) (*wallet.TransactionDetail, error) {
	return nil, fmt.Errorf("%w", wallet.ErrTransactionNotFound)
}

func sandboxNow() time.Time { return time.Now() }
