package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/notary"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// Rulings on escrowed calls (docs/ESCROWED-CALLS.md): one paid request
// to an API, its price locked in an escrow whose terms start "call:v1:"
// and which names this arbiter.
//
// What the arbiter weighs is signed: the seller's receipt for the call
// (what it says it answered, with the hashes), the seller's signed offer
// (that it accepts this arbiter), and the buyer's signed claim. The
// seller's own record of the call, read from its service, supplies the
// stored response; it is the seller's word, so it can only help the
// seller where a signature or the notary pins it.
//
// Five outcomes need no model:
//
//	no receipt          the seller signed none for this escrow      refund
//	not served          its receipt says status 500 or more, or 403 refund
//	                    (paywall.Unserved: what frees the escrow
//	                    for another try at the paywall)
//	no response kept    it can't show the response it signed for    refund
//	                    (a record that can't be read at all needs
//	                    the buyer's signed claim as well)
//	hash mismatch       what it shows isn't what it signed for      refund
//	"got nothing"       the response matches a pinned receipt       release,
//	                    and the response is handed to the buyer
//
// A buyer who says the answer was wrong or useless gets the model's
// judgment of the request and the response against what the service
// says it sells. A receipt that nothing pins (no notarization in time,
// and no copy from the buyer) is the seller's word alone, and a claim
// against it is refunded.
//
// The arbiter rules only where the seller agreed to its rulings: its
// signed offer for this escrow's invoice names this arbiter, or it signed
// a receipt for a call paid by this escrow, or its listed service's
// manifest names this arbiter now and its own record holds the call.
// Anyone can open an escrow that pays a seller and names any arbiter;
// without this, such escrows would put refunds on the record of a seller
// that never took them. A listing alone is no consent to an escrow the
// seller's record doesn't know: its listed arbiter is public.
//
// The receipt ruled on is the buyer's copy, unless that copy is of a
// failed try (paywall.Unserved) and the seller's record holds a later
// one: a seller can sign a second receipt for an escrow whenever it
// likes, and what it answered later is not what the buyer got.

const (
	methodNoReceipt    = "no-receipt"
	methodServerError  = "server-error"
	methodRefused      = "refused"
	methodNoResponse   = "no-response"
	methodHashMismatch = "hash-mismatch"
	// methodPromiseBroken: the response breaks the answer promise of the
	// seller's signed offer for this call (paywall.AnswerPromise).
	methodPromiseBroken = "promise-broken"
	methodUnpinned      = "not-notarized"
	methodDelivered     = "delivered"

	consentOffer   = "signed-offer"
	consentReceipt = "receipt"
	consentListing = "listing"

	pinnedByNotary = "notary"
	pinnedByBuyer  = "buyer-receipt"

	// maxCallRequest bounds a ruling request's JSON; maxHandedOver the
	// response a "got nothing" ruling hands the buyer inline.
	maxCallRequest = 512 << 10
	maxHandedOver  = 256 << 10

	// waitProbes is how many times, spread over the grace, a seller's
	// record is read again while it can't be; minFailedReads how many of
	// those reads must have failed, with none succeeding, before the
	// call is ruled on without the record. Two failures at the ends of
	// the grace are not an unreachable seller.
	waitProbes     = 5
	minFailedReads = 3
	// promiseTimeSlack is how far the paywall's check of an answer's
	// freshness may have been from the receipt's whole-second time.
	promiseTimeSlack = 2 * time.Second
	// servingSlack is added to the longest a paywall serves one request
	// for (paywall.PaidRequestTimeout) before a record still marked as
	// being served is taken for a call that never finished.
	servingSlack = time.Minute
)

// callKey is a call's key in the store, the model's counters and the
// ruling's memo: not 16 hex digits, so nothing reads it as a job.
func callKey(id uint64) string { return "call-" + strconv.FormatUint(id, 10) }

