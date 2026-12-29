package paywall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/notary"
	"github.com/whoyoujoshin/aether/wallet"
)

// CallRecord is what a paywall keeps about one escrowed call: the escrow
// as it was when the call was served, the request it was for, and the
// receipt signed for the answer. With the response body beside it, it is
// the evidence an arbiter rules on.
type CallRecord struct {
	EscrowID  uint64 `json:"escrowId"`
	Network   string `json:"network"`
	PayTo     string `json:"payTo"`
	Payer     string `json:"payer"`
	Arbiter   string `json:"arbiter"`
	Amount    string `json:"amount"`    // the escrow's coins, e.g. 20000000uaeth
	ExpiresAt int64  `json:"expiresAt"` // the escrow's deadline, unix seconds
	Terms     string `json:"terms"`
	// Invoice is the invoice the escrow paid: with Method and RequestHash
	// it hashes to Terms (CallTerms). It is spent, so it may be shown.
	Invoice     string `json:"invoice"`
	TxHash      string `json:"txHash,omitempty"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	RequestHash string `json:"requestHash"`
	Status      int    `json:"status"`
	ContentType string `json:"contentType,omitempty"`
	// ResponseHash is the hex SHA-256 of the response as stored;
	// ResponseStored is false for one too big to keep, or one whose
	// escrow has settled and whose body was dropped.
	ResponseHash   string `json:"responseHash,omitempty"`
	ResponseStored bool   `json:"responseStored"`
	// Receipt is the X-PAYMENT-RECEIPT header the buyer was sent, and
	// ReceiptHash its ReceiptHeaderHash: what the notary was given.
	Receipt     string `json:"receipt,omitempty"`
	ReceiptHash string `json:"receiptHash,omitempty"`
	// Notarization is the notary's receipt for ReceiptHash, once its
	// batch is in a block.
	Notarization *notary.Receipt `json:"notarization,omitempty"`
	ServedAt     int64           `json:"servedAt"`
	// Serving is when (unix seconds) a call paid by this escrow began
	// being served, while it has not finished: the record is written
	// before the upstream is asked, so a dispute made during a slow call
	// finds it. What else the record holds then is the escrow and the
	// request (a first try) or the earlier failed try's receipt (a
	// retry). Zero once the call has been answered.
	Serving int64 `json:"serving,omitempty"`
}

// CallStore keeps escrowed calls in a directory: <escrow id>.json, the
// record, and <escrow id>.body, the response. Paywalls paid to the same
// address may share one.
type CallStore struct {
	dir string
	mu  sync.Mutex
}

// OpenCallStore opens (creating if needed) a call store.
func OpenCallStore(dir string) (*CallStore, error) {
	if dir == "" {
		return nil, errors.New("paywall: empty call store directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &CallStore{dir: dir}, nil
}

func (s *CallStore) file(id uint64, ext string) string {
	return filepath.Join(s.dir, strconv.FormatUint(id, 10)+ext)
}

func writeDurably(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// Put stores rec and, when rec.ResponseStored, its response body,
// replacing what was there for the escrow.
func (s *CallStore) Put(rec CallRecord, body []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.ResponseStored {
		if err := writeDurably(s.file(rec.EscrowID, ".body"), body); err != nil {
			return err
		}
	} else {
		_ = os.Remove(s.file(rec.EscrowID, ".body"))
	}
	return s.save(rec)
}

func (s *CallStore) save(rec CallRecord) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeDurably(s.file(rec.EscrowID, ".json"), b)
}

// begin records, before the upstream is asked, that a call paid by
// rec.EscrowID is being served. A record already there (a failed try's)
// keeps what it holds and is marked; otherwise rec is stored.
func (s *CallStore) begin(rec CallRecord, at int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, err := s.Get(rec.EscrowID)
	if err != nil {
		return err
	}
	if prev != nil {
		rec = *prev
	}
	rec.Serving = at
	return s.save(rec)
}

// Get is the record for escrow id, nil if there is none.
func (s *CallStore) Get(id uint64) (*CallRecord, error) {
	b, err := os.ReadFile(s.file(id, ".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec CallRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, fmt.Errorf("call %d: %w", id, err)
	}
	return &rec, nil
}

// Body is the response stored for escrow id.
func (s *CallStore) Body(id uint64) ([]byte, error) { return os.ReadFile(s.file(id, ".body")) }

// update rewrites the record for id through change, if it is still there.
func (s *CallStore) update(id uint64, change func(*CallRecord)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.Get(id)
	if err != nil || rec == nil {
		return err
	}
	change(rec)
	return s.save(*rec)
}

// IDs is every escrow id with a record, lowest first.
func (s *CallStore) IDs() ([]uint64, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var out []uint64
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		if id, err := strconv.ParseUint(name, 10, 64); err == nil {
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// dropBody forgets a settled call's response; the record stays.
func (s *CallStore) dropBody(id uint64) error {
	if err := s.update(id, func(r *CallRecord) { r.ResponseStored = false }); err != nil {
		return err
	}
	err := os.Remove(s.file(id, ".body"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *CallStore) remove(id uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = os.Remove(s.file(id, ".body"))
	_ = os.Remove(s.file(id, ".json"))
}

// CallNotary notarizes a receipt's hash. Notarize returns the notary's
// receipt once the hash is anchored, nil while its batch is waiting.
type CallNotary interface {
	Notarize(ctx context.Context, hash string) (*notary.Receipt, error)
}

// HTTPNotary is a notary reached over HTTP with no payment in front
// (cmd/notary on a local port, or one whose operator lets this host in):
// POST {"hash"} to URL, then GET URL/receipt?hash=.
type HTTPNotary struct {
	URL    string
	Client *http.Client
}

func (n HTTPNotary) client() *http.Client {
	if n.Client != nil {
		return n.Client
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// Notarize hands hash to the notary (again is harmless: it holds a hash
// once) and returns its receipt if the batch is anchored.
func (n HTTPNotary) Notarize(ctx context.Context, hash string) (*notary.Receipt, error) {
	base := strings.TrimRight(n.URL, "/")
	body, _ := json.Marshal(map[string]string{"hash": hash})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := n.client().Do(req)
	if err != nil {
		return nil, err
	}
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK, http.StatusAccepted:
	case http.StatusPaymentRequired:
		return nil, errors.New("the notary asks for payment: point at a notary this paywall may use without paying (cmd/notary's own port)")
	default:
		return nil, fmt.Errorf("the notary answered %d", res.StatusCode)
	}
	var out struct {
		Receipt *notary.Receipt `json:"receipt"`
	}
	if json.Unmarshal(raw, &out) == nil && out.Receipt != nil {
		return out.Receipt, nil
	}
	// Taken, not anchored yet: ask for the receipt.
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, base+"/receipt?"+url.Values{"hash": {hash}}.Encode(), nil)
	if err != nil {
		return nil, err
	}
	res, err = n.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var got struct {
		Receipts []struct {
			Receipt *notary.Receipt `json:"receipt"`
		} `json:"receipts"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&got) != nil {
		return nil, nil
	}
	for _, r := range got.Receipts {
		if r.Receipt != nil {
			return r.Receipt, nil
		}
	}
	return nil, nil
}

