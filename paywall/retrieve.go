package paywall

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// Pay-once retrieval: a buyer that paid and lost the response (the
// connection dropped, its process died) reads it again instead of paying
// again.
//
// With Config.Retrieval the paywall keeps each paid response for 24
// hours, encrypted (AES-256-GCM under a key kept apart from the store),
// and serves it at PaidPathPrefix + the purchase ID to the buyer alone:
// the request must be signed now by the key of the account that paid
// (HeaderPaidAuth, the same shape as an escrowed call's signed read).
// The purchase ID is no secret and opens nothing by itself: it is a hash
// of public facts (who paid whom, with which payment), sent in a response
// header and computable by anyone who saw the payment on chain. Neither
// it nor any token stands in for the buyer's signature. Each signature
// is good once, within signedRequestWindow, and the store remembers the
// used ones on disk, so a restart doesn't make one good again.
//
// After 24 hours the entry is deleted (RunPaid) and never served.
//
// Kept: complete responses the buyer was served (not failures, which
// free the payment instead), up to maxReceiptBody, paid from an Aether
// account. A streamed or bigger response, and one paid on another
// network (USDC on Base: its payer has no Aether key to sign with), is
// not kept.

const (
	// PaidPathPrefix is where a paywall serves kept paid responses:
	// PaidPathPrefix + the purchase ID.
	PaidPathPrefix = "/x402/paid/"
	// HeaderPurchase carries a kept paid response's purchase ID.
	HeaderPurchase = "X-AETHER-PURCHASE"
	// HeaderPaidAuth carries the buyer's signed request to read a kept
	// paid response again (PaidAuth).
	HeaderPaidAuth = "X-AETHER-PAID-AUTH"
	// HeaderPaidStatus is the HTTP status the kept response was first
	// served with.
	HeaderPaidStatus = "X-AETHER-PAID-STATUS"

	purchaseDomain = "aether-x402-purchase/v1\n"
	paidReadDomain = "aether-x402-paid-read/v1\n"
	paidSealDomain = "aether-x402-paid-sealed/v1\n"

	// PaidResponseTTL is how long a paid response is kept.
	PaidResponseTTL = 24 * time.Hour
	// PaidKeySize is the store key's length: AES-256.
	PaidKeySize = 32
)

// Retrieval errors, in the JSON answer's "error".
const (
	ErrPaidAuthRequired = "auth_required"  // no valid signed request from an account
	ErrPaidAuthReplayed = "auth_replayed"  // this signature was used already: sign again
	ErrNoPurchase       = "no_purchase"    // nothing kept under that ID for the signer
	ErrPaidTooManyReads = "too_many_reads" // MaxPaidReads of this purchase within ten minutes
)

// PurchaseID names one paid response: the hex SHA-256 of the network,
// the payee, the scheme, the payer and the payment (a transaction hash,
// a request ID or an escrow id), a line each under a domain line. A
// buyer can compute it from what it paid.
func PurchaseID(network, payTo, scheme, payer, payment string) string {
	sum := sha256.Sum256(lines(purchaseDomain, network, payTo, scheme, payer, PurchasePayment(scheme, payment)))
	return hex.EncodeToString(sum[:])
}

// PurchasePayment is a payment as a purchase ID names it. Where the
// payment is a transaction hash (aether-memo, exact, upto) it is the
// hash as the paywall reads it: without the space around it (the
// AnswerSpace characters) and with a to z in upper case, so a buyer that
// holds the hash in lower case names the same purchase. A request ID or
// an escrow id is taken as it is.
func PurchasePayment(scheme, payment string) string {
	switch scheme {
	case Scheme, x402.SchemeExact, x402.SchemeUpto:
	default:
		return payment
	}
	b := []byte(strings.TrimFunc(payment, AnswerSpace))
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return string(b)
}