// CallRuling is what a ruling on an escrowed call adds to the document.
type CallRuling struct {
	Terms string `json:"terms"`
	// Service is where the seller's record of the call was read.
	Service string `json:"service,omitempty"`
	// Consent is how the seller agreed to this arbiter: signed-offer,
	// receipt or listing.
	Consent string `json:"consent"`
	// Claim is the buyer's signed claim, if one was made: nothing or bad.
	Claim      string `json:"claim,omitempty"`
	ClaimSha   string `json:"claimDetailSha256,omitempty"`
	ClaimProof string `json:"claimSignature,omitempty"`
	// Receipt is the seller's signed receipt ruled on (the
	// X-PAYMENT-RECEIPT value), and who supplied it.
	Receipt     string `json:"receipt,omitempty"`
	ReceiptHash string `json:"receiptSha256,omitempty"`
	ReceiptFrom string `json:"receiptFrom,omitempty"`
	Status      int    `json:"httpStatus,omitempty"`
	Method      string `json:"requestMethod,omitempty"`
	Path        string `json:"requestPath,omitempty"`
	RequestHash string `json:"requestHash,omitempty"`
	// ResponseHash is what the receipt commits to; StoredHash what the
	// seller's record holds now.
	ResponseHash string `json:"responseHash,omitempty"`
	StoredHash   string `json:"storedResponseHash,omitempty"`
	// Record is what became of reading the seller's record: read, none
	// (the service has no such call) or unreachable.
	Record string `json:"record"`
	// Pinned is what shows the receipt existed when the call was served.
	Pinned     string          `json:"pinned,omitempty"`
	Notarized  *notary.Receipt `json:"notarization,omitempty"`
	NotaryTime string          `json:"notarizedAt,omitempty"`
}

// callRequest is the paid request's body for a call.
type callRequest struct {
	EscrowID uint64 `json:"escrowId"`
	// Claim and Detail: what the buyer says went wrong, signed in Auth
	// (paywall.EncodeCallClaim). Left out, only the rulings that need no
	// claim are made.
	Claim  string `json:"claim,omitempty"`
	Detail string `json:"detail,omitempty"`
	Auth   string `json:"auth,omitempty"`
	// Receipt is the buyer's copy of the seller's receipt; Offer its copy
	// of the seller's signed offer (the 402's extra.signedOffer).
	Receipt string `json:"receipt,omitempty"`
	Offer   string `json:"offer,omitempty"`
	// Method and RequestHash (or Request, the body itself) tie an offer
	// to the escrow where there is no receipt to read them from.
	Method      string `json:"method,omitempty"`
	RequestHash string `json:"requestHash,omitempty"`
	Request     string `json:"request,omitempty"`
}

// callDeps is what call rulings read beyond the chain.
type callDeps struct {
	// listings is the on-chain service directory.
	listings func(ctx context.Context) ([]directory.Listing, error)
	// read fetches the seller's record of a call, signed as the arbiter.
	// It returns nil with no error when the service answers that it has
	// no such call, and an error when it can't be asked.
	read func(ctx context.Context, callURL, payTo string, id uint64) (*paywall.CallView, error)
	keys wallet.AccountKeys
	// notarized checks a notary receipt against the chain.
	notarized func(r notary.Receipt) notary.Result
	// grace is how long a seller whose record can't be read has before
	// the call is ruled on without it.
	grace time.Duration
	// notarizeWithin is how soon after a receipt is signed its hash must
	// be on chain to pin it.
	notarizeWithin time.Duration
}

// callAnswer is what a call's ruling request gets beside the ruling.
type callAnswer struct {
	Response    string `json:"response,omitempty"` // base64: handed to the buyer on a "got nothing" release
	ContentType string `json:"responseContentType,omitempty"`
	Note        string `json:"responseNote,omitempty"`
}

// callCase is a call as the judge sees it.
type callCase struct {
	Service     string
	Description string
	Method      string
	Path        string
	Request     string
	Status      int
	ContentType string
	Response    []byte
	Complaint   string
}

