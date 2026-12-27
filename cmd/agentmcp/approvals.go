package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/wallet"
)

// Owner approvals: a payment above --approval-threshold isn't signed or
// sent until the owner approves it. The owner decides with
// `agentmcp approve|reject <id>`, which signs the decision with the
// owner's own key (--approver): the agent's key can't approve anything,
// so an agent that can write files on this machine still can't approve
// its own payments.
//
// Decisions are separate files (one per request) under
// <state dir>/approvals, so the owner's command never writes the
// server's state file.

const (
	approvalTTL           = 24 * time.Hour
	approvalSigningDomain = "aether-agentmcp-approval/v1\n"
	decisionApprove       = "approve"
	decisionReject        = "reject"
	statusPendingApproval = "pending_approval"
)

var (
	approvalThreshold math.Int // nil: no approvals
	approver          string   // owner address that must sign decisions
)

// approvalRequest is a payment waiting for the owner.
type approvalRequest struct {
	ID        string    `json:"id"`
	From      string    `json:"from"` // the agent
	To        string    `json:"to"`
	Amount    string    `json:"amountUaeth"`     // in Denom's base unit
	Denom     string    `json:"denom,omitempty"` // "" for AETH
	Memo      string    `json:"memo,omitempty"`
	Key       string    `json:"idempotencyKey"`
	CreatedAt time.Time `json:"createdAt"`
}

// paramsHash pins a decision to exactly this payment, asset included.
//
// An AETH request whose fields hold no newline or other control character
// hashes as it always has: its six fields joined by newlines (so approvals
// already waiting stay valid). That is the only request still hashed that
// way. The old encoding added the denom as a seventh line when it wasn't
// AETH, which is unambiguous only while no field contains a newline: with
// one, the same bytes read two ways (key "k\n<usdc denom>" in AETH was
// key "k" in USDC, and a memo's last line could be read as the start of
// the key), so the owner's signature on one payment verified for another
// (audit3 WAL-5).
//
// Any other request hashes paramsHashV2's encoding: a domain line, then a
// JSON object naming every field. JSON escapes control characters, so
// that encoding has exactly one newline, after the domain; the old one
// has at least five. No request in one form can hash like a request in
// the other, and two requests in the same form hash alike only when
// every field is the same.
//
// A request in another asset is among them even when its fields are
// clean. A decision signed by an agentmcp from before this change (one
// made before the upgrade and not yet used, or by an old binary) covers
// the old bytes, whatever request they were shown as: seven old lines
// may have been an AETH request with a newline in its key. Six lines of
// the old form can only ever have been the one clean AETH request, so
// such a decision still counts for that and for nothing else; an
// approval for another asset signed before this change is asked again.
func (a *approvalRequest) paramsHash() string {
	if a.Denom != "" {
		return a.paramsHashV2()
	}
	fields := []string{a.ID, a.From, a.To, a.Amount, a.Memo, a.Key}
	for _, f := range fields {
		if hasControl(f) {
			return a.paramsHashV2()
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(fields, "\n")))
	return hex.EncodeToString(sum[:])
}

const approvalParamsDomainV2 = "aether-agentmcp-approval-params/v2"

// paramsHashV2 is the unambiguous encoding: every field under its name,
// in a fixed order, the denom always present ("" for AETH).
func (a *approvalRequest) paramsHashV2() string {
	bz, err := json.Marshal(struct {
		ID     string `json:"id"`
		From   string `json:"from"`
		To     string `json:"to"`
		Amount string `json:"amount"`
		Denom  string `json:"denom"`
		Memo   string `json:"memo"`
		Key    string `json:"idempotencyKey"`
	}{a.ID, a.From, a.To, a.Amount, a.Denom, a.Memo, a.Key})
	if err != nil { // strings only: can't happen
		panic(err)
	}
	sum := sha256.Sum256(append([]byte(approvalParamsDomainV2+"\n"), bz...))
	return hex.EncodeToString(sum[:])
}

// hasControl reports whether s holds a control character (a newline, a
// carriage return, a tab, NUL, an escape, a C1 control, a Unicode line or
// paragraph separator) or bytes that aren't UTF-8.
func hasControl(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return true
		}
	}
	return false
}

// checkIdempotencyKey refuses an idempotency key with a control character
// in it. A key is an identifier the caller chooses: none needs a newline,
// and one with a newline was how an approval for one payment could be
// made to read as another. The tools call it where they first read the
// key; approvalGate calls it again for every payment it sees.
func checkIdempotencyKey(key string) error {
	if hasControl(key) {
		return newError(codeInvalidArgument, "idempotencyKey must not contain newlines or other control characters")
	}
	return nil
}

func approvalMessage(id, decision, paramsHash string) []byte {
	return []byte(approvalSigningDomain + id + "\n" + decision + "\n" + paramsHash + "\n")
}

type decisionFile struct {
	ID         string    `json:"id"`
	Decision   string    `json:"decision"`
	ParamsHash string    `json:"paramsHash"`
	PubKey     string    `json:"pubKey"`
	Signature  string    `json:"signature"`
	DecidedAt  time.Time `json:"decidedAt"`
}

