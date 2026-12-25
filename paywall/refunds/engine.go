package refunds

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// Modes for Config.Mode.
const (
	ModeDryRun = "dry-run"
	ModeManual = "manual"
	ModeAuto   = "auto"
)

// DefaultWindow is the refund window docs/REFUNDS.md recommends.
const DefaultWindow = 7 * 24 * time.Hour

// DefaultBudgetWindow is the rolling payout budget window.
const DefaultBudgetWindow = 24 * time.Hour

// Config is a seller's refund policy. Enabled must be true or the
// engine refuses every request; callers that leave refunds off never
// construct one.
type Config struct {
	Enabled bool
	// PayTo is this seller. A receipt naming another payee is refused.
	// Empty with AllowPayTo set lets a gateway accept any registered payee.
	PayTo        string
	AllowPayTo   func(payTo string) bool
	Network      string
	Window       time.Duration
	MaxAmount    math.Int
	Budget       math.Int
	BudgetWindow time.Duration
	// RateLimit is how many refund requests one payer may make in
	// RateWindow. Zero means no per-payer cap.
	RateLimit  int
	RateWindow time.Duration
	Mode       string
	Ledger     *Ledger
	Lookup     func(hash string) (*wallet.TransactionDetail, error)
	Claims     ClaimLookup
	Keys       wallet.AccountKeys
	Sender     Sender
	Now        func() time.Time
}

// Engine evaluates and records refunds.
type Engine struct {
	cfg Config
	mu  sync.Mutex
}

// Result is the outcome of one refund request.
type Result struct {
	OK         bool   `json:"ok"`
	Status     string `json:"status,omitempty"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message,omitempty"`
	ReceiptID  string `json:"receiptId,omitempty"`
	RefundMemo string `json:"refundMemo,omitempty"`
	Payer      string `json:"payer,omitempty"`
	PayTo      string `json:"payTo,omitempty"`
	Amount     string `json:"amount,omitempty"`
	Payment    string `json:"payment,omitempty"`
	TxHash     string `json:"txHash,omitempty"`
	Mode       string `json:"mode,omitempty"`
}

// Denial codes. Every refusal fails closed.
const (
	CodeDisabled        = "refunds_disabled"
	CodeInvalidReceipt  = "invalid_receipt"
	CodeBadSignature    = "bad_signature"
	CodeNotFailed       = "not_failed_paid_call"
	CodeWindowExpired   = "refund_window_expired"
	CodePayeeMismatch   = "payee_mismatch"
	CodeNetworkMismatch = "network_mismatch"
	CodeAlreadyRefunded = "already_refunded"
	CodeAmountCap       = "amount_cap"
	CodeBudget          = "budget_exhausted"
	CodeRateLimit       = "rate_limited"
	CodePayment         = "payment_unverified"
	CodeScheme          = "scheme_not_refundable"
	CodePayout          = "payout_failed"
	CodeUnavailable     = "refunds_unavailable"
)