// callJudge is a judge that reads calls as calls (claudeJudge does).
type callJudge interface {
	JudgeCall(ctx context.Context, c callCase) (Judgment, error)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ruleCall decides the call paid by req.EscrowID and sends the settlement.
func (s *service) ruleCall(ctx context.Context, req callRequest) (*record, *callAnswer, error) {
	if !s.ruling.TryLock() {
		return nil, nil, &refusal{HTTP: http.StatusServiceUnavailable, Code: "busy", Message: "another ruling is being made; ask again in a minute",
			Retry: s.now().Add(time.Minute).UTC().Format(time.RFC3339)}
	}
	defer s.ruling.Unlock()
	r, ans, err := s.decideCall(ctx, req, false)
	if err != nil {
		return nil, nil, err
	}
	rec, err := s.send(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	s.store.clearEvidenceWait(callKey(req.EscrowID))
	return rec, ans, nil
}

// precheckCall runs every test ruleCall makes but the model's judgment,
// and says how the call would be decided.
func (s *service) precheckCall(ctx context.Context, req callRequest) (string, error) {
	r, _, err := s.decideCall(ctx, req, true)
	if err != nil {
		return "", err
	}
	return r.Method, nil
}

func (s *service) decideCall(ctx context.Context, req callRequest, dry bool) (*Ruling, *callAnswer, error) {
	d := s.calls
	if d == nil {
		return nil, nil, refuse(http.StatusConflict, "calls_off", "this arbiter doesn't rule on escrowed calls")
	}
	id := req.EscrowID
	if id == 0 {
		return nil, nil, refuse(http.StatusBadRequest, "bad_escrow_id", "escrowId is the call's escrow id")
	}
	key := callKey(id)
	if rec := s.store.forJob(key); rec != nil {
		return nil, nil, &refusal{HTTP: http.StatusConflict, Code: "already_ruled",
			Message: fmt.Sprintf("the call paid by escrow %d was ruled on already (%s, %s): GET /ruling?call=%d", id, rec.ruling.Verdict, rec.Status, id)}
	}
	me, chainID := s.chain.Address(), s.chain.ChainID()
	e, err := s.chain.Escrow(ctx, id)
	if errors.Is(err, wallet.ErrEscrowNotFound) {
		return nil, nil, refuse(http.StatusConflict, "settled", "escrow %d is not open: it is settled already (at its deadline a call's escrow pays the seller), or never existed", id)
	}
	if err != nil {
		return nil, nil, refuse(http.StatusServiceUnavailable, "chain_unavailable", "reading escrow %d: %v", id, err)
	}
	if e.Arbiter != me {
		return nil, nil, refuse(http.StatusConflict, "not_arbiter", "escrow %d doesn't name this arbiter (%s); only the arbiter an escrow names can settle it", id, me)
	}
	if !paywall.IsCallTerms(e.Terms) {
		return nil, nil, refuse(http.StatusConflict, "not_a_call", `escrow %d isn't an escrowed call (its terms don't start "call:v1:"); a job's hire is ruled on with {"jobId": ...}`, id)
	}
	if req.Claim != "" && !paywall.ValidClaim(req.Claim) {
		return nil, nil, refuse(http.StatusBadRequest, "bad_claim", "claim is %q (no response arrived) or %q (the response isn't what the service sells), or left out", paywall.ClaimNothing, paywall.ClaimBad)
	}
	if len(req.Detail) > paywall.MaxClaimDetail {
		return nil, nil, refuse(http.StatusBadRequest, "bad_claim", "detail is %d bytes; at most %d", len(req.Detail), paywall.MaxClaimDetail)
	}

	// The buyer's papers. Each is refused if it doesn't check out, so a
	// requester learns it before anything is ruled.
	var offer *paywall.SignedEscrowOffer
	if req.Offer != "" {
		o, err := paywall.DecodeEscrowOffer(req.Offer)
		if err == nil {
			err = o.VerifyWith(ctx, d.keys)
		}
		if err == nil && (o.Network != chainID || o.PayTo != e.Payee) {
			err = errors.New("it is another seller's, or for another network")
		}
		if err != nil {
			return nil, nil, refuse(http.StatusBadRequest, "bad_offer", "offer isn't the signed offer of escrow %d's payee: %v", id, err)
		}
		offer = o
	}
	var buyerReceipt *paywall.Receipt
	if req.Receipt != "" {
		r, err := paywall.DecodeReceipt(req.Receipt)
		if err == nil {
			invoice := ""
			if offer != nil {
				invoice = offer.Invoice
			}
			err = paywall.CheckCallReceipt(ctx, d.keys, r, chainID, *e, invoice)
		}
		if err != nil {
			return nil, nil, refuse(http.StatusBadRequest, "bad_receipt", "receipt isn't the seller's signed receipt for the call paid by escrow %d: %v", id, err)
		}
		buyerReceipt = r
	}

	// Where the seller's record is: the URL its signed offer names, then
	// its listed services whose manifest names this arbiter. Never a URL
	// the requester merely states.
	var urls []string
	var listed *directory.Listing
	if offer != nil && offer.CallURL != "" {
		if u, err := paywall.CallRecordURL(strings.TrimSuffix(offer.CallURL, paywall.CallPathPrefix), offer.CallURL, id); err == nil {
			urls = append(urls, u)
		}
	}
	listings, lerr := d.listings(ctx)
	for i := range listings {
		l := &listings[i]
		m := l.Manifest.Escrow
		if l.Manifest.PayTo != e.Payee || m == nil || !contains(m.Arbiters, me) {
			continue
		}
		if listed == nil {
			listed = l
		}
		if u, err := paywall.CallRecordURL(l.URL, m.CallURL, id); err == nil && !contains(urls, u) {
			urls = append(urls, u)
		}
	}

	var view *paywall.CallView
	var service string
	unreachable := len(urls) == 0
	for _, u := range urls {
		rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		v, err := d.read(rctx, u, e.Payee, id)
		cancel()
		if err != nil {
			unreachable = true
			continue
		}
		if v != nil && v.EscrowID == id && v.PayTo == e.Payee {
			view, service = v, u
			break
		}
	}
	var sellerReceipt *paywall.Receipt
	if view != nil && view.Receipt != "" {
		if r, err := paywall.DecodeReceipt(view.Receipt); err == nil && paywall.CheckCallReceipt(ctx, d.keys, r, chainID, *e, view.Invoice) == nil {
			sellerReceipt = r
		}
	}

	// Did the seller agree to this arbiter?
	consent := ""
	switch {
	case sellerReceipt != nil || buyerReceipt != nil:
		consent = consentReceipt
	case offer != nil && contains(offer.Arbiters, me) && offerTied(offer, e.Terms, req):
		consent = consentOffer
	case listed != nil:
		consent = consentListing
	}
	if consent == "" {
		if lerr != nil {
			return nil, nil, refuse(http.StatusServiceUnavailable, "directory_unavailable", "couldn't read the service directory from the chain (%v), and nothing signed by the seller shows it accepts this arbiter; ask again later", lerr)
		}
		return nil, nil, refuse(http.StatusConflict, "call_unchecked",
			"nothing shows that the seller (%s) agreed to this arbiter for escrow %d: it has no listed service whose manifest names %s for escrowed calls, and the request carries neither its signed receipt for this escrow nor its signed offer for this escrow's invoice (offer, with method and requestHash). The arbiter rules only on calls the seller took on",
			e.Payee, id, me)
	}

	// A listing alone is consent only where the seller's own record
	// holds this escrow's call: otherwise anyone could open an escrow to
	// a listed seller and have a refund put on its record.
	if consent == consentListing && view == nil {
		return nil, nil, refuse(http.StatusConflict, "call_unchecked",
			"the seller (%s) lists this arbiter, but its service has no record of a call paid by escrow %d (or can't be read), and the request carries nothing the seller signed for this escrow. Send its signed offer for the escrow's invoice (offer, with method and requestHash: the 402's extra.signedOffer) or its receipt. The arbiter rules only on calls the seller took on",
			e.Payee, id)
	}

	// A call still being served: the paywall writes the record before it
	// asks its upstream, and the response and receipt may yet come. It
	// has as long as a paywall serves one request for, counted from this
	// arbiter's first sight of it (the record's own time is the seller's
	// word).
	if view != nil && view.Serving != 0 {
		wait := s.store.evidenceWait(key)
		now := s.now()
		if !dry {
			// With where the record is read again: should the seller
			// drop out now, the arbiter's own reads see it through the
			// grace (probeWaits).
			var err error
			if wait, err = s.store.servingSeen(key, callWait{URLs: urls, Payee: e.Payee, ID: id}, now); err != nil {
				return nil, nil, refuse(http.StatusServiceUnavailable, "state_unavailable", "this arbiter couldn't record the request; ask again later")
			}
		}
		first := now
		if wait != nil && wait.Serving != "" {
			first = wait.servingSince()
		}
		if until := first.Add(paywall.PaidRequestTimeout + servingSlack); now.Before(until) {
			return nil, nil, &refusal{HTTP: http.StatusServiceUnavailable, Code: "evidence_unavailable", Retry: until.UTC().Format(time.RFC3339),
				Message: fmt.Sprintf("the seller's service says the call paid by escrow %d is being served right now: its response and receipt may still come. Ask again once it has answered, or at %s: a call still unanswered then is ruled on as it stands", id, until.UTC().Format(time.RFC3339))}
		}
	}

	// A seller whose record can't be read gets a while to come back: its
	// record may hold a later receipt than the buyer's. The arbiter reads
	// it again through the grace (probeWaits), and one read that works
	// ends the wait: only a seller unreachable across the grace is ruled
	// on without its record. The grace starts at the first read that
	// failed, not at an earlier ask that found the call being served.
	if view == nil && unreachable {
		wait := s.store.evidenceWait(key)
		now := s.now()
		every := d.grace / waitProbes
		if !dry {
			var err error
			if wait, err = s.store.failedRead(key, callWait{URLs: urls, Payee: e.Payee, ID: id}, now, every); err != nil {
				return nil, nil, refuse(http.StatusServiceUnavailable, "state_unavailable", "this arbiter couldn't record the request; ask again later")
			}
		} else if wait == nil || wait.Failed == 0 {
			wait = &callWait{First: now.UTC().Format(time.RFC3339), Failed: 1}
		}
		until := wait.first().Add(d.grace)
		if now.Before(until) || (len(urls) > 0 && wait.Failed < minFailedReads) {
			if !now.Before(until) {
				until = now.Add(every)
			}
			return nil, nil, &refusal{HTTP: http.StatusServiceUnavailable, Code: "evidence_unavailable", Retry: until.UTC().Format(time.RFC3339),
				Message: fmt.Sprintf("the seller's record of the call paid by escrow %d can't be read right now. It has until %s to answer; ask again then, and if it stayed unreachable the call is ruled on without it", id, until.UTC().Format(time.RFC3339))}
		}
	} else if !dry && (view == nil || view.Serving == 0) {
		// The seller's service answered: any unreachable window is over.
		s.store.sellerReached(key, s.now())
	}

	r := &Ruling{
		Version: rulingVersion, ChainID: chainID, Arbiter: me, JobID: key, EscrowID: id,
		Buyer: e.Payer, Seller: e.Payee, Amount: e.Amount.String(),
	}
	c := &CallRuling{Terms: e.Terms, Service: service, Consent: consent, Record: "read"}
	r.Call = c
	switch {
	case view != nil:
	case unreachable:
		c.Record = "unreachable"
	default:
		c.Record = "none"
	}
	decided := func(method, verdict, format string, args ...any) (*Ruling, *callAnswer, error) {
		r.Method, r.Verdict, r.Reasons = method, verdict, fmt.Sprintf(format, args...)
		r.DecidedAt = s.now().UTC().Format(time.RFC3339)
		return r, nil, nil
	}

	// The receipt ruled on is the buyer's copy: what the buyer got. The
	// seller's record replaces it only where the buyer's copy is of a
	// try that wasn't served and the record holds a later one (the retry
	// on the same escrow). A seller can sign another receipt for an
	// escrow at any time; a later one never displaces a served response
	// the buyer holds the receipt of.
	receipt, header, from := sellerReceipt, "", "seller"
	if view != nil {
		header = view.Receipt
	}
	//
	// A receipt's time is in whole seconds, and a try that wasn't served
	// can be followed by the served one within the same second (a buyer
	// can provoke the refusal and retry at once). On a tie the record's
	// receipt is the later try: an unserved try frees the escrow for
	// another, a served one ends it.
	if buyerReceipt != nil && (receipt == nil || !paywall.Unserved(buyerReceipt.Status) || buyerReceipt.At > receipt.At) {
		receipt, header, from = buyerReceipt, req.Receipt, "buyer"
	}

	// A claim, if one is made, is the buyer's alone.
	claimed := false
	checkClaim := func() error {
		if req.Claim == "" || claimed {
			return nil
		}
		if err := paywall.VerifyCallClaim(ctx, d.keys, req.Auth, chainID, me, id, e.Payer, req.Claim, req.Detail, s.now()); err != nil {
			return refuse(http.StatusForbidden, "not_buyer", "a claim about a call is the buyer's to make, signed with the key of the escrow's payer (%s): %v", e.Payer, err)
		}
		c.Claim, c.ClaimSha = req.Claim, paywall.HashHex([]byte(req.Detail))
		var claim paywall.CallClaim
		if paywall.DecodeHeader(req.Auth, &claim) == nil {
			c.ClaimProof = claim.Signature
		}
		claimed = true
		return nil
	}

	if receipt == nil {
		switch c.Record {
		case "read":
			return decided(methodNoReceipt, verdictRefund, "The seller's record of this call holds no receipt signed for escrow %d, and the buyer has none: nothing signed shows the call was answered.", id)
		case "none":
			return decided(methodNoReceipt, verdictRefund, "The seller's service has no record of a call paid by escrow %d, and no receipt signed for it exists: the call was never answered.", id)
		}
		// The seller's record can't be read, so nothing shows whether
		// the call was answered. As with a receipt in hand, that refunds
		// nothing without the buyer's own claim: the buyer may hold the
		// response, and anyone with the offer can ask for a ruling.
		if err := checkClaim(); err != nil {
			return nil, nil, err
		}
		if req.Claim == "" {
			return nil, nil, refuse(http.StatusConflict, "no_grounds",
				"the seller's record of the call paid by escrow %d can't be read, and no receipt for it was sent. That alone refunds nothing: the buyer may claim %q or %q, signed (auth); otherwise the escrow pays the seller at its deadline",
				id, paywall.ClaimNothing, paywall.ClaimBad)
		}
		return decided(methodNoReceipt, verdictRefund, "The seller's record could not be read for %s, no receipt signed for escrow %d exists, and the buyer says the call wasn't answered as sold: nothing shows that it was.", d.grace, id)
	}
	c.Receipt, c.ReceiptHash, c.ReceiptFrom = header, paywall.ReceiptHeaderHash(header), from
	c.Status, c.Method, c.Path, c.RequestHash, c.ResponseHash = receipt.Status, receipt.Method, receipt.Path, receipt.RequestHash, receipt.ResponseHash

	// The same test the paywall uses to free the escrow for another try.
	if paywall.Unserved(receipt.Status) {
		if receipt.Status >= 500 {
			return decided(methodServerError, verdictRefund, "The seller's own signed receipt says it answered this call with HTTP %d: a server error is not what was sold.", receipt.Status)
		}
		return decided(methodRefused, verdictRefund, "The seller's own signed receipt says it answered this call with HTTP %d: the buyer was refused, not served.", receipt.Status)
	}

	if err := checkClaim(); err != nil {
		return nil, nil, err
	}

	// The seller signed that it served this call, and its record can't
	// be read. Without the buyer's own claim that is no ground: the
	// buyer may hold the response, and anyone can ask for a ruling.
	if view == nil && req.Claim == "" {
		return nil, nil, refuse(http.StatusConflict, "no_grounds",
			"the seller signed a receipt for this call (HTTP %d), and its record of the call %s. That alone refunds nothing: the buyer may claim %q or %q, signed (auth); otherwise the escrow pays the seller at its deadline",
			receipt.Status, map[string]string{"none": "is gone", "unreachable": "can't be read"}[c.Record], paywall.ClaimNothing, paywall.ClaimBad)
	}

	var body []byte
	if view != nil && view.Response != nil {
		b, err := base64.StdEncoding.DecodeString(*view.Response)
		if err == nil {
			body = b
			c.StoredHash = paywall.HashHex(b)
			r.DeliveryHash = c.StoredHash
		}
	}
	if view == nil || view.Response == nil || receipt.ResponseHash == "" {
		return decided(methodNoResponse, verdictRefund, "The seller signed a receipt for this call (HTTP %d) but can't show the response it answered with: its record %s. A seller keeps each escrowed call's response until the escrow settles.",
			receipt.Status, map[string]string{"read": "no longer holds it", "none": "of this call is gone", "unreachable": "could not be read for " + d.grace.String()}[c.Record])
	}
	if c.StoredHash != receipt.ResponseHash {
		return decided(methodHashMismatch, verdictRefund, "The response in the seller's record (sha256 %s) is not the one its signed receipt commits to (%s).", c.StoredHash, receipt.ResponseHash)
	}

	// The seller's signed offer for this very call (its invoice is in
	// the escrow's terms) may promise what the answer would be: not
	// empty, these fields, no older than a bound. The response the seller
	// itself shows, held to that at the time its receipt was signed, is
	// arithmetic: no claim and no model. A seller's own paywall refuses
	// to serve such an answer, so this is for one that didn't.
	if offer != nil && offer.Answer != nil && paywall.CallTerms(offer.Invoice, receipt.Method, receipt.RequestHash) == e.Terms {
		// The receipt's time is in whole seconds and was taken a moment
		// after the paywall's own check: broken means broken on both
		// sides of it.
		if b := offer.Answer.BrokenAround(receipt.Status, body, time.Unix(receipt.At, 0), promiseTimeSlack); b != nil {
			return decided(methodPromiseBroken, verdictRefund, "The seller's signed offer for this call promised what the answer would be, and the response its receipt commits to breaks that promise: %s. A call answered against the seller's own promise counts as not served.", b.Detail)
		}
	}

	// The seller shows a response that matches its receipt. From here a
	// ruling needs the buyer's own claim.
	if req.Claim == "" {
		return nil, nil, refuse(http.StatusConflict, "no_grounds",
			"the seller signed a receipt for this call (HTTP %d) and shows the response it commits to, so nothing is refunded on the record alone. The buyer may claim %q or %q, signed (auth); otherwise the escrow pays the seller at its deadline",
			receipt.Status, paywall.ClaimNothing, paywall.ClaimBad)
	}

	// Is the receipt pinned to when the call was served? The seller's
	// record is its own word: it could have been written after the claim.
	switch {
	case buyerReceipt != nil && buyerReceipt.Signature == receipt.Signature:
		c.Pinned = pinnedByBuyer
	case from == "seller" && view.Notarization != nil && view.Notarization.Hash == c.ReceiptHash:
		res := d.notarized(*view.Notarization)
		at, terr := time.Parse(time.RFC3339, res.Time)
		if res.Valid && terr == nil && !at.After(time.Unix(receipt.At, 0).Add(d.notarizeWithin)) {
			c.Pinned, c.Notarized, c.NotaryTime = pinnedByNotary, view.Notarization, res.Time
		}
	}
	if c.Pinned == "" {
		return decided(methodUnpinned, verdictRefund,
			"The seller shows a receipt and a response for this call, but nothing shows they existed when the call was served: the receipt's hash was not notarized within %s of its signing, and the buyer holds no copy of it. A record only its writer vouches for can't answer the buyer's claim.", d.notarizeWithin)
	}
	pinned := map[string]string{
		pinnedByNotary: "the receipt's hash was notarized on chain at " + c.NotaryTime,
		pinnedByBuyer:  "the buyer holds the same signed receipt",
	}[c.Pinned]

	if req.Claim == paywall.ClaimNothing {
		ans := &callAnswer{ContentType: view.ContentType}
		if len(body) <= maxHandedOver {
			ans.Response = base64.StdEncoding.EncodeToString(body)
		} else {
			ans.Note = fmt.Sprintf("the response is %d bytes, more than is handed over here: read it from %s with the buyer's signed request", len(body), service)
		}
		r.Method, r.Verdict = methodDelivered, verdictRelease
		r.Reasons = fmt.Sprintf("The buyer says no response arrived. The seller answered HTTP %d and kept the response its signed receipt commits to, and %s. The response is handed to the buyer with this ruling.", receipt.Status, pinned)
		r.DecidedAt = s.now().UTC().Format(time.RFC3339)
		return r, ans, nil
	}

	// The response isn't what the service sells, the buyer says: judgment.
	if s.judge == nil {
		return nil, nil, refuse(http.StatusConflict, "judge_off", "this arbiter makes no judgments right now, only the rulings a call's record decides")
	}
	if len(body) > s.maxJudgeBytes {
		return nil, nil, refuse(http.StatusConflict, "too_long", "the response is %d bytes; this arbiter judges responses up to %d", len(body), s.maxJudgeBytes)
	}
	if req.Request != "" && paywall.HashHex([]byte(req.Request)) != receipt.RequestHash {
		return nil, nil, refuse(http.StatusBadRequest, "bad_request", "request isn't the body the receipt commits to (requestHash %s); leave it out or send the body as it was sent", receipt.RequestHash)
	}
	cc := callCase{Method: receipt.Method, Path: receipt.Path, Request: req.Request, Status: receipt.Status, ContentType: view.ContentType, Response: body, Complaint: req.Detail}
	if listed != nil {
		cc.Service, cc.Description = listed.Manifest.Name, listed.Manifest.Description
	}
	j, err := s.askModel(ctx, key, fmt.Sprintf("the call paid by escrow %d", id), dry, func(jctx context.Context) (Judgment, error) {
		if cj, ok := s.judge.(callJudge); ok {
			return cj.JudgeCall(jctx, cc)
		}
		return s.judge.Judge(jctx, cc.asSpec(), body)
	})
	if err != nil {
		return nil, nil, err
	}
	if j == nil { // dry
		r.Method = methodModel
		return r, nil, nil
	}
	r.Method, r.Model, r.Findings, r.Verdict, r.Reasons = methodModel, j.Model, j.Findings, j.Verdict, j.Reasons
	r.DecidedAt = s.now().UTC().Format(time.RFC3339)
	return r, nil, nil
}

// probeWaits reads again the record of every call waiting on an
// unreachable seller. A read that works (the record, or the service's own
// "no such call") ends the wait, so the grace starts over if the seller
// drops out again; one that fails is counted. main runs it through each
// grace (waitProbes times).
func (s *service) probeWaits(ctx context.Context) {
	d := s.calls
	if d == nil {
		return
	}
	for key, w := range s.store.waiting() {
		if len(w.URLs) == 0 || ctx.Err() != nil {
			continue // nowhere to read
		}
		reached, serving := false, false
		for _, u := range w.URLs {
			rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			v, err := d.read(rctx, u, w.Payee, w.ID)
			cancel()
			if err == nil {
				reached, serving = true, v != nil && v.Serving != 0
				break
			}
		}
		at := callWait{URLs: w.URLs, Payee: w.Payee, ID: w.ID}
		switch {
		case !reached:
			// Counted, or, for a call that was being served when last
			// seen, the start of its unreachable window.
			_, _ = s.store.failedRead(key, at, s.now(), d.grace/waitProbes)
		case serving:
			// Still being served: the first sight of that stays.
			_, _ = s.store.servingSeen(key, at, s.now())
		default:
			s.store.sellerReached(key, s.now())
		}
	}
}

// runProbes calls probeWaits until ctx ends.
func (s *service) runProbes(ctx context.Context) {
	if s.calls == nil || s.calls.grace <= 0 {
		return
	}
	t := time.NewTicker(s.calls.grace / waitProbes)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.probeWaits(ctx)
		}
	}
}

// offerTied reports whether a signed offer is for this escrow: the
// escrow's terms commit to the offer's invoice and one request, which
// the requester names.
func offerTied(o *paywall.SignedEscrowOffer, terms string, req callRequest) bool {
	hash := strings.ToLower(strings.TrimSpace(req.RequestHash))
	if hash == "" {
		hash = paywall.HashHex([]byte(req.Request))
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	return paywall.CallTerms(o.Invoice, method, hash) == terms
}
