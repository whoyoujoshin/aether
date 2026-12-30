package paywall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/wallet"
)

// Receipts: with Config.Receipts set, every paid response carries a
// signed receipt (X-PAYMENT-RECEIPT, base64 JSON) saying who paid what
// for which request, and what came back: the status and a hash of the
// body. The buyer can show it to its owner, or to anyone, to prove what
// it bought -- and what it got for the money.
//
// Receipts are signed by the payee account's own key, or by another key
// the payee delegated receipts to (ReceiptDelegation), so the payee's
// key can stay offline. Either way anyone can check one against the
// payee's address alone: no manifest or server needs to be trusted.

// HeaderReceipt carries a paid response's receipt.
const HeaderReceipt = "X-PAYMENT-RECEIPT"

const (
	receiptDomain    = "aether-x402-receipt/v1\n"
	delegationDomain = "aether-x402-receipt-delegation/v1\n"
	// maxReceiptBody is the most of a response a receipt hashes; a
	// bigger (or streamed) response gets a receipt without ResponseHash.
	maxReceiptBody = 4 << 20
)

// Receipt is a seller's signed statement about one paid response.
type Receipt struct {
	X402Version int    `json:"x402Version"`
	Network     string `json:"network"`
	PayTo       string `json:"payTo"`
	Payer       string `json:"payer"`
	Scheme      string `json:"scheme"`
	// Payment is the transaction hash (aether-memo), the request ID
	// (aether-prepaid) or the escrow id (aether-escrow) that paid.
	Payment string `json:"payment"`
	// Amount is what the response cost: a bare number of uaeth for an
	// AETH price (as receipts always were), or the amount followed by
	// the denom for any other asset, e.g. 50000ibc/... (ReceiptAmount).
	Amount      string `json:"amount"`
	Method      string `json:"method"`
	Host        string `json:"host"`
	Path        string `json:"path"`
	RequestHash string `json:"requestHash"` // hex SHA-256 of the request body
	Status      int    `json:"status"`
	// ResponseHash is the hex SHA-256 of the response body, or empty if
	// the response was too big or streamed to hash.
	ResponseHash string             `json:"responseHash,omitempty"`
	At           int64              `json:"at"`     // unix seconds
	Signer       string             `json:"signer"` // base64 ML-DSA-44 public key
	Delegation   *ReceiptDelegation `json:"delegation,omitempty"`
	Signature    string             `json:"signature"` // base64, over ReceiptSigningMessage
}

// ReceiptDelegation lets Signer (an address) sign receipts for PayTo
// until Expires. It is signed with the payee's key.
type ReceiptDelegation struct {
	PayTo       string `json:"payTo"`
	Signer      string `json:"signer"`  // address of the receipt key
	Expires     int64  `json:"expires"` // unix seconds
	PayToPubKey string `json:"payToPubKey"`
	Signature   string `json:"signature"` // base64, over DelegationSigningMessage
}

// ReceiptAmount is how a receipt states amount of denom.
func ReceiptAmount(amount math.Int, denom string) string {
	if denom == "" || denom == Asset {
		return amount.String()
	}
	return amount.String() + denom
}

// ReceiptSigningMessage is the exact byte string a receipt's signer signs.
func ReceiptSigningMessage(r Receipt) []byte {
	return lines(receiptDomain, r.Network, r.PayTo, r.Payer, r.Scheme, r.Payment, r.Amount, r.Method, r.Host, r.Path,
		r.RequestHash, strconv.Itoa(r.Status), r.ResponseHash, strconv.FormatInt(r.At, 10))
}

// DelegationSigningMessage is the exact byte string a payee signs to
// delegate receipts.
func DelegationSigningMessage(payTo, signer string, expires int64) []byte {
	return lines(delegationDomain, payTo, signer, strconv.FormatInt(expires, 10))
}

