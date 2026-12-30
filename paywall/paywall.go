package paywall

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// Config sets what a Paywall charges and how it checks payment.
type Config struct {
	PayTo string   // address payments must go to
	Price math.Int // per request, in Asset's base unit
	// Asset is what prices, deposits, balances and allowances are in:
	// AETH if unset. One paywall charges one asset.
	Asset       wallet.Asset
	Network     string // chain ID
	Description string
	MimeType    string
	// PublicURL is where clients reach this paywall, e.g.
	// https://explorer.aethchain.org/svc/hello. A proxy in front that
	// strips the path (Caddy's /svc/<name>) leaves the request at "/",
	// so the 402's resource URL is built from PublicURL when it's set:
	// otherwise every service behind one host would name the site root,
	// and a catalog listing (Coinbase's Bazaar) would point there.
	PublicURL string

	// InvoiceTTL is how long a client has to pay an invoice and present
	// the payment (default 24h). A payment is served whenever it lands
	// within that time -- being slow to confirm never forfeits it.
	InvoiceTTL time.Duration

	// Secret signs invoices. Nil picks a random one, so invoices die
	// with the process -- and so can't be replayed after a restart
	// wipes an in-memory Store. Instances sharing a Secret must share a
	// Store.
	Secret []byte
	Store  RedeemedStore
	// ServedTx, if set, holds the record that a transaction bought
	// something here (served_tx.go). Every paywall paid to the same
	// address must share one, and it must never forget. Unset, the
	// records go where the exact scheme's do (Exact.Redeemed), else in
	// Store, else in memory.
	ServedTx RedeemedStore

	// Lookup fetches a transaction by hash, returning an error wrapping
	// wallet.ErrTransactionNotFound if it isn't in a block.
	Lookup func(hash string) (*wallet.TransactionDetail, error)
	Now    func() time.Time
	// AccountKeys reads the key stored on an account, for the chain's
	// rule on which key signs for it (wallet.SignsFor): signed prepaid
	// and pull requests, mandates and receipts. Nil checks only that a
	// key hashes to the address, which after a key rotation refuses the
	// new key and accepts the retired one; cmd/paywall always sets it.
	AccountKeys wallet.AccountKeys

	// BondInfo, if set, is the payee's bonds as last read from the chain
	// (nil while unknown), stated in every 402's Aether offers as
	// extra.aether.bond and in the manifest (bondinfo.go). Advertised
	// only: no payment is checked against it.
	BondInfo func() *BondInfo

	// Prepaid, if set, also offers the aether-prepaid scheme.
	Prepaid *PrepaidConfig
	// Pull, if set, also offers the aether-pull scheme; run the
	// Paywall's RunCollector alongside it.
	Pull *PullConfig
	// Receipts, if set, signs a receipt for every paid response.
	Receipts *ReceiptConfig
	// OfferReceipts, if set, signs standard x402 offer-receipts
	// (JWS, ML-DSA-65) on 402s and successful paid responses.
	// Independent of Receipts: ML-DSA-44 receipts stay the default.
	OfferReceipts *OfferReceiptConfig
	// Mandates, if set, checks owners' spending mandates (mandate.go):
	// apply MandateGate before Middleware and MandatePayerCheck after.
	Mandates *MandateConfig
	// Exact, if set, also offers the standard x402 v2 exact scheme.
	Exact *ExactConfig
	// Upto, if set, also offers the standard x402 v2 upto scheme
	// (batched pull vouchers). Opt-in; nil leaves exact and aether-memo
	// unchanged.
	Upto *UptoConfig
	// EVM, if set, also offers the exact scheme in USDC on an EVM network
	// (Base), settled through a remote facilitator (evm.go).
	EVM *EVMConfig
	// Bazaar, if set, describes the endpoint in every PAYMENT-REQUIRED
	// (the bazaar extension), so a facilitator that catalogs, such as
	// Coinbase's, can list it.
	Bazaar *x402.BazaarSpec
	// Escrow, if set, also offers the aether-escrow scheme (escrow.go): a
	// call paid into an escrow the seller's arbiter can refund. Run the
	// Paywall's RunCalls alongside it and serve CallHandler.
	Escrow *EscrowConfig
	// Promise, if set, is what this service promises about a paid answer
	// (promise.go): stated in every offer it signs, and enforced here (an
	// upstream answer that breaks it is answered 502 and not charged).
	// It needs Receipts or OfferReceipts: an unsigned promise binds
	// nobody. Paid responses are then held whole, never streamed.
	Promise *AnswerPromise
	// Retrieval, if set, keeps each paid response encrypted for a day
	// and gives it again to its buyer alone (retrieve.go). Serve
	// PaidHandler and run RunPaid alongside it.
	Retrieval *RetrievalConfig
	// Refunded, if set, reports whether this payment already has a
	// refund claim. A refunded memo or exact payment is not served
	// again. Nil (the default) leaves retries after a 5xx unchanged.
	Refunded func(scheme, payment string) bool
	// MaxRequestBody is the largest request body a memo, exact or EVM
	// payment may come with (default DefaultMaxRequestBody). The body is
	// read whole before the payment is taken (held_body.go).
	MaxRequestBody int64
}