// New checks cfg and returns an engine. Refunds stay off unless
// cfg.Enabled is true and the safety caps are set.
func New(cfg Config) (*Engine, error) {
	if !cfg.Enabled {
		return nil, fmt.Errorf("refunds: not enabled")
	}
	if cfg.Ledger == nil {
		return nil, fmt.Errorf("refunds: a durable ledger is required")
	}
	if cfg.PayTo == "" && cfg.AllowPayTo == nil {
		return nil, fmt.Errorf("refunds: PayTo or AllowPayTo is required")
	}
	if cfg.Network == "" {
		return nil, fmt.Errorf("refunds: Network is required")
	}
	if cfg.Lookup == nil {
		return nil, fmt.Errorf("refunds: Lookup is required to check the payment")
	}
	if cfg.MaxAmount.IsNil() || !cfg.MaxAmount.IsPositive() {
		return nil, fmt.Errorf("refunds: MaxAmount must be a positive cap")
	}
	if cfg.Budget.IsNil() || !cfg.Budget.IsPositive() {
		return nil, fmt.Errorf("refunds: Budget must be a positive rolling cap")
	}
	if cfg.Window <= 0 {
		cfg.Window = DefaultWindow
	}
	if cfg.BudgetWindow <= 0 {
		cfg.BudgetWindow = DefaultBudgetWindow
	}
	if cfg.RateWindow <= 0 {
		cfg.RateWindow = time.Hour
	}
	if cfg.Mode == "" {
		cfg.Mode = ModeDryRun
	}
	switch cfg.Mode {
	case ModeDryRun, ModeManual, ModeAuto:
	default:
		return nil, fmt.Errorf("refunds: mode %q: use dry-run, manual or auto", cfg.Mode)
	}
	if cfg.Mode == ModeAuto && cfg.Sender == nil {
		return nil, fmt.Errorf("refunds: auto mode needs a payout sender")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Engine{cfg: cfg}, nil
}

// PaymentRefunded reports whether payment (a tx hash or request id)
// already has a refund claim that should stop the paywall serving it
// again.
func (e *Engine) PaymentRefunded(scheme, payment string) bool {
	if e == nil || e.cfg.Ledger == nil {
		return false
	}
	return e.cfg.Ledger.PaymentRefunded(paymentKey(scheme, payment))
}

// Refund assesses raw receipt bytes and, if they qualify, records and
// optionally pays the refund.
func (e *Engine) Refund(ctx context.Context, raw []byte) Result {
	if e == nil || !e.cfg.Enabled {
		return deny(CodeDisabled, "this seller does not offer receipt refunds")
	}
	r, err := paywall.ParseReceipt(raw)
	if err != nil {
		return deny(CodeInvalidReceipt, err.Error())
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.refundReceipt(ctx, r)
}

func (e *Engine) refundReceipt(ctx context.Context, r *paywall.Receipt) Result {
	rep := paywall.AssessReceipt(ctx, e.cfg.Keys, r)
	if !rep.Valid {
		code := CodeBadSignature
		if strings.Contains(rep.Problem, "missing") || strings.Contains(rep.Problem, "empty") {
			code = CodeInvalidReceipt
		}
		return deny(code, rep.Problem)
	}
	if r.Network != e.cfg.Network && r.Network != x402.Network(e.cfg.Network) {
		return deny(CodeNetworkMismatch, fmt.Sprintf("receipt network %q is not %q", r.Network, e.cfg.Network))
	}
	if !e.payToOK(r.PayTo) {
		return deny(CodePayeeMismatch, "receipt payTo is not this seller")
	}
	if r.Status < paywall.FailedPaidCallStatus {
		return deny(CodeNotFailed, "only a verified receipt with status >= 500 is a failed paid call")
	}
	now := e.cfg.Now()
	if r.At <= 0 || now.Unix()-r.At > int64(e.cfg.Window.Seconds()) {
		return deny(CodeWindowExpired, "the refund window for this receipt has closed")
	}
	if r.At > now.Unix()+60 {
		return deny(CodeInvalidReceipt, "receipt time is in the future")
	}

	switch r.Scheme {
	case paywall.SchemePrepaid, paywall.SchemePull:
		return deny(CodeScheme, "prepaid and pull reverse a 5xx charge themselves; this endpoint does not pay them again")
	case paywall.Scheme, "exact":
	default:
		return deny(CodeScheme, fmt.Sprintf("scheme %q is not refunded here", r.Scheme))
	}

	amount, denom, err := ParseReceiptAmount(r.Amount)
	if err != nil {
		return deny(CodeInvalidReceipt, err.Error())
	}
	if amount.GT(e.cfg.MaxAmount) {
		return deny(CodeAmountCap, fmt.Sprintf("amount %s is over the per-refund cap %s", amount, e.cfg.MaxAmount))
	}

	if err := e.checkPayment(ctx, r, amount, denom); err != nil {
		return deny(CodePayment, err.Error())
	}

	id := paywall.ReceiptID(*r)
	memo := paywall.RefundMemo(*r)
	key := paymentKey(r.Scheme, r.Payment)

	if prev, ok, err := e.cfg.Ledger.Get(id); err != nil {
		return deny(CodeUnavailable, "refund ledger unreadable")
	} else if ok {
		return e.continueExisting(ctx, prev)
	}
	if e.cfg.Ledger.PaymentRefunded(key) {
		return deny(CodeAlreadyRefunded, "this payment has already been refunded")
	}

	if e.cfg.RateLimit > 0 {
		n, err := e.cfg.Ledger.RateCount(r.Payer, now.Unix(), int64(e.cfg.RateWindow.Seconds()))
		if err != nil {
			return deny(CodeUnavailable, "refund ledger unreadable")
		}
		if n >= e.cfg.RateLimit {
			return deny(CodeRateLimit, "this payer has reached the refund request limit")
		}
		if err := e.cfg.Ledger.NoteRate(r.Payer, now.Unix()); err != nil {
			return deny(CodeUnavailable, "refund ledger unwritable")
		}
	}

	if e.cfg.Mode != ModeDryRun {
		used, err := e.cfg.Ledger.BudgetUsed(denom, now.Unix(), int64(e.cfg.BudgetWindow.Seconds()))
		if err != nil {
			return deny(CodeUnavailable, "refund ledger unreadable")
		}
		if math.NewInt(used).Add(amount).GT(e.cfg.Budget) {
			return deny(CodeBudget, "the rolling refund budget is exhausted")
		}
	}

	status := StatusReserved
	switch e.cfg.Mode {
	case ModeDryRun:
		status = StatusSimulated
	case ModeManual:
		status = StatusQueued
	}

	rec := Record{
		ReceiptID: id, PaymentKey: key, Payment: r.Payment, Scheme: r.Scheme,
		Payer: r.Payer, PayTo: r.PayTo, Amount: amount.String(), Denom: denom,
		Memo: memo, Status: status, Mode: e.cfg.Mode, At: now.Unix(),
	}
	existing, reserved, err := e.cfg.Ledger.Reserve(rec)
	if err != nil {
		return deny(CodeUnavailable, "refund ledger unwritable")
	}
	if !reserved {
		return e.continueExisting(ctx, existing)
	}

	switch e.cfg.Mode {
	case ModeDryRun:
		return Result{OK: true, Status: StatusSimulated, ReceiptID: id, RefundMemo: memo,
			Payer: r.Payer, PayTo: r.PayTo, Amount: r.Amount, Payment: r.Payment, Mode: ModeDryRun,
			Message: "dry-run: the receipt qualifies; nothing was paid"}
	case ModeManual:
		return Result{OK: true, Status: StatusQueued, ReceiptID: id, RefundMemo: memo,
			Payer: r.Payer, PayTo: r.PayTo, Amount: r.Amount, Payment: r.Payment, Mode: ModeManual,
			Message: "queued for the operator; nothing was paid"}
	default:
		if err := e.cfg.Ledger.NotePayout(amount.String(), denom, now.Unix()); err != nil {
			return deny(CodeUnavailable, "refund ledger unwritable")
		}
		return e.pay(ctx, rec)
	}
}

func (e *Engine) continueExisting(ctx context.Context, rec Record) Result {
	switch rec.Status {
	case StatusPaid:
		return Result{OK: true, Status: StatusPaid, ReceiptID: rec.ReceiptID, RefundMemo: rec.Memo,
			Payer: rec.Payer, PayTo: rec.PayTo, Amount: rec.Amount, Payment: rec.Payment,
			TxHash: rec.TxHash, Mode: rec.Mode, Message: "already refunded"}
	case StatusQueued:
		return Result{OK: true, Status: StatusQueued, ReceiptID: rec.ReceiptID, RefundMemo: rec.Memo,
			Payer: rec.Payer, PayTo: rec.PayTo, Amount: rec.Amount, Payment: rec.Payment, Mode: rec.Mode,
			Message: "already queued for the operator"}
	case StatusSimulated:
		return Result{OK: true, Status: StatusSimulated, ReceiptID: rec.ReceiptID, RefundMemo: rec.Memo,
			Payer: rec.Payer, PayTo: rec.PayTo, Amount: rec.Amount, Payment: rec.Payment, Mode: rec.Mode,
			Message: "already recorded as a dry-run"}
	case StatusReserved:
		if rec.Mode == ModeAuto || e.cfg.Mode == ModeAuto {
			return e.pay(ctx, rec)
		}
		return deny(CodeAlreadyRefunded, "this receipt already has a refund claim")
	default:
		return deny(CodeAlreadyRefunded, "this receipt or payment has already been refunded")
	}
}

func (e *Engine) pay(ctx context.Context, rec Record) Result {
	if e.cfg.Sender == nil {
		return deny(CodePayout, "no payout sender")
	}
	amount, ok := math.NewIntFromString(rec.Amount)
	if !ok {
		return deny(CodePayout, "recorded amount is unreadable")
	}
	if len(rec.TxBytes) == 0 {
		bz, seq, err := e.cfg.Sender.Sign(rec.Payer, amount, rec.Denom, rec.Memo)
		if err != nil {
			return deny(CodePayout, err.Error())
		}
		rec.TxBytes, rec.Sequence = bz, seq
		rec.TxHash = wallet.TxHash(wallet.SignedTx{Bytes: bz})
		rec.Status = StatusReserved
		if err := e.cfg.Ledger.Save(rec); err != nil {
			return deny(CodeUnavailable, "failed to record the signed payout; nothing was broadcast")
		}
	}
	hash, pending, err := e.cfg.Sender.Submit(rec.TxBytes, rec.Sequence)
	if err != nil {
		return Result{OK: false, Status: StatusReserved, Code: CodePayout, Message: err.Error(),
			ReceiptID: rec.ReceiptID, RefundMemo: rec.Memo, TxHash: rec.TxHash, Mode: rec.Mode}
	}
	if hash != "" {
		rec.TxHash = hash
	}
	if pending {
		_ = e.cfg.Ledger.Save(rec)
		return Result{OK: true, Status: StatusReserved, ReceiptID: rec.ReceiptID, RefundMemo: rec.Memo,
			Payer: rec.Payer, PayTo: rec.PayTo, Amount: rec.Amount, Payment: rec.Payment,
			TxHash: rec.TxHash, Mode: rec.Mode, Message: "payout sent; not in a block yet"}
	}
	rec.Status = StatusPaid
	rec.TxBytes = nil
	if err := e.cfg.Ledger.Save(rec); err != nil {
		return Result{OK: true, Status: StatusPaid, ReceiptID: rec.ReceiptID, TxHash: rec.TxHash,
			Message: "paid, but the ledger could not record confirmation; retrying will not pay twice"}
	}
	return Result{OK: true, Status: StatusPaid, ReceiptID: rec.ReceiptID, RefundMemo: rec.Memo,
		Payer: rec.Payer, PayTo: rec.PayTo, Amount: rec.Amount, Payment: rec.Payment,
		TxHash: rec.TxHash, Mode: rec.Mode, Message: "refunded"}
}

// Approve pays a queued refund. The operator calls this after reviewing
// the queue; a second approve of the same receipt does not pay again.
func (e *Engine) Approve(ctx context.Context, receiptID string) Result {
	if e == nil || !e.cfg.Enabled {
		return deny(CodeDisabled, "this seller does not offer receipt refunds")
	}
	if e.cfg.Sender == nil {
		return deny(CodePayout, "no payout sender")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	rec, ok, err := e.cfg.Ledger.Get(receiptID)
	if err != nil {
		return deny(CodeUnavailable, "refund ledger unreadable")
	}
	if !ok {
		return deny(CodeInvalidReceipt, "no queued refund with that receipt id")
	}
	if rec.Status == StatusPaid {
		return e.continueExisting(ctx, rec)
	}
	if rec.Status != StatusQueued && rec.Status != StatusReserved {
		return deny(CodeAlreadyRefunded, "this refund is not waiting for approval")
	}
	now := e.cfg.Now()
	amount, okAmt := math.NewIntFromString(rec.Amount)
	if !okAmt {
		return deny(CodePayout, "recorded amount is unreadable")
	}
	used, err := e.cfg.Ledger.BudgetUsed(rec.Denom, now.Unix(), int64(e.cfg.BudgetWindow.Seconds()))
	if err != nil {
		return deny(CodeUnavailable, "refund ledger unreadable")
	}
	if rec.Status == StatusQueued && math.NewInt(used).Add(amount).GT(e.cfg.Budget) {
		return deny(CodeBudget, "the rolling refund budget is exhausted")
	}
	if rec.Status == StatusQueued {
		if err := e.cfg.Ledger.NotePayout(rec.Amount, rec.Denom, now.Unix()); err != nil {
			return deny(CodeUnavailable, "refund ledger unwritable")
		}
		rec.Status = StatusReserved
		rec.Mode = ModeAuto
		if err := e.cfg.Ledger.Save(rec); err != nil {
			return deny(CodeUnavailable, "refund ledger unwritable")
		}
	}
	return e.pay(ctx, rec)
}

func (e *Engine) payToOK(payTo string) bool {
	if e.cfg.PayTo != "" && payTo == e.cfg.PayTo {
		return true
	}
	if e.cfg.AllowPayTo != nil {
		return e.cfg.AllowPayTo(payTo)
	}
	return false
}

func (e *Engine) checkPayment(ctx context.Context, r *paywall.Receipt, amount math.Int, denom string) error {
	hash := strings.ToUpper(strings.TrimSpace(r.Payment))
	detail, err := e.cfg.Lookup(hash)
	if err != nil {
		return fmt.Errorf("payment %s: %w", hash, err)
	}
	if detail.Code != 0 {
		return fmt.Errorf("payment %s failed on chain", hash)
	}
	paid, payer := receivedTo(detail, r.PayTo, denom)
	if payer == "" || paid.LT(amount) {
		return fmt.Errorf("payment %s did not pay %s %s to %s", hash, amount, denom, r.PayTo)
	}
	if payer != r.Payer {
		return fmt.Errorf("payment %s payer %s does not match the receipt", hash, payer)
	}
	if r.Scheme == "exact" && e.cfg.Claims != nil {
		_, _, settled, found, err := e.cfg.Claims.Get(ctx, x402.Network(e.cfg.Network), hash)
		if err != nil {
			return fmt.Errorf("settlement claim: %w", err)
		}
		if !found {
			// Also try the bare chain id: some stores key on that.
			_, _, settled, found, err = e.cfg.Claims.Get(ctx, e.cfg.Network, hash)
			if err != nil {
				return fmt.Errorf("settlement claim: %w", err)
			}
		}
		if !found {
			return fmt.Errorf("no settlement claim for exact payment %s", hash)
		}
		if !settled {
			return fmt.Errorf("exact payment %s is not a settled claim", hash)
		}
	}
	return nil
}

func receivedTo(d *wallet.TransactionDetail, payTo, denom string) (math.Int, string) {
	total, payer := math.ZeroInt(), ""
	for _, t := range d.Transfers {
		if t.To != payTo {
			continue
		}
		coins, err := parseCoins(t.Amount)
		if err != nil {
			continue
		}
		for _, c := range coins {
			if c.Denom != denom {
				continue
			}
			total = total.Add(c.Amount)
			if payer == "" {
				payer = t.From
			}
		}
	}
	return total, payer
}

type coin struct {
	Denom  string
	Amount math.Int
}

func parseCoins(s string) ([]coin, error) {
	// Amounts on chain look like "10000uaeth" or "10000uaeth,5ibc/..."
	var out []coin
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		i := 0
		for i < len(part) && part[i] >= '0' && part[i] <= '9' {
			i++
		}
		if i == 0 || i == len(part) {
			return nil, fmt.Errorf("bad coin %q", part)
		}
		amt, ok := math.NewIntFromString(part[:i])
		if !ok {
			return nil, fmt.Errorf("bad coin %q", part)
		}
		out = append(out, coin{Denom: part[i:], Amount: amt})
	}
	return out, nil
}

func deny(code, msg string) Result {
	return Result{OK: false, Code: code, Message: msg}
}