func lines(domain string, fields ...string) []byte {
	var b strings.Builder
	b.WriteString(domain)
	for _, f := range fields {
		b.WriteString(f)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// NewReceiptDelegation signs, with the payee's key, a delegation of
// receipts to the account signer until expires, and checks the
// signature. Whether the key signs for payTo is the verifier's to check
// (Receipt.VerifyWith).
func NewReceiptDelegation(payTo, signer string, expires int64, sign Signer) (*ReceiptDelegation, error) {
	sig, pub, err := sign(DelegationSigningMessage(payTo, signer, expires))
	if err != nil {
		return nil, err
	}
	d := &ReceiptDelegation{PayTo: payTo, Signer: signer, Expires: expires,
		PayToPubKey: base64.StdEncoding.EncodeToString(pub), Signature: base64.StdEncoding.EncodeToString(sig)}
	if _, err := d.signedByPayToPubKey(); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *ReceiptDelegation) signedByPayToPubKey() (*mldsa.PubKey, error) {
	pub, err := decodePubKey(d.PayToPubKey)
	if err != nil {
		return nil, fmt.Errorf("delegation: %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(d.Signature)
	if err != nil || !pub.VerifySignature(DelegationSigningMessage(d.PayTo, d.Signer, d.Expires), sig) {
		return nil, errors.New("delegation: bad signature")
	}
	return pub, nil
}

func (d *ReceiptDelegation) verify(ctx context.Context, keys wallet.AccountKeys) error {
	pub, err := d.signedByPayToPubKey()
	if err != nil {
		return err
	}
	if ok, err := wallet.SignsFor(ctx, keys, d.PayTo, pub.Key); err != nil {
		return fmt.Errorf("delegation: reading the payee's key: %w", err)
	} else if !ok {
		return errors.New("delegation: not signed by the payee's key")
	}
	return nil
}

// wellFormed rejects what would make the signed lines ambiguous: a field
// with a line break could shift the lines after it into other fields.
func (r *Receipt) wellFormed() error {
	for _, f := range []string{r.Network, r.PayTo, r.Payer, r.Scheme, r.Payment, r.Amount, r.Method, r.Host, r.Path} {
		if strings.ContainsAny(f, "\r\n") {
			return errors.New("receipt: a field contains a line break")
		}
	}
	if !isHexHash(r.RequestHash) || (r.ResponseHash != "" && !isHexHash(r.ResponseHash)) {
		return errors.New("receipt: hashes must be hex SHA-256")
	}
	return nil
}

func isHexHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

// Verify checks that the receipt was signed by a key hashing to its
// payee's address (directly or by delegation): VerifyWith with no chain
// access.
func (r *Receipt) Verify() error { return r.VerifyWith(context.Background(), nil) }

// VerifyWith checks that the receipt was signed by the key that signs for
// its payee (wallet.SignsFor), directly or by a delegation that key
// signed. The delegated receipt key itself is named by its own address.
// It says nothing about whether the receipt matches a request: see
// CheckReceipt.
func (r *Receipt) VerifyWith(ctx context.Context, keys wallet.AccountKeys) error {
	if r.X402Version != X402Version {
		return fmt.Errorf("receipt: unsupported x402Version %d", r.X402Version)
	}
	if err := r.wellFormed(); err != nil {
		return err
	}
	pub, err := decodePubKey(r.Signer)
	if err != nil {
		return fmt.Errorf("receipt: %w", err)
	}
	direct, err := wallet.SignsFor(ctx, keys, r.PayTo, pub.Key)
	if err != nil {
		return fmt.Errorf("receipt: reading the payee's key: %w", err)
	}
	if !direct {
		signer := addressOf(pub)
		d := r.Delegation
		if d == nil {
			return errors.New("receipt: signed by a key that isn't the payee's, with no delegation")
		}
		if d.PayTo != r.PayTo || d.Signer != signer {
			return errors.New("receipt: the delegation is for another payee or key")
		}
		if err := d.verify(ctx, keys); err != nil {
			return fmt.Errorf("receipt: %w", err)
		}
		if r.At > d.Expires {
			return errors.New("receipt: signed after its delegation expired")
		}
	}
	sig, err := base64.StdEncoding.DecodeString(r.Signature)
	if err != nil || !pub.VerifySignature(ReceiptSigningMessage(*r), sig) {
		return errors.New("receipt: bad signature")
	}
	return nil
}

// ReceiptExpectation is what a buyer knows about its own purchase.
type ReceiptExpectation struct {
	Network, PayTo, Payer, Scheme, Payment, Amount, Method, Host, Path string
	RequestBody, ResponseBody                                          []byte
	Status                                                             int
	// ResponseUnknown skips the response hash (the buyer didn't keep
	// the whole body).
	ResponseUnknown bool
}

// CheckReceipt verifies r and that it describes exactly this purchase.
func CheckReceipt(r *Receipt, want ReceiptExpectation) error {
	return CheckReceiptWith(context.Background(), nil, r, want)
}

// CheckReceiptWith is CheckReceipt with the payee's key read from the
// chain (Receipt.VerifyWith).
func CheckReceiptWith(ctx context.Context, keys wallet.AccountKeys, r *Receipt, want ReceiptExpectation) error {
	if err := r.VerifyWith(ctx, keys); err != nil {
		return err
	}
	req, resp := sha256.Sum256(want.RequestBody), sha256.Sum256(want.ResponseBody)
	for _, c := range []struct{ name, got, want string }{
		{"network", r.Network, want.Network}, {"payTo", r.PayTo, want.PayTo}, {"payer", r.Payer, want.Payer},
		{"scheme", r.Scheme, want.Scheme}, {"payment", strings.ToUpper(r.Payment), strings.ToUpper(want.Payment)},
		{"amount", r.Amount, want.Amount}, {"method", r.Method, want.Method}, {"host", r.Host, want.Host},
		{"path", r.Path, want.Path}, {"requestHash", r.RequestHash, hex.EncodeToString(req[:])},
		{"status", strconv.Itoa(r.Status), strconv.Itoa(want.Status)},
	} {
		if c.got != c.want {
			return fmt.Errorf("receipt: %s is %q, not %q", c.name, c.got, c.want)
		}
	}
	if r.ResponseHash != "" && !want.ResponseUnknown && r.ResponseHash != hex.EncodeToString(resp[:]) {
		return errors.New("receipt: responseHash doesn't match the response received")
	}
	return nil
}

// DecodeReceipt reads an X-PAYMENT-RECEIPT header value.
func DecodeReceipt(header string) (*Receipt, error) {
	var r Receipt
	if err := DecodeHeader(header, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

func decodePubKey(s string) (*mldsa.PubKey, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != mldsa.PubKeySize {
		return nil, errors.New("not a base64 ML-DSA-44 public key")
	}
	return &mldsa.PubKey{Key: b}, nil
}

func addressOf(pub *mldsa.PubKey) string { return sdk.AccAddress(pub.Address()).String() }

// ReceiptConfig signs receipts. Sign must sign with the payee's key, or
// with the key Delegation names.
type ReceiptConfig struct {
	Sign       Signer
	Delegation *ReceiptDelegation
}

// checkReceiptConfig makes sure receipts will verify, by signing a probe.
func checkReceiptConfig(c *ReceiptConfig, payTo string, now int64, keys wallet.AccountKeys) error {
	empty := sha256.Sum256(nil)
	probe := Receipt{X402Version: X402Version, PayTo: payTo, RequestHash: hex.EncodeToString(empty[:]), At: now, Delegation: c.Delegation}
	sig, pub, err := c.Sign(ReceiptSigningMessage(probe))
	if err != nil {
		return err
	}
	probe.Signer, probe.Signature = base64.StdEncoding.EncodeToString(pub), base64.StdEncoding.EncodeToString(sig)
	return probe.VerifyWith(context.Background(), keys)
}

// paidRequest is what a receipt says about the request and payment.
type paidRequest struct {
	scheme, payer, payment string
	network                string // CAIP-2 when the payment isn't on the paywall's Aether network
	body                   []byte // nil: too big to hash
	// hold: the response is never streamed. One too big to hold (or an
	// endless stream) is replaced by a 502: an escrowed call's response
	// must be one the receipt hashes and the call store keeps.
	hold bool
}

// readForReceipt buffers r's body (up to maxSignedBody) for its hash,
// leaving r.Body readable. It returns nil if the body is bigger.
func readForReceipt(r *http.Request) []byte {
	if r.Body == nil || r.Body == http.NoBody {
		return []byte{}
	}
	orig := r.Body
	buf, err := io.ReadAll(io.LimitReader(orig, maxSignedBody+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(buf), orig), orig}
	if err != nil || len(buf) > maxSignedBody {
		return nil
	}
	return buf
}

// receiptWriter holds a paid response until it's complete, so its
// receipt (a header) can cover the body. A response bigger than
// maxReceiptBody, or an event stream the handler flushes, streams
// instead, with a receipt that has no ResponseHash.
type receiptWriter struct {
	w         http.ResponseWriter
	receipt   func(status int, body []byte, hashed bool) string
	after     func(status int)
	status    int
	buf       bytes.Buffer
	streaming bool
	// hold never streams: past maxReceiptBody the response is dropped
	// (tooBig) and finish answers 502 in its place.
	hold, tooBig bool
	// check, if set, holds a complete response to the seller's answer
	// promise; a broken one (broken) is answered 502 in its place.
	check  func(status int, body []byte) *PromiseBroken
	broken *PromiseBroken
	// keep, if set, is given a complete response that was served, before
	// its headers go out (retrieve.go).
	keep func(status int, body []byte, receipt string)
}

func (rw *receiptWriter) Header() http.Header { return rw.w.Header() }

func (rw *receiptWriter) WriteHeader(code int) {
	if rw.status == 0 {
		rw.status = code
	}
}

func (rw *receiptWriter) Write(b []byte) (int, error) {
	if rw.status == 0 {
		rw.status = http.StatusOK
	}
	if rw.streaming {
		return rw.w.Write(b)
	}
	if rw.tooBig {
		return len(b), nil
	}
	if rw.buf.Len()+len(b) > maxReceiptBody {
		if rw.hold {
			rw.tooBig = true
			rw.buf.Reset()
			return len(b), nil
		}
		rw.stream()
		return rw.w.Write(b)
	}
	return rw.buf.Write(b)
}

func (rw *receiptWriter) Flush() {
	if rw.status == 0 {
		rw.status = http.StatusOK
	}
	// httputil.ReverseProxy flushes after every write when the upstream
	// sends no Content-Length; only a real stream needs its bytes now.
	if rw.hold {
		return
	}
	if !rw.streaming && !strings.HasPrefix(rw.w.Header().Get("Content-Type"), "text/event-stream") {
		return
	}
	rw.stream()
	if f, ok := rw.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (rw *receiptWriter) stream() {
	if rw.streaming {
		return
	}
	rw.streaming = true
	if h := rw.receipt(rw.status, nil, false); h != "" {
		rw.w.Header().Set(HeaderReceipt, h)
	}
	if rw.after != nil {
		rw.after(rw.status)
	}
	rw.w.WriteHeader(rw.status)
	_, _ = rw.w.Write(rw.buf.Bytes())
	rw.buf.Reset()
}

// notEscrowableBody is what a buyer gets in place of a response too big
// to hold.
const notEscrowableBody = `{"error":"response_not_escrowable","message":"the upstream's response is larger than this service can hold whole (4 MiB) or is a stream, which an escrowed call or a service with an answer promise must do; nothing was served, and the payment (or escrow) may be presented again or refunded"}` + "\n"

// finish sends a held response with its receipt.
func (rw *receiptWriter) finish() {
	if rw.streaming {
		return
	}
	if rw.status == 0 {
		rw.status = http.StatusOK
	}
	if rw.tooBig {
		// Nothing of the upstream's answer goes out: the buyer gets a
		// failure the receipt states, which frees its payment.
		h := rw.w.Header()
		for _, k := range []string{"Content-Length", "Content-Encoding", "Etag", "Last-Modified"} {
			h.Del(k)
		}
		h.Set("Content-Type", "application/json")
		rw.status = http.StatusBadGateway
		rw.buf.WriteString(notEscrowableBody)
	} else if rw.check != nil {
		if rw.broken = rw.check(rw.status, rw.buf.Bytes()); rw.broken != nil {
			h := rw.w.Header()
			for _, k := range []string{"Content-Length", "Content-Encoding", "Etag", "Last-Modified"} {
				h.Del(k)
			}
			h.Set("Content-Type", "application/json")
			rw.status = http.StatusBadGateway
			rw.buf.Reset()
			rw.buf.Write(promiseBrokenBody(rw.broken))
		}
	}
	receipt := rw.receipt(rw.status, rw.buf.Bytes(), true)
	if receipt != "" {
		rw.w.Header().Set(HeaderReceipt, receipt)
	}
	if rw.keep != nil && !Unserved(rw.status) {
		rw.keep(rw.status, rw.buf.Bytes(), receipt)
	}
	if rw.after != nil {
		rw.after(rw.status)
	}
	rw.w.WriteHeader(rw.status)
	_, _ = rw.w.Write(rw.buf.Bytes())
}

// signReceipt builds the receipt header for a paid response ("" if it
// can't be signed: the response still goes out).
func (p *Paywall) signReceipt(r *http.Request, paid paidRequest, status int, body []byte, hashed bool) string {
	c := p.cfg.Receipts
	rec := Receipt{
		X402Version: X402Version, Network: p.cfg.Network, PayTo: p.cfg.PayTo, Payer: paid.payer, Scheme: paid.scheme,
		Payment: paid.payment, Amount: ReceiptAmount(p.cfg.Price, p.cfg.Asset.Denom), Method: r.Method, Host: r.Host, Path: r.URL.Path,
		Status: status, At: p.cfg.Now().Unix(), Delegation: c.Delegation,
	}
	if paid.body != nil {
		sum := sha256.Sum256(paid.body)
		rec.RequestHash = hex.EncodeToString(sum[:])
	}
	if hashed {
		sum := sha256.Sum256(body)
		rec.ResponseHash = hex.EncodeToString(sum[:])
	}
	if rec.RequestHash == "" || rec.wellFormed() != nil {
		return "" // e.g. a path with a line break: no receipt rather than an ambiguous one
	}
	sig, pub, err := c.Sign(ReceiptSigningMessage(rec))
	if err != nil {
		return ""
	}
	rec.Signer, rec.Signature = base64.StdEncoding.EncodeToString(pub), base64.StdEncoding.EncodeToString(sig)
	h, _ := EncodeHeader(rec)
	return h
}

// serveReceipted serves next, adding a receipt when receipts are on,
// and returns the response status.
func (p *Paywall) serveReceipted(w http.ResponseWriter, r *http.Request, next http.Handler, paid paidRequest) int {
	r, done := paidContext(r)
	defer done()
	if p.cfg.Promise != nil {
		// Held whole: the promise is checked before the first byte goes.
		// And read as it is: an upstream that compresses for the buyer
		// would hand the check bytes it can't read (a proxy's transport
		// still compresses on its own leg, and undoes it).
		paid.hold = true
		r.Header.Del("Accept-Encoding")
	}
	if p.cfg.Receipts == nil && !p.offerReceiptOn() && !paid.hold && p.cfg.Retrieval == nil {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		return rec.status
	}
	rw := &receiptWriter{w: w, hold: paid.hold, receipt: func(status int, body []byte, hashed bool) string {
		if p.cfg.Receipts == nil {
			return ""
		}
		return p.signReceipt(r, paid, status, body, hashed)
	}, after: func(status int) {
		p.attachOfferReceipt(w.Header(), r, paid, status)
	}}
	if c := p.cfg.Promise; c != nil {
		rw.check = func(status int, body []byte) *PromiseBroken { return c.CheckAnswer(status, body, p.cfg.Now()) }
	}
	if p.cfg.Retrieval != nil {
		rw.keep = func(status int, body []byte, receipt string) { p.keepPaid(w.Header(), r, paid, status, body, receipt) }
	}
	next.ServeHTTP(rw, r)
	rw.finish()
	if rw.broken != nil {
		log.Printf("paywall: the upstream's answer to %s %s paid by %s %s broke this service's promise (%s): answered 502 in its place, payment not used", r.Method, r.URL.Path, paid.scheme, paid.payment, rw.broken.Detail)
	}
	if rw.tooBig {
		log.Printf("paywall: the response to %s %s paid by %s %s was over %d bytes: answered 502 in its place. Don't offer escrowed calls for responses this large or for streams", r.Method, r.URL.Path, paid.scheme, paid.payment, maxReceiptBody)
	}
	return rw.status
}

// paidRequestTimeout bounds a paid request once its buyer can no longer
// end it by hanging up.
const paidRequestTimeout = 15 * time.Minute

// PaidRequestTimeout is the longest a paid request is served for: past
// it, a call record still marked as being served (CallRecord.Serving)
// is of a call that never finished.
const PaidRequestTimeout = paidRequestTimeout

// paidContext detaches a paid request from its client's connection: from
// here the upstream's own answer decides whether the payment was used. A
// buyer who hangs up while the upstream works would otherwise make the
// proxy answer 502 to nobody, which reads as "not served": the payment
// is released (or, on Base, never settled) although the upstream did its
// work, and for an upstream whose work is the product (a notarized hash,
// an arbiter's ruling) one payment, or none, buys any number of them.
func paidContext(r *http.Request) (*http.Request, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), paidRequestTimeout)
	return r.WithContext(ctx), cancel
}