// RedeemedStore remembers which invoices have been used.
type RedeemedStore interface {
	// Redeem marks invoice used, reporting false if it already was.
	// It may forget it after until.
	Redeem(invoice string, until time.Time) bool
	// Release un-marks it, so the same payment can be used again.
	Release(invoice string)
}

// Paywall is HTTP middleware charging per request.
type Paywall struct {
	cfg    Config
	secret []byte
	store  RedeemedStore

	// txs holds the served-tx records (served_tx.go): one per on-chain
	// transaction that bought a response, whichever scheme presented it.
	txs RedeemedStore

	withdrawMu sync.Mutex
	// depositOwner names this paywall's prepaid ledger in the served-tx
	// record of a deposit it credits.
	depositOwner string
	pull         *pullState
	exact        exactState
}

func New(cfg Config) (*Paywall, error) {
	if _, err := sdk.AccAddressFromBech32(cfg.PayTo); err != nil {
		return nil, fmt.Errorf("invalid payTo address %q: %w", cfg.PayTo, err)
	}
	if cfg.Asset.Denom == "" {
		cfg.Asset = wallet.AETH
	}
	if cfg.Price.IsNil() || !cfg.Price.IsPositive() || !cfg.Price.IsUint64() {
		return nil, errors.New("price must be a positive amount")
	}
	if cfg.Network == "" || cfg.Lookup == nil {
		return nil, errors.New("network and lookup are required")
	}
	if cfg.InvoiceTTL <= 0 {
		cfg.InvoiceTTL = 24 * time.Hour
	}
	if cfg.Prepaid != nil {
		if cfg.Prepaid.Ledger == nil {
			return nil, errors.New("prepaid needs a ledger")
		}
		if !validService(cfg.Prepaid.Service) {
			return nil, errors.New("prepaid needs a service name (letters, digits, '.', '_' or '-', at most 64): deposits name the service they're for, so one can't be credited at another paywall paying the same address")
		}
		if cfg.Prepaid.MinDeposit.IsNil() || cfg.Prepaid.MinDeposit.LT(cfg.Price) {
			cfg.Prepaid.MinDeposit = cfg.Price
		}
	}
	if cfg.Pull != nil {
		pc := cfg.Pull
		if pc.Ledger == nil || pc.Collector == nil || pc.Grants == nil {
			return nil, errors.New("pull needs a ledger, a collector and a grant lookup")
		}
		if _, err := sdk.AccAddressFromBech32(pc.Grantee); err != nil {
			return nil, fmt.Errorf("invalid pull grantee %q: %w", pc.Grantee, err)
		}
		if pc.Credit.IsNil() {
			pc.Credit = cfg.Price.MulRaw(defaultCreditRequests)
		}
		if pc.Credit.LT(cfg.Price) {
			return nil, errors.New("pull credit must be at least the price")
		}
		if pc.CollectEvery <= 0 {
			pc.CollectEvery = time.Minute
		}
	}
	if cfg.Exact != nil && cfg.Exact.Settler == nil {
		return nil, errors.New("exact needs a settler")
	}
	// Where the served-tx records go is decided before the exact store is
	// defaulted: a store the caller configured is one it may share with
	// other paywalls, and the records must be shared wherever it is.
	txs := cfg.Store
	if cfg.Exact != nil && cfg.Exact.Redeemed != nil {
		txs = cfg.Exact.Redeemed
	}
	if cfg.ServedTx != nil {
		txs = cfg.ServedTx
	}
	if txs == nil {
		txs = newPermanentStore()
	}
	if cfg.Exact != nil && cfg.Exact.Redeemed == nil {
		// Served exact payments must be remembered for as long as the
		// settler's claims are: a settled claim answers a retry "settled"
		// for ever (MemoryClaims never forgets), so a store that forgets a
		// key after the invoice TTL would serve the same payment again.
		exact := *cfg.Exact
		exact.Redeemed = newPermanentStore()
		cfg.Exact = &exact
	}
	if cfg.Upto != nil {
		if cfg.Upto.Engine == nil || cfg.Upto.Engine.Store == nil {
			return nil, errors.New("upto needs an engine with a voucher store")
		}
		if cfg.Upto.Engine.MaxAmount.IsNil() || cfg.Upto.Engine.MaxAmount.LT(cfg.Price) {
			return nil, errors.New("upto maxAmount must be at least the price")
		}
	}
	if cfg.Exact != nil && cfg.Exact.Sponsor.Granter != "" {
		if _, err := sdk.AccAddressFromBech32(cfg.Exact.Sponsor.Granter); err != nil {
			return nil, fmt.Errorf("exact fee granter %q: %w", cfg.Exact.Sponsor.Granter, err)
		}
	}
	if cfg.EVM != nil {
		if err := cfg.EVM.check(); err != nil {
			return nil, err
		}
	}
	if cfg.Bazaar != nil {
		if _, err := cfg.Bazaar.Extension(); err != nil {
			return nil, fmt.Errorf("bazaar: %w", err)
		}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Receipts != nil {
		if cfg.Receipts.Sign == nil {
			return nil, errors.New("receipts need a signer")
		}
		if err := checkReceiptConfig(cfg.Receipts, cfg.PayTo, cfg.Now().Unix(), cfg.AccountKeys); err != nil {
			return nil, fmt.Errorf("receipts wouldn't verify: %w", err)
		}
	}
	if cfg.OfferReceipts != nil {
		if err := checkOfferReceiptConfig(cfg.OfferReceipts); err != nil {
			return nil, fmt.Errorf("offer-receipts wouldn't verify: %w", err)
		}
		if a := cfg.OfferReceipts.Authorization; a != nil {
			if err := CheckOwnAuthorization(a, cfg.OfferReceipts.Key.Public(), cfg.OfferReceipts.kid(), cfg.PayTo, cfg.Now().Unix()); err != nil {
				return nil, fmt.Errorf("offer-receipt %w", err)
			}
		}
	}
	if cfg.Promise != nil {
		if err := cfg.Promise.Validate(); err != nil {
			return nil, err
		}
		if cfg.Receipts == nil && (cfg.OfferReceipts == nil || cfg.OfferReceipts.Key == nil) {
			return nil, errors.New("an answer promise needs a key to sign it: the offer-receipt key (OfferReceipts) or the receipt key (Receipts)")
		}
		// A promise is kept by not charging for an answer that breaks
		// it. A Base payment settled before the upstream is asked has
		// been charged by then, and its authorization can't be
		// presented again.
		if cfg.EVM != nil && cfg.EVM.SettleFirst {
			return nil, errors.New("an answer promise can't be kept for Base payments settled before serving (EVM.SettleFirst): a withheld answer would already be paid for. Drop one of the two")
		}
	}
	if cfg.Retrieval != nil {
		if err := cfg.Retrieval.check(); err != nil {
			return nil, err
		}
	}
	if cfg.Escrow != nil {
		esc := *cfg.Escrow
		if err := esc.check(&cfg); err != nil {
			return nil, err
		}
		cfg.Escrow = &esc
	}
	p := &Paywall{cfg: cfg, secret: cfg.Secret, store: cfg.Store, txs: txs, pull: newPullState()}
	if p.secret == nil {
		p.secret = make([]byte, 32)
		if _, err := rand.Read(p.secret); err != nil {
			return nil, err
		}
	}
	if p.store == nil {
		p.store = NewMemoryStore()
	}
	if cfg.Prepaid != nil {
		// A ledger with no name of its own is named by its service: its
		// own deposits can still be named again, at the cost of telling
		// it apart from another ledger given the same service name.
		p.depositOwner = "prepaid:" + cfg.Prepaid.Service + ":"
		if id, ok := cfg.Prepaid.Ledger.(interface{ LedgerID() string }); ok {
			p.depositOwner += id.LedgerID()
		}
	}
	return p, nil
}

// Middleware serves next only to requests that paid.
func (p *Paywall) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v2 := r.Header.Get(HeaderPaymentSignature); v2 != "" && (p.cfg.Exact != nil || p.cfg.EVM != nil || p.cfg.Upto != nil) {
			p.serveV2(w, r, v2, next)
			return
		}
		header := r.Header.Get(HeaderPayment)
		if header == "" {
			p.paymentRequired(w, r, ErrPaymentRequired, "this resource costs "+p.both(p.cfg.Price)+" per request", "")
			return
		}
		var pay PaymentPayload
		if err := DecodeHeader(header, &pay); err != nil {
			p.paymentRequired(w, r, ErrInvalidPayment, "X-PAYMENT must be base64-encoded JSON", "")
			return
		}
		if pay.Network == p.cfg.Network && pay.Scheme == SchemePrepaid && p.cfg.Prepaid != nil {
			p.servePrepaid(w, r, pay.Payload, next)
			return
		}
		if pay.Network == p.cfg.Network && pay.Scheme == SchemePull && p.cfg.Pull != nil {
			p.servePull(w, r, pay.Payload, next)
			return
		}
		if pay.Network == p.cfg.Network && pay.Scheme == SchemeEscrow && p.cfg.Escrow != nil {
			p.serveEscrow(w, r, pay.Payload, next)
			return
		}
		if pay.Scheme != Scheme || pay.Network != p.cfg.Network {
			p.paymentRequired(w, r, ErrUnsupportedScheme, fmt.Sprintf("this server accepts %s on network %q", strings.Join(p.schemes(), " or "), p.cfg.Network), "")
			return
		}
		var memo MemoPayment
		if err := json.Unmarshal(pay.Payload, &memo); err != nil {
			p.paymentRequired(w, r, ErrInvalidPayment, "payload must be {invoice, txHash}", "")
			return
		}
		invoiceID, txHash := memo.Invoice, strings.ToUpper(strings.TrimSpace(memo.TxHash))
		inv, err := p.parseInvoice(invoiceID)
		if err != nil {
			p.paymentRequired(w, r, ErrInvalidInvoice, err.Error(), "")
			return
		}
		if inv.resource != resourceKey(r.Method, r.URL.Path) {
			p.paymentRequired(w, r, ErrResourceMismatch, "this invoice was issued for a different request", "")
			return
		}
		if p.cfg.Now().After(inv.expiry) {
			p.paymentRequired(w, r, ErrInvoiceExpired, "this invoice can no longer be redeemed", "")
			return
		}

		// The whole body, before the payment is looked up or used
		// (held_body.go).
		if !p.holdBody(w, r) {
			return
		}

		detail, err := p.cfg.Lookup(txHash)
		if errors.Is(err, wallet.ErrTransactionNotFound) {
			// Keep the same invoice: the payment may just not be in a
			// block yet.
			w.Header().Set("Retry-After", "10")
			p.paymentRequired(w, r, ErrNotConfirmed, "transaction "+txHash+" is not in a block yet; retry shortly with the same X-PAYMENT", invoiceID)
			return
		}
		if err != nil {
			log.Printf("paywall: looking up %s: %v", txHash, err)
			w.Header().Set("Retry-After", "10")
			http.Error(w, "could not reach the chain to verify payment; retry with the same X-PAYMENT", http.StatusServiceUnavailable)
			return
		}
		if detail.Code != 0 {
			p.paymentRequired(w, r, ErrPaymentFailed, "transaction "+txHash+" failed on chain", "")
			return
		}
		if detail.Memo != MemoFor(invoiceID) {
			p.paymentRequired(w, r, ErrMemoMismatch, "the transaction's memo must be extra.memo, the invoice's SHA-256 (clients that put the invoice itself in the memo need updating)", "")
			return
		}
		paid, payer := p.received(detail)
		if paid.LT(math.NewIntFromUint64(inv.price)) {
			p.paymentRequired(w, r, ErrInsufficient, fmt.Sprintf("paid %s to %s; the invoice is for %s", p.both(paid), p.cfg.PayTo, p.both(math.NewIntFromUint64(inv.price))), "")
			return
		}
		if p.cfg.Refunded != nil && p.cfg.Refunded(Scheme, txHash) {
			p.paymentRequired(w, r, ErrAlreadyRedeemed, "this payment has already been refunded", "")
			return
		}
		if !p.store.Redeem(invoiceID, inv.expiry) {
			p.paymentRequired(w, r, ErrAlreadyRedeemed, "this invoice has already been used for a response", "")
			return
		}
		// One transaction buys one response, whichever scheme presents it:
		// the exact scheme claims the same record (served_tx.go).
		if !p.claimTx(txHash) {
			p.store.Release(invoiceID)
			p.paymentRequired(w, r, ErrAlreadyRedeemed, "this transaction has already been used for a response", "")
			return
		}

		settlement, _ := EncodeHeader(SettlementResponse{Success: true, Transaction: txHash, Network: p.cfg.Network, Payer: payer})
		w.Header().Set(HeaderPaymentResponse, settlement)
		bought := paidRequest{scheme: Scheme, payer: payer, payment: txHash}
		if p.cfg.Receipts != nil {
			bought.body = readForReceipt(r)
		}
		if status := p.serveReceipted(w, r, next, bought); paymentUnserved(status) {
			// The server failed, or a mandate refused the payer after
			// the payment was checked: let the same payment be used again.
			p.releaseTx(txHash)
			p.store.Release(invoiceID)
		}
	})
}

