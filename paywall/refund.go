package paywall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/whoyoujoshin/aether/wallet"
)

// FailedPaidCallStatus is the lowest HTTP status a verified receipt
// treats as evidence of a paid call that failed: a server error. Client
// errors (4xx) are a served answer, not a failed call.
const FailedPaidCallStatus = 500

// ReceiptReport is what anyone can learn from a receipt with no private
// key: whether it verifies, the payment it names, the response status,
// and whether that status is evidence of a paid call that failed.
type ReceiptReport struct {
	Valid          bool     `json:"valid"`
	Problem        string   `json:"problem,omitempty"`
	ReceiptID      string   `json:"receiptId,omitempty"`
	Network        string   `json:"network,omitempty"`
	PayTo          string   `json:"payTo,omitempty"`
	Payer          string   `json:"payer,omitempty"`
	Scheme         string   `json:"scheme,omitempty"`
	Payment        string   `json:"payment,omitempty"`
	Amount         string   `json:"amount,omitempty"`
	Method         string   `json:"method,omitempty"`
	Host           string   `json:"host,omitempty"`
	Path           string   `json:"path,omitempty"`
	Status         int      `json:"status,omitempty"`
	At             int64    `json:"at,omitempty"`
	FailedPaidCall bool     `json:"failedPaidCall"`
	Failure        string   `json:"failure,omitempty"`
	Notes          []string `json:"notes,omitempty"`
}

// ParseReceipt reads a receipt as JSON, as the X-PAYMENT-RECEIPT header
// (base64 JSON), or as either of those with surrounding whitespace.
func ParseReceipt(raw []byte) (*Receipt, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, fmt.Errorf("receipt: empty")
	}
	if raw[0] == '{' {
		var r Receipt
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("receipt: %w", err)
		}
		return &r, nil
	}
	r, err := DecodeReceipt(string(raw))
	if err != nil {
		return nil, fmt.Errorf("receipt: %w", err)
	}
	return r, nil
}

// ReceiptID is a stable name for a signed receipt: the hex SHA-256 of
// the bytes the signer signed, then the signature. A refund send can
// put the first 16 hex digits in its memo as refund:<id>.
func ReceiptID(r Receipt) string {
	h := sha256.New()
	h.Write(ReceiptSigningMessage(r))
	h.Write([]byte(r.Signature))
	return hex.EncodeToString(h.Sum(nil))
}

// RefundMemo is the memo a seller puts on a refund send for this receipt.
func RefundMemo(r Receipt) string {
	id := ReceiptID(r)
	if len(id) > 16 {
		id = id[:16]
	}
	return "refund:" + id
}

// AssessReceipt verifies r (Receipt.VerifyWith) and reports the payment,
// the status, and whether the receipt is evidence of a paid call that
// failed. keys nil checks that the signing key hashes to the payee, as
// Verify does; pass a node lookup to apply the chain's stored-key rule.
//
// A verified receipt with status >= 500 is evidence the seller served a
// server error for that payment. It is not evidence that the payment
// was kept unused: aether-memo and exact let the same payment be
// presented again after a 5xx, and prepaid and pull reverse the charge.
// Receipts are issued only for a paid response, so they cannot prove a
// memo payment kept after its invoice expired.
func AssessReceipt(ctx context.Context, keys wallet.AccountKeys, r *Receipt) ReceiptReport {
	if r == nil {
		return ReceiptReport{Problem: "receipt: missing"}
	}
	out := ReceiptReport{
		Network: r.Network, PayTo: r.PayTo, Payer: r.Payer, Scheme: r.Scheme,
		Payment: r.Payment, Amount: r.Amount, Method: r.Method, Host: r.Host,
		Path: r.Path, Status: r.Status, At: r.At,
	}
	if err := r.VerifyWith(ctx, keys); err != nil {
		out.Problem = err.Error()
		return out
	}
	out.Valid = true
	out.ReceiptID = ReceiptID(*r)
	out.Notes = append(out.Notes, "a receipt proves what the seller signed about one paid response; it does not by itself prove the payment is still unused")
	if keys == nil {
		out.Notes = append(out.Notes, "checked that the signing key hashes to the payee; pass a node to apply a rotated account's stored key")
	}
	switch {
	case r.Status >= FailedPaidCallStatus:
		out.FailedPaidCall = true
		out.Failure = "server_error"
		out.Notes = append(out.Notes, failedCallNote(r.Scheme))
	case r.Status >= 400:
		out.Notes = append(out.Notes, "status is a client error: the seller served an answer, so this is not a failed paid call")
	default:
		out.Notes = append(out.Notes, "status is a successful paid response")
	}
	return out
}

func failedCallNote(scheme string) string {
	switch scheme {
	case SchemePrepaid, SchemePull:
		return "aether-prepaid and aether-pull reverse the charge when the response is a 5xx; check the ledger before sending a refund"
	case Scheme, "exact":
		return "aether-memo and exact release the payment after a 5xx so the buyer can retry; this receipt is evidence the first attempt failed, not that a retry never succeeded"
	default:
		return "status >= 500 is a server error on a paid response"
	}
}

// AssessReceiptBytes parses raw and assesses it.
func AssessReceiptBytes(ctx context.Context, keys wallet.AccountKeys, raw []byte) ReceiptReport {
	r, err := ParseReceipt(raw)
	if err != nil {
		return ReceiptReport{Problem: err.Error()}
	}
	return AssessReceipt(ctx, keys, r)
}

// FormatReceiptReport is a short human reading of a report.
func FormatReceiptReport(rep ReceiptReport) string {
	var b strings.Builder
	if !rep.Valid {
		fmt.Fprintf(&b, "valid: no\nproblem: %s\n", rep.Problem)
		if rep.PayTo != "" {
			fmt.Fprintf(&b, "payTo: %s\npayer: %s\npayment: %s\namount: %s\nstatus: %d\n",
				rep.PayTo, rep.Payer, rep.Payment, rep.Amount, rep.Status)
		}
		return b.String()
	}
	fmt.Fprintf(&b, "valid: yes\nreceiptId: %s\nnetwork: %s\npayTo: %s\npayer: %s\nscheme: %s\npayment: %s\namount: %s\nmethod: %s\nhost: %s\npath: %s\nstatus: %d\nat: %d\nfailedPaidCall: %v\n",
		rep.ReceiptID, rep.Network, rep.PayTo, rep.Payer, rep.Scheme, rep.Payment, rep.Amount,
		rep.Method, rep.Host, rep.Path, rep.Status, rep.At, rep.FailedPaidCall)
	if rep.Failure != "" {
		fmt.Fprintf(&b, "failure: %s\n", rep.Failure)
	}
	fmt.Fprintf(&b, "refundMemo: %s\n", "refund:"+rep.ReceiptID[:16])
	for _, n := range rep.Notes {
		fmt.Fprintf(&b, "note: %s\n", n)
	}
	return b.String()
}