// PaidResponse is one kept paid response.
type PaidResponse struct {
	PurchaseID  string `json:"purchaseId"`
	Network     string `json:"network"`
	PayTo       string `json:"payTo"`
	Payer       string `json:"payer"`
	Scheme      string `json:"scheme"`
	Payment     string `json:"payment"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	Status      int    `json:"status"`
	ContentType string `json:"contentType,omitempty"`
	// ContentEncoding is the response's Content-Encoding, if the
	// upstream compressed it: the body is kept as it was sent.
	ContentEncoding string `json:"contentEncoding,omitempty"`
	// Receipt is the X-PAYMENT-RECEIPT header the response went out with.
	Receipt string `json:"receipt,omitempty"`
	At      int64  `json:"at"`
	Expires int64  `json:"expires"`
	Body    []byte `json:"-"`
}

// PaidStore keeps paid responses in a directory, one sealed file each:
// <purchase id>.paid. Paywalls paid to the same address may share one
// (with the same key).
type PaidStore struct {
	dir  string
	aead cipher.AEAD
	mu   sync.Mutex
	// max bounds the kept responses' total size on disk; held is this
	// process's count of it, taken from the directory when the store is
	// opened and at every Sweep (other paywalls may share the store).
	max, held int64
}

// DefaultPaidStoreBytes is the most a paid-responses store holds unless
// SetMaxBytes says otherwise.
const DefaultPaidStoreBytes = 1 << 30

// ErrPaidStoreFull is Put's answer when keeping a response would take
// the store past its size limit. The response is served all the same;
// it just isn't kept.
var ErrPaidStoreFull = errors.New("paywall: the paid-responses store is full")

// SetMaxBytes sets the most the store's kept responses may take on disk
// (DefaultPaidStoreBytes if n is zero or less).
func (s *PaidStore) SetMaxBytes(n int64) {
	if n <= 0 {
		n = DefaultPaidStoreBytes
	}
	s.mu.Lock()
	s.max = n
	s.mu.Unlock()
}

// measure counts the kept responses' bytes from the directory.
func (s *PaidStore) measure() {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	var total int64
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".paid") {
			continue
		}
		if info, err := e.Info(); err == nil {
			total += info.Size()
		}
	}
	s.mu.Lock()
	s.held = total
	s.mu.Unlock()
}

// LoadOrCreatePaidKey reads the store key at path, making a random one
// (0600) if the file isn't there. Keep it apart from the store's
// directory, and off its backups: whoever holds both reads every kept
// response.
func LoadOrCreatePaidKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		key, derr := hex.DecodeString(strings.TrimSpace(string(b)))
		if derr != nil || len(key) != PaidKeySize {
			return nil, fmt.Errorf("%s is not a paid-responses key (%d bytes, hex)", path, PaidKeySize)
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, PaidKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.WriteString(hex.EncodeToString(key) + "\n"); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, err
	}
	return key, f.Close()
}

// OpenPaidStore opens (creating if needed) a store sealed under key.
func OpenPaidStore(dir string, key []byte) (*PaidStore, error) {
	if dir == "" {
		return nil, errors.New("paywall: empty paid-responses directory")
	}
	if len(key) != PaidKeySize {
		return nil, fmt.Errorf("paywall: the paid-responses key must be %d bytes", PaidKeySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &PaidStore{dir: dir, aead: aead, max: DefaultPaidStoreBytes}
	s.measure()
	return s, nil
}

func isPurchaseID(id string) bool { return isHexHash(id) }

func (s *PaidStore) file(id string) string { return filepath.Join(s.dir, id+".paid") }

// A sealed file is: 8 bytes, the expiry (unix seconds, big-endian, so
// expired entries are found without the key); the 12-byte nonce; the
// ciphertext of a 4-byte length, the entry's JSON and the body. The
// purchase ID and the expiry are bound as associated data: a file
// renamed to another ID, or given a later expiry, doesn't open.
func sealAAD(id string, expires int64) []byte {
	return lines(paidSealDomain, id, strconv.FormatInt(expires, 10))
}

// Put seals and stores r, replacing what was kept under its ID.
func (s *PaidStore) Put(r PaidResponse) error {
	if !isPurchaseID(r.PurchaseID) {
		return errors.New("paywall: not a purchase ID")
	}
	meta, err := json.Marshal(r)
	if err != nil {
		return err
	}
	plain := make([]byte, 4, 4+len(meta)+len(r.Body))
	binary.BigEndian.PutUint32(plain, uint32(len(meta)))
	plain = append(append(plain, meta...), r.Body...)
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	out := make([]byte, 8, 8+len(nonce)+len(plain)+s.aead.Overhead())
	binary.BigEndian.PutUint64(out, uint64(r.Expires))
	out = append(out, nonce...)
	out = s.aead.Seal(out, nonce, plain, sealAAD(r.PurchaseID, r.Expires))
	s.mu.Lock()
	defer s.mu.Unlock()
	var old int64
	if info, err := os.Stat(s.file(r.PurchaseID)); err == nil {
		old = info.Size()
	}
	if s.held-old+int64(len(out)) > s.max {
		return ErrPaidStoreFull
	}
	if err := writeDurably(s.file(r.PurchaseID), out); err != nil {
		return err
	}
	s.held += int64(len(out)) - old
	return nil
}

// Get opens what is kept under id: nil if there is nothing, or it has
// expired (an expired entry is deleted on the way).
func (s *PaidStore) Get(id string, now time.Time) (*PaidResponse, error) {
	if !isPurchaseID(id) {
		return nil, nil
	}
	raw, err := os.ReadFile(s.file(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ns := s.aead.NonceSize()
	if len(raw) < 8+ns {
		return nil, fmt.Errorf("paid response %s: truncated", id)
	}
	expires := int64(binary.BigEndian.Uint64(raw))
	if !now.Before(time.Unix(expires, 0)) {
		s.remove(id)
		return nil, nil
	}
	plain, err := s.aead.Open(nil, raw[8:8+ns], raw[8+ns:], sealAAD(id, expires))
	if err != nil {
		return nil, fmt.Errorf("paid response %s: it doesn't open under this key", id)
	}
	if len(plain) < 4 || int(binary.BigEndian.Uint32(plain)) > len(plain)-4 {
		return nil, fmt.Errorf("paid response %s: malformed", id)
	}
	n := int(binary.BigEndian.Uint32(plain))
	var r PaidResponse
	if err := json.Unmarshal(plain[4:4+n], &r); err != nil {
		return nil, fmt.Errorf("paid response %s: %w", id, err)
	}
	if r.PurchaseID != id || r.Expires != expires {
		return nil, fmt.Errorf("paid response %s: it is another entry's", id)
	}
	r.Body = plain[4+n:]
	return &r, nil
}

func (s *PaidStore) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, err := os.Stat(s.file(id))
	if os.Remove(s.file(id)) == nil && err == nil {
		s.held -= info.Size()
	}
}

// Sweep deletes every expired entry (and files too short to be one) and
// returns how many went, and forgets the used signatures that are past
// replaying. It needs no key: the expiry is in the clear.
func (s *PaidStore) Sweep(now time.Time) (int, error) {
	s.sweepUsed(now)
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".paid")
		if !ok || !isPurchaseID(id) {
			continue
		}
		f, err := os.Open(s.file(id))
		if err != nil {
			continue
		}
		var head [8]byte
		_, err = io.ReadFull(f, head[:])
		f.Close()
		if err != nil || !now.Before(time.Unix(int64(binary.BigEndian.Uint64(head[:])), 0)) {
			s.remove(id)
			removed++
		}
	}
	s.measure()
	return removed, nil
}

// RetrievalConfig turns pay-once retrieval on.
type RetrievalConfig struct {
	Store *PaidStore
	// TTL is how long a response is kept: PaidResponseTTL if zero.
	TTL time.Duration
}

func (c *RetrievalConfig) check() error {
	if c.Store == nil {
		return errors.New("retrieval needs a paid-responses store")
	}
	if c.TTL <= 0 {
		c.TTL = PaidResponseTTL
	}
	return nil
}

// retrieveWhere is what offers and the manifest say about retrieval.
func (p *Paywall) retrieveWhere() (path, full string) {
	if p.cfg.Retrieval == nil {
		return "", ""
	}
	if base := strings.TrimRight(p.cfg.PublicURL, "/"); base != "" {
		full = base + PaidPathPrefix
	}
	return PaidPathPrefix, full
}

// keepPaid stores a served paid response for its buyer and names its
// purchase ID in the response's headers. A response that can't be kept
// goes out without the header.
func (p *Paywall) keepPaid(h http.Header, r *http.Request, paid paidRequest, status int, body []byte, receipt string) {
	c := p.cfg.Retrieval
	if paid.payer == "" || paid.payment == "" || paid.network != "" {
		return // nobody to give it back to, or a payer on another network
	}
	if _, err := sdk.AccAddressFromBech32(paid.payer); err != nil {
		return
	}
	now := p.cfg.Now()
	ttl := c.TTL
	if ttl <= 0 {
		ttl = PaidResponseTTL
	}
	id := PurchaseID(p.cfg.Network, p.cfg.PayTo, paid.scheme, paid.payer, paid.payment)
	err := c.Store.Put(PaidResponse{
		PurchaseID: id, Network: p.cfg.Network, PayTo: p.cfg.PayTo, Payer: paid.payer, Scheme: paid.scheme, Payment: paid.payment,
		Method: r.Method, Path: r.URL.Path, Status: status, ContentType: h.Get("Content-Type"), ContentEncoding: h.Get("Content-Encoding"), Receipt: receipt,
		At: now.Unix(), Expires: now.Add(ttl).Unix(), Body: body,
	})
	if err != nil {
		log.Printf("paywall: keeping the response paid by %s %s: %v", paid.scheme, paid.payment, err)
		return
	}
	h.Set(HeaderPurchase, id)
}

// RunPaid deletes expired paid responses until ctx ends.
func (p *Paywall) RunPaid(ctx context.Context, every time.Duration) {
	if p.cfg.Retrieval == nil {
		return
	}
	if every <= 0 {
		every = 10 * time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if _, err := p.cfg.Retrieval.Store.Sweep(p.cfg.Now()); err != nil {
			log.Printf("paywall: sweeping paid responses: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// PaidAuth is a buyer's signed request to read a kept paid response:
// the decoded HeaderPaidAuth.
type PaidAuth struct {
	Account   string `json:"account"`
	PubKey    string `json:"pubKey"` // base64 ML-DSA-44 public key
	Timestamp int64  `json:"timestamp"`
	Signature string `json:"signature"` // base64, over PaidReadMessage
}

// PaidReadMessage is the exact byte string account signs to read the
// response kept under purchase id at the service paid at payTo. Its
// domain is its own: a signed read of an escrowed call, or a claim, is
// not a retrieval, and the other way round.
func PaidReadMessage(network, payTo, id, account string, timestamp int64) []byte {
	return lines(paidReadDomain, network, payTo, id, account, strconv.FormatInt(timestamp, 10))
}

// EncodePaidAuth signs a retrieval of purchase id as account and builds
// the HeaderPaidAuth value.
func EncodePaidAuth(network, payTo, id, account string, timestamp int64, sign Signer) (string, error) {
	sig, pub, err := sign(PaidReadMessage(network, payTo, id, account, timestamp))
	if err != nil {
		return "", err
	}
	return EncodeHeader(PaidAuth{Account: account, PubKey: base64.StdEncoding.EncodeToString(pub), Timestamp: timestamp, Signature: base64.StdEncoding.EncodeToString(sig)})
}

// signedAccount is the account that signed header h of r over the
// message msg builds for it, now (within signedRequestWindow) and with
// the key that signs for it on chain. "" if the header is absent or
// doesn't verify. sig is the signature's bytes, for a caller that takes
// each one once: the bytes, not the header's text, because one signature
// has many base64 spellings (line breaks are skipped, and the unused
// bits of the last character can be anything).
func (p *Paywall) signedAccount(r *http.Request, h string, msg func(account string, timestamp int64) []byte) (account string, sig []byte) {
	v := r.Header.Get(h)
	if v == "" {
		return "", nil
	}
	var a PaidAuth // CallAuth has the same shape
	if err := DecodeHeader(v, &a); err != nil {
		return "", nil
	}
	if d := p.cfg.Now().Sub(time.Unix(a.Timestamp, 0)); d > signedRequestWindow || d < -signedRequestWindow {
		return "", nil
	}
	pub, err := decodePubKey(a.PubKey)
	if err != nil {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(a.Signature)
	if err != nil || !pub.VerifySignature(msg(a.Account, a.Timestamp), raw) {
		return "", nil
	}
	if ok, err := wallet.SignsFor(r.Context(), p.cfg.AccountKeys, a.Account, pub.Key); err != nil || !ok {
		return "", nil
	}
	return a.Account, raw
}

// The replay record: each retrieval signature opens the store once. A
// used signature is remembered for as long as its timestamp could still
// be accepted, in a file of its own beside the kept responses
// (<dir>/used/<purchase ID>/<sha256 of the signature's bytes>.sig,
// holding when it may be forgotten), written and fsynced before the
// response is given. So a paywall that restarts, and every paywall
// sharing the store, still refuses a signature that was used: the record
// doesn't live in one process's memory.
//
// A record is written only for a signature that opens a kept purchase of
// its signer (the handler looks the purchase up first), and at most
// MaxPaidReads of them are live for one purchase: the free endpoint
// can't be made to fill the disk by signing with fresh keys, or by one
// buyer signing over and over.

const usedDir = "used"

// usedFor is how long a used signature is remembered: a timestamp may
// be signedRequestWindow ahead of the paywall's clock and is accepted
// until signedRequestWindow past it.
const usedFor = 2 * signedRequestWindow

// MaxPaidReads is how many times one kept response is read again within
// usedFor (ten minutes). A buyer collecting a lost reply needs one.
const MaxPaidReads = 32

// ErrTooManyReads is TakeSignature's answer past MaxPaidReads.
var ErrTooManyReads = errors.New("paywall: this purchase was read too many times in a short while")

func (s *PaidStore) usedFile(id string, sig []byte) string {
	sum := sha256.Sum256(sig)
	return filepath.Join(s.dir, usedDir, id, hex.EncodeToString(sum[:])+".sig")
}

// usedUntil is when a used record may be forgotten, zero if the file
// doesn't say.
func usedUntil(path string) time.Time {
	b, err := os.ReadFile(path)
	if err != nil || len(b) < 8 {
		return time.Time{}
	}
	return time.Unix(int64(binary.BigEndian.Uint64(b)), 0)
}

// TakeSignature records a retrieval signature (its bytes) for purchase
// id as used, durably: true if this is its first use, false if it was
// used already (by this process, an earlier one, or another paywall on
// the same store). On an error nothing may be served: a use that can't
// be recorded could be repeated. ErrTooManyReads when the purchase
// already has MaxPaidReads live records.
func (s *PaidStore) TakeSignature(id string, sig []byte, now time.Time) (bool, error) {
	if !isPurchaseID(id) {
		return false, errors.New("paywall: not a purchase ID")
	}
	dir := filepath.Join(s.dir, usedDir, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	final := s.usedFile(id, sig)
	if _, err := os.Lstat(final); err == nil {
		return false, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	live := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sig") {
			continue
		}
		// One that doesn't say when it ends counts: the sweep drops it
		// by its file's age.
		if until := usedUntil(filepath.Join(dir, e.Name())); until.IsZero() || !now.After(until) {
			live++
		}
	}
	if live >= MaxPaidReads {
		return false, ErrTooManyReads
	}
	var until [8]byte
	binary.BigEndian.PutUint64(until[:], uint64(now.Add(usedFor).Unix()))
	tmp, err := os.CreateTemp(dir, "take-*.tmp")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(until[:]); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	// A hard link fails if the name exists: of any number of callers
	// with one signature, in any number of processes, one gets it.
	if err := os.Link(tmp.Name(), final); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, err
	}
	if err := syncDir(dir); err != nil {
		return false, err
	}
	return true, nil
}

// sweepUsed forgets the signatures whose timestamps are too old to be
// accepted again, what a crash left half-written, and the folders of
// purchases with no record left.
func (s *PaidStore) sweepUsed(now time.Time) {
	top := filepath.Join(s.dir, usedDir)
	entries, err := os.ReadDir(top)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(top, e.Name())
		sweepUsedDir(dir, now)
		_ = os.Remove(dir) // only if it is empty
	}
}

func sweepUsedDir(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if strings.HasSuffix(e.Name(), ".tmp") {
			if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > usedFor {
				_ = os.Remove(path)
			}
			continue
		}
		if !strings.HasSuffix(e.Name(), ".sig") {
			continue
		}
		b, err := os.ReadFile(path)
		// A record too short to say when it ends is kept until its file
		// is as old as any record gets.
		if err != nil || len(b) < 8 {
			if info, ierr := e.Info(); ierr == nil && now.Sub(info.ModTime()) > usedFor {
				_ = os.Remove(path)
			}
			continue
		}
		if now.After(time.Unix(int64(binary.BigEndian.Uint64(b)), 0)) {
			_ = os.Remove(path)
		}
	}
}

// PaidHandler serves kept paid responses (free) under PaidPathPrefix, to
// the account that paid for each and nobody else. Nil when retrieval is
// off.
func (p *Paywall) PaidHandler() http.Handler {
	if p.cfg.Retrieval == nil {
		return nil
	}
	store := p.cfg.Retrieval.Store
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		fail := func(status int, code, msg string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": msg})
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			fail(http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
			return
		}
		id := strings.TrimPrefix(r.URL.Path, PaidPathPrefix)
		if !isPurchaseID(id) {
			fail(http.StatusBadRequest, "bad_purchase_id", "GET "+PaidPathPrefix+"<purchase id> (64 hex digits)")
			return
		}
		// The signature first, whatever is or isn't kept: a request
		// without one learns nothing, not even whether the ID exists.
		who, sig := p.signedAccount(r, HeaderPaidAuth, func(account string, ts int64) []byte {
			return PaidReadMessage(p.cfg.Network, p.cfg.PayTo, id, account, ts)
		})
		if who == "" {
			fail(http.StatusUnauthorized, ErrPaidAuthRequired, "a paid response is read again only by the account that paid for it: sign this request with its key now ("+HeaderPaidAuth+"). The purchase ID alone opens nothing")
			return
		}
		rec, err := store.Get(id, p.cfg.Now())
		if err != nil {
			log.Printf("paywall: reading paid response %s: %v", id, err)
			fail(http.StatusServiceUnavailable, "store_unavailable", "the paid-responses store can't be read right now")
			return
		}
		// Another account's purchase reads exactly as no purchase. This
		// comes before the signature is recorded as used: a request that
		// opens nothing writes nothing, so signing with fresh keys
		// (which costs nothing) can't fill the disk.
		if rec == nil || rec.Payer != who || rec.PayTo != p.cfg.PayTo || rec.Network != p.cfg.Network {
			fail(http.StatusNotFound, ErrNoPurchase, "nothing is kept under that purchase ID for this account: it was never kept, it is another account's, or its 24 hours are over")
			return
		}
		first, err := store.TakeSignature(id, sig, p.cfg.Now())
		if errors.Is(err, ErrTooManyReads) {
			w.Header().Set("Retry-After", strconv.Itoa(int(usedFor/time.Second)))
			fail(http.StatusTooManyRequests, ErrPaidTooManyReads, fmt.Sprintf("this purchase was read %d times in the last %s: try again later", MaxPaidReads, usedFor))
			return
		}
		if err != nil {
			log.Printf("paywall: recording a retrieval signature: %v", err)
			fail(http.StatusServiceUnavailable, "store_unavailable", "the paid-responses store can't be written right now, so nothing is served: sign again later")
			return
		}
		if !first {
			fail(http.StatusUnauthorized, ErrPaidAuthReplayed, "this signed request was used already: sign a new one")
			return
		}
		if rec.ContentType != "" {
			w.Header().Set("Content-Type", rec.ContentType)
		}
		if rec.ContentEncoding != "" {
			w.Header().Set("Content-Encoding", rec.ContentEncoding)
		}
		if rec.Receipt != "" {
			w.Header().Set(HeaderReceipt, rec.Receipt)
		}
		w.Header().Set(HeaderPurchase, rec.PurchaseID)
		w.Header().Set(HeaderPaidStatus, strconv.Itoa(rec.Status))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rec.Body)
	})
}

// PaidRecordURL is where purchase id is read again, for a service
// reached at serviceURL whose offer or manifest names retrieveURL ("":
// at the service's origin). Like CallRecordURL, a retrieveURL on another
// host than the service's is refused: a signed request must not be sent
// to wherever an offer points.
func PaidRecordURL(serviceURL, retrieveURL, id string) (string, error) {
	if !isPurchaseID(id) {
		return "", errors.New("not a purchase ID")
	}
	base, err := recordBase(serviceURL, retrieveURL, PaidPathPrefix, "retrieveUrl")
	if err != nil {
		return "", err
	}
	return base + id, nil
}

// recordBase is the URL prefix of a service's records under prefix: the
// one it names, if on its own host, else its origin's.
func recordBase(serviceURL, named, prefix, what string) (string, error) {
	su, err := url.Parse(serviceURL)
	if err != nil || su.Host == "" || (su.Scheme != "http" && su.Scheme != "https") {
		return "", fmt.Errorf("%q is not an http(s) URL", serviceURL)
	}
	if named == "" {
		return su.Scheme + "://" + su.Host + prefix, nil
	}
	cu, err := url.Parse(named)
	if err != nil || cu.Scheme != su.Scheme || cu.Host != su.Host || cu.RawQuery != "" || cu.Fragment != "" || !strings.HasSuffix(cu.Path, prefix) {
		return "", fmt.Errorf("the service's %s %q is not under %s://%s", what, named, su.Scheme, su.Host)
	}
	return cu.Scheme + "://" + cu.Host + cu.Path, nil
}

// Retrieved is a paid response read again.
type Retrieved struct {
	Status      int // as first served
	ContentType string
	Body        []byte
	Receipt     string // the X-PAYMENT-RECEIPT it was served with
}

// ErrNotKept is RetrievePaid's error when the service keeps nothing for
// this buyer under the ID.
var ErrNotKept = errors.New("the service keeps no response for this purchase")

// RetrievePaid reads purchase id again from target (PaidRecordURL), as
// account, signing the request now. limit bounds the body read.
func RetrievePaid(ctx context.Context, hc *http.Client, target, network, payTo, id, account string, now time.Time, sign Signer, limit int64) (*Retrieved, error) {
	auth, err := EncodePaidAuth(network, payTo, id, account, now.Unix(), sign)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(HeaderPaidAuth, auth)
	res, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if limit <= 0 {
		limit = maxReceiptBody
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil {
		return nil, err
	}
	switch res.StatusCode {
	case http.StatusOK:
		if res.Header.Get(HeaderPurchase) != id {
			return nil, fmt.Errorf("%s answered 200 without this purchase's ID: not a kept response", target)
		}
		status, _ := strconv.Atoi(res.Header.Get(HeaderPaidStatus))
		return &Retrieved{Status: status, ContentType: res.Header.Get("Content-Type"), Body: body, Receipt: res.Header.Get(HeaderReceipt)}, nil
	case http.StatusNotFound:
		return nil, ErrNotKept
	}
	return nil, fmt.Errorf("%s answered HTTP %d: %s", target, res.StatusCode, strings.TrimSpace(string(body[:min(len(body), 200)])))
}