// Unserved reports a paid response the buyer did not get: the upstream
// failed (5xx), or a mandate refused the payer after the payment was
// checked (403). The payment may be presented again. It is the one test
// of "not served" for the paywall and for an arbiter ruling on an
// escrowed call: what frees an escrow for another try is also what an
// arbiter refunds.
func Unserved(status int) bool {
	return status >= 500 || status == http.StatusForbidden
}

func paymentUnserved(status int) bool { return Unserved(status) }

// Payer returns the address that paid for this request, as recorded
// in the settlement header the middleware set.
func Payer(w http.ResponseWriter) string {
	payer, _ := Settlement(w.Header())
	return payer
}

func (p *Paywall) received(d *wallet.TransactionDetail) (math.Int, string) {
	total, payer := math.ZeroInt(), ""
	for _, t := range d.Transfers {
		if t.To != p.cfg.PayTo {
			continue
		}
		coins, err := sdk.ParseCoinsNormalized(t.Amount)
		if err != nil {
			continue
		}
		total = total.Add(coins.AmountOf(p.cfg.Asset.Denom))
		if payer == "" {
			payer = t.From
		}
	}
	return total, payer
}

// both states amount in the asset's base unit and in the asset:
// "20000uaeth (0.02 AETH)".
func (p *Paywall) both(amount math.Int) string {
	return amount.String() + p.cfg.Asset.BaseUnit + " (" + p.cfg.Asset.Format(amount) + ")"
}