func approvalsDir() string { return filepath.Join(filepath.Dir(stateFile), "approvals") }

func decisionPath(id string) string { return filepath.Join(approvalsDir(), id+".json") }

// readDecision returns the owner's verified decision on req, "" if
// there's none yet. A decision that fails verification is logged and
// ignored: a forged file must not do anything.
func readDecision(req *approvalRequest) string {
	bz, err := os.ReadFile(decisionPath(req.ID))
	if err != nil {
		return ""
	}
	var d decisionFile
	if err := json.Unmarshal(bz, &d); err != nil {
		log.Printf("approval %s: unreadable decision file ignored", req.ID)
		return ""
	}
	if err := verifyDecision(req, d); err != nil {
		log.Printf("approval %s: decision ignored: %v", req.ID, err)
		return ""
	}
	return d.Decision
}

func verifyDecision(req *approvalRequest, d decisionFile) error {
	if d.ID != req.ID || (d.Decision != decisionApprove && d.Decision != decisionReject) {
		return errors.New("malformed decision")
	}
	if d.ParamsHash != req.paramsHash() {
		return errors.New("decision is for a different payment")
	}
	pub, err := base64.StdEncoding.DecodeString(d.PubKey)
	if err != nil || len(pub) != mldsa.PubKeySize {
		return errors.New("bad public key")
	}
	pk := &mldsa.PubKey{Key: pub}
	if ok, err := wallet.SignsFor(context.Background(), accountKeys, approver, pub); err != nil {
		return fmt.Errorf("reading the approver's key: %w", err)
	} else if !ok {
		return fmt.Errorf("not signed by the approver %s", approver)
	}
	sig, err := base64.StdEncoding.DecodeString(d.Signature)
	if err != nil || !pk.VerifySignature(approvalMessage(d.ID, d.Decision, d.ParamsHash), sig) {
		return errors.New("bad signature")
	}
	return nil
}

// approvalGate runs for a new payment of amount. It returns proceed=true
// if the payment may be signed and sent now; otherwise out (pending) or
// err (rejected) says why not. Caller holds stateMu.
func approvalGate(st *agentState, agent string, in sendAethInput, asset wallet.Asset, amount math.Int) (proceed bool, out sendAethOutput, err error) {
	if err := checkIdempotencyKey(in.IdempotencyKey); err != nil {
		return false, out, err
	}
	l, err := limitsFor(asset)
	if err != nil {
		return false, out, err
	}
	threshold := l.approval
	if threshold.IsNil() || amount.LTE(threshold) {
		return true, sendAethOutput{}, nil
	}
	denom := recordDenom(asset)
	req := st.Approvals[in.IdempotencyKey]
	if req != nil && (req.To != in.To || req.Amount != amount.String() || req.Denom != denom || req.Memo != in.Memo || req.From != agent) {
		return false, out, newError(codeIdempotencyConflict, fmt.Sprintf("idempotencyKey %q is awaiting approval for a different payment", in.IdempotencyKey))
	}
	if req != nil && time.Since(req.CreatedAt) > approvalTTL && readDecision(req) == "" {
		delete(st.Approvals, in.IdempotencyKey) // expired undecided: ask again
		req = nil
	}
	if req == nil {
		id := make([]byte, 6)
		if _, err := rand.Read(id); err != nil {
			return false, out, err
		}
		req = &approvalRequest{ID: hex.EncodeToString(id), From: agent, To: in.To, Amount: amount.String(), Denom: denom, Memo: in.Memo, Key: in.IdempotencyKey, CreatedAt: time.Now().UTC()}
		st.Approvals[in.IdempotencyKey] = req
		if err := st.save(); err != nil {
			return false, out, err
		}
		notify("approval_requested", map[string]any{
			"approvalId": req.ID, "to": req.To, "amount": newAssetAmountDTO(asset, amount), "memo": req.Memo,
			"approve": "agentmcp approve " + req.ID, "reject": "agentmcp reject " + req.ID,
		})
	}
	switch readDecision(req) {
	case decisionApprove:
		// Consumed by consumeApproval once the payment is recorded, so a
		// failure before then doesn't make the owner approve again.
		return true, sendAethOutput{}, nil
	case decisionReject:
		e := newError(codeApprovalRejected, fmt.Sprintf("the owner rejected this payment (approval %s); nothing was sent", req.ID))
		return false, out, e
	}
	return false, sendAethOutput{
		Status: statusPendingApproval, ApprovalID: req.ID,
		Amount: newAssetAmountDTO(asset, amount), From: payer(agent), To: in.To,
		Message: fmt.Sprintf("%s is above the owner's approval threshold of %s. Nothing was signed or sent. The owner approves with `agentmcp approve %s`; then call send_aeth again with the same idempotencyKey",
			asset.Format(amount), asset.Format(threshold), req.ID),
	}, nil
}

// consumeApproval drops key's approval once its payment is recorded.
// Caller holds stateMu and saves st.
func consumeApproval(st *agentState, key string) {
	if req := st.Approvals[key]; req != nil {
		delete(st.Approvals, key)
		_ = os.Remove(decisionPath(req.ID))
	}
}