const (
	// callNotarizeFor is how long after a call the paywall keeps asking
	// the notary for its receipt.
	callNotarizeFor = 24 * time.Hour
	// callRecordKept is how long a record outlives its escrow's deadline;
	// the response goes as soon as the escrow has settled.
	callRecordKept = 30 * 24 * time.Hour
	// callSettleGrace is how long past the deadline a body is kept before
	// the escrow is asked about: EndBlock settles expired escrows a
	// bounded number a block.
	callSettleGrace = 2 * time.Minute
)

// RunCalls looks after the call store until ctx ends: every interval it
// hands unnotarized receipts to the notary, drops the responses of calls
// whose escrow has settled, and forgets old records.
func (p *Paywall) RunCalls(ctx context.Context, every time.Duration) {
	if p.cfg.Escrow == nil {
		return
	}
	if every <= 0 {
		every = 5 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		p.TendCalls(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// TendCalls is one pass of RunCalls.
func (p *Paywall) TendCalls(ctx context.Context) {
	c := p.cfg.Escrow
	ids, err := c.Calls.IDs()
	if err != nil {
		log.Printf("paywall: reading the call store: %v", err)
		return
	}
	now := p.cfg.Now()
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		rec, err := c.Calls.Get(id)
		if err != nil || rec == nil || rec.PayTo != p.cfg.PayTo || rec.Network != p.cfg.Network {
			continue // another paywall's, in a shared store
		}
		served, deadline := time.Unix(rec.ServedAt, 0), time.Unix(rec.ExpiresAt, 0)
		if c.Notary != nil && rec.Notarization == nil && rec.ReceiptHash != "" && now.Sub(served) < callNotarizeFor {
			nctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			nr, err := c.Notary.Notarize(nctx, rec.ReceiptHash)
			cancel()
			switch {
			case err != nil:
				log.Printf("paywall: notarizing the receipt of escrow %d: %v", id, err)
			case nr != nil && nr.Hash == rec.ReceiptHash:
				if err := c.Calls.update(id, func(r *CallRecord) { r.Notarization = nr }); err != nil {
					log.Printf("paywall: storing the notarization of escrow %d: %v", id, err)
				}
			}
		}
		switch {
		case now.After(deadline.Add(callRecordKept)):
			c.Calls.remove(id)
		case rec.ResponseStored && now.After(deadline.Add(callSettleGrace)):
			lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			_, err := c.Lookup(lctx, id)
			cancel()
			if errors.Is(err, wallet.ErrEscrowNotFound) {
				if err := c.Calls.dropBody(id); err != nil {
					log.Printf("paywall: dropping the response of settled escrow %d: %v", id, err)
				}
			}
		}
	}
}