// priced sets e's price fields for this paywall's asset.
func (p *Paywall) priced(e Extra) Extra {
	e.Symbol, e.Amount = p.cfg.Asset.Symbol, p.cfg.Asset.Decimal(p.cfg.Price)
	if p.cfg.Asset.Denom == Asset {
		e.AmountAeth = wallet.FormatAeth(p.cfg.Price)
	}
	e.Aether = p.aetherExtra()
	e.Answer = p.cfg.Promise
	e.RetrievePath, e.RetrieveURL = p.retrieveWhere()
	return e
}

// text adapts instructions written for AETH to this paywall's asset:
// amounts are in its base unit, and the asset field names its denom.
func (p *Paywall) text(s string) string {
	if p.cfg.Asset.Denom == Asset {
		return s
	}
	return strings.ReplaceAll(s, " uaeth", " "+p.cfg.Asset.BaseUnit+" (of the asset field's denom)")
}

func (p *Paywall) schemes() []string {
	out := []string{Scheme}
	if p.cfg.Prepaid != nil {
		out = append(out, SchemePrepaid)
	}
	if p.cfg.Pull != nil {
		out = append(out, SchemePull)
	}
	if p.cfg.Exact != nil || p.cfg.EVM != nil {
		out = append(out, x402.SchemeExact)
	}
	if p.cfg.Upto != nil {
		out = append(out, x402.SchemeUpto)
	}
	if p.cfg.Escrow != nil {
		out = append(out, SchemeEscrow)
	}
	return out
}

