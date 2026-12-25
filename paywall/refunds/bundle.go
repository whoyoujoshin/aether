package refunds

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// BundleKind is the dispute packet's type tag.
const BundleKind = "aether-x402-dispute/v1"

// Bundle is a deterministic evidence packet for a failed paid call:
// the receipt, the assessment anyone can repeat, and optionally the
// seller's refund refusal. BundleID is the hex SHA-256 of the
// canonical JSON of every other field.
type Bundle struct {
	Kind         string                `json:"kind"`
	Receipt      paywall.Receipt       `json:"receipt"`
	Report       paywall.ReceiptReport `json:"report"`
	RefundDenial *Result               `json:"refundDenial,omitempty"`
	BundleID     string                `json:"bundleId"`
}

type bundleBody struct {
	Kind         string                `json:"kind"`
	Receipt      paywall.Receipt       `json:"receipt"`
	Report       paywall.ReceiptReport `json:"report"`
	RefundDenial *Result               `json:"refundDenial,omitempty"`
}

// MakeBundle verifies the receipt, requires a failed paid call, and
// returns a packet whose BundleID anyone can recompute.
func MakeBundle(ctx context.Context, keys wallet.AccountKeys, receiptRaw, denialRaw []byte) (*Bundle, error) {
	r, err := paywall.ParseReceipt(receiptRaw)
	if err != nil {
		return nil, err
	}
	rep := paywall.AssessReceipt(ctx, keys, r)
	if !rep.Valid {
		return nil, fmt.Errorf("receipt: %s", rep.Problem)
	}
	if !rep.FailedPaidCall {
		return nil, fmt.Errorf("receipt is not a failed paid call (status %d)", r.Status)
	}
	b := &Bundle{Kind: BundleKind, Receipt: *r, Report: rep}
	if len(trimSpace(denialRaw)) > 0 {
		var denial Result
		if err := json.Unmarshal(denialRaw, &denial); err != nil {
			return nil, fmt.Errorf("refund denial: %w", err)
		}
		b.RefundDenial = &denial
	}
	id, err := bundleDigest(b)
	if err != nil {
		return nil, err
	}
	b.BundleID = id
	return b, nil
}

// VerifyBundle checks the receipt, the failed-call finding, and that
// BundleID matches the packet's contents.
func VerifyBundle(ctx context.Context, keys wallet.AccountKeys, raw []byte) (*Bundle, error) {
	var b Bundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("bundle: %w", err)
	}
	if b.Kind != BundleKind {
		return nil, fmt.Errorf("bundle: kind %q, want %s", b.Kind, BundleKind)
	}
	rep := paywall.AssessReceipt(ctx, keys, &b.Receipt)
	if !rep.Valid {
		return nil, fmt.Errorf("bundle: receipt: %s", rep.Problem)
	}
	if !rep.FailedPaidCall {
		return nil, fmt.Errorf("bundle: receipt is not a failed paid call")
	}
	if b.Report.ReceiptID != "" && b.Report.ReceiptID != rep.ReceiptID {
		return nil, fmt.Errorf("bundle: report receiptId does not match the receipt")
	}
	id, err := bundleDigest(&b)
	if err != nil {
		return nil, err
	}
	if b.BundleID != id {
		return nil, fmt.Errorf("bundle: bundleId does not match the packet")
	}
	b.Report = rep
	return &b, nil
}

func bundleDigest(b *Bundle) (string, error) {
	body := bundleBody{Kind: b.Kind, Receipt: b.Receipt, Report: b.Report, RefundDenial: b.RefundDenial}
	bz, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(bz)
	return hex.EncodeToString(sum[:]), nil
}