// paymentRequired writes a 402. It offers invoice if set (a payment
// that may still confirm), else a fresh one.
func (p *Paywall) paymentRequired(w http.ResponseWriter, r *http.Request, code, message, invoiceID string) {
	p.paymentRequiredFor(w, r, code, message, invoiceID, "")
}

// paymentRequiredFor also reports account's prepaid balance, if named.
func (p *Paywall) paymentRequiredFor(w http.ResponseWriter, r *http.Request, code, message, invoiceID, account string) {
	expiry := p.cfg.Now().Add(p.cfg.InvoiceTTL).Truncate(time.Second)
	if invoiceID != "" {
		if inv, err := p.parseInvoice(invoiceID); err == nil {
			expiry = inv.expiry
		}
	} else {
		var err error
		invoiceID, err = p.newInvoice(invoice{expiry: expiry, price: p.cfg.Price.Uint64(), resource: resourceKey(r.Method, r.URL.Path)})
		if err != nil {
			http.Error(w, "failed to issue invoice", http.StatusInternalServerError)
			return
		}
	}
	body := PaymentRequired{
		X402Version: X402Version,
		Error:       code,
		Message:     message,
		Accepts: []PaymentRequirements{{
			Scheme:            Scheme,
			Network:           p.cfg.Network,
			MaxAmountRequired: p.cfg.Price.String(),
			Asset:             p.cfg.Asset.Denom,
			PayTo:             p.cfg.PayTo,
			Resource:          p.resourceURL(r),
			Description:       p.cfg.Description,
			MimeType:          p.cfg.MimeType,
			MaxTimeoutSeconds: int64(p.cfg.InvoiceTTL.Seconds()),
			Extra: p.priced(Extra{
				Invoice:      invoiceID,
				Memo:         MemoFor(invoiceID),
				ExpiresAt:    expiry.UTC().Format(time.RFC3339),
				Instructions: p.text(instructions),
			}),
		}},
	}
	if p.cfg.Prepaid != nil {
		prepaid := body.Accepts[0]
		prepaid.Scheme = SchemePrepaid
		prepaid.Extra = p.priced(Extra{
			DepositMemo:  DepositMemo(p.cfg.Prepaid.Service, "<address>"),
			MinDeposit:   p.cfg.Prepaid.MinDeposit.String(),
			Instructions: p.text(prepaidInstructions),
		})
		if p.cfg.Prepaid.Payout != nil {
			prepaid.Extra.WithdrawPath = WithdrawPath
		}
		if account != "" {
			if bal, err := p.cfg.Prepaid.Ledger.Balance(account); err == nil {
				prepaid.Extra.Balance = bal.String()
			}
		}
		body.Accepts = append(body.Accepts, prepaid)
	}
	if p.cfg.Pull != nil {
		pull := body.Accepts[0]
		pull.Scheme = SchemePull
		pull.Extra = p.priced(Extra{
			Grantee:      p.cfg.Pull.Grantee,
			Credit:       p.cfg.Pull.Credit.String(),
			Instructions: p.text(pullInstructions),
		})
		if account != "" {
			if a, err := p.cfg.Pull.Ledger.PullAccount(account); err == nil {
				pull.Extra.Owed = a.Owed().String()
			}
		}
		body.Accepts = append(body.Accepts, pull)
	}
	if p.cfg.Escrow != nil {
		body.Accepts = append(body.Accepts, p.escrowAccept(body.Accepts[0]))
	}
	if p.offerReceiptOn() {
		var offered []offerAccept
		for _, a := range body.Accepts {
			offered = append(offered, offerAccept{
				scheme: a.Scheme, network: a.Network, asset: a.Asset, payTo: a.PayTo, amount: a.MaxAmountRequired,
			})
		}
		body.Extensions = mergeExtensions(body.Extensions, offerReceiptExtension(p.signedOffers(r, offered, expiry.Unix()), nil))
	}
	if p.cfg.Exact != nil || p.cfg.EVM != nil || p.cfg.Upto != nil {
		w.Header().Set(HeaderPaymentRequired, p.exactPaymentRequired(r, code))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusPaymentRequired)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(body)
}

// resourceURL is the URL a 402 names for this request: PublicURL plus
// whatever the client asked for below the paywall's root, or, without
// PublicURL, the request's own scheme, host and path.
func (p *Paywall) resourceURL(r *http.Request) string {
	if base := strings.TrimRight(p.cfg.PublicURL, "/"); base != "" {
		if r.URL.Path == "" || r.URL.Path == "/" {
			return base
		}
		return base + r.URL.Path
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host + r.URL.Path
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wroteHeader {
		s.status, s.wroteHeader = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	s.wroteHeader = true
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// MemoryStore is an in-process RedeemedStore.
type MemoryStore struct {
	mu        sync.Mutex
	until     map[string]time.Time
	owners    map[string]string // key -> who redeemed it (RedeemAs)
	lastPrune time.Time
	now       func() time.Time
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{until: map[string]time.Time{}, now: time.Now}
}

func (m *MemoryStore) Redeem(invoice string, until time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if now.Sub(m.lastPrune) > time.Minute {
		for k, t := range m.until {
			if now.After(t) {
				delete(m.until, k)
				delete(m.owners, k)
			}
		}
		m.lastPrune = now
	}
	if _, used := m.until[invoice]; used {
		return false
	}
	m.until[invoice] = until
	return true
}

// RedeemAs is Redeem for owner, who may redeem its own key again.
func (m *MemoryStore) RedeemAs(key, owner string, until time.Time) bool {
	if m.Redeem(key, until) {
		m.mu.Lock()
		if m.owners == nil {
			m.owners = map[string]string{}
		}
		m.owners[key] = owner
		m.mu.Unlock()
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, used := m.until[key]
	return used && owner != "" && m.owners[key] == owner
}

func (m *MemoryStore) Release(invoice string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.until, invoice)
	delete(m.owners, invoice)
}

// permanentStore is an in-process RedeemedStore that never forgets.
type permanentStore struct {
	mu   sync.Mutex
	used map[string]string // key -> its owner ("" for a plain Redeem)
}

func newPermanentStore() *permanentStore { return &permanentStore{used: map[string]string{}} }

func (s *permanentStore) Redeem(key string, _ time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.used[key]; ok {
		return false
	}
	s.used[key] = ""
	return true
}

// RedeemAs is Redeem for owner, who may redeem its own key again.
func (s *permanentStore) RedeemAs(key, owner string, _ time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if held, ok := s.used[key]; ok {
		return owner != "" && held == owner
	}
	s.used[key] = owner
	return true
}

func (s *permanentStore) Release(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.used, key)
}
