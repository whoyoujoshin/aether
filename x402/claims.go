package x402

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// The settlement claim (docs/x402/scheme_exact_cosmos.md, Settlement):
// before it broadcasts, whoever settles a payment atomically claims the
// key (network, transaction hash) in a store every settling instance for
// the same payTo shares. The claim is bound to the settlement it was made
// for (a settlement id and the SHA-256 of the requirements), so only its
// own retries may reconcile it; any other settlement of the same payment
// is refused, whatever the claim's state.

// ClaimState is where a claimed settlement stands.
type ClaimState string

const (
	ClaimPending ClaimState = "pending" // claimed, outcome unknown
	ClaimSettled ClaimState = "settled" // included with code 0
	ClaimFailed  ClaimState = "failed"  // can't be included
)

// Claim is one settlement's hold on a transaction.
type Claim struct {
	Network      string     `json:"network"`
	TxHash       string     `json:"txHash"`
	SettlementID string     `json:"settlementId"`
	Intent       string     `json:"intent"` // hex SHA-256 of the requirements, RFC 8785
	State        ClaimState `json:"state"`
	Payer        string     `json:"payer,omitempty"`
	// Reason is why a failed claim failed: the error a retry reports.
	Reason      string `json:"reason,omitempty"`
	CreatedUnix int64  `json:"createdUnix"`
	UpdatedUnix int64  `json:"updatedUnix"`
}

// ClaimStore holds claims. It is shared by every instance that settles
// payments to the same payTo on the same network, atomic (of two Creates
// of one key exactly one succeeds) and durable (a write is stored before
// it returns, and survives a restart).
type ClaimStore interface {
	// Get is the claim on (network, hash), if there is one.
	Get(ctx context.Context, network, hash string) (Claim, bool, error)
	// Create stores c if no claim on its key exists. If one does, it
	// returns that claim and created is false.
	Create(ctx context.Context, c Claim) (existing Claim, created bool, err error)
	// SetState moves a pending claim to state (with the reason, for a
	// failure). A claim already settled or failed keeps its state: the
	// outcome is final.
	SetState(ctx context.Context, network, hash string, state ClaimState, reason string) error
}

var txHashPattern = regexp.MustCompile(`^[0-9A-F]{64}$`)

func validKey(network, hash string) error {
	if network == "" || !txHashPattern.MatchString(hash) {
		return fmt.Errorf("x402: bad claim key %q/%q", network, hash)
	}
	return nil
}

// MemoryClaims is a ClaimStore in this process's memory: atomic, but not
// shared with other processes and not durable. For tests, and for a
// single process that accepts losing claims on restart.
type MemoryClaims struct {
	mu     sync.Mutex
	claims map[string]Claim
	now    func() time.Time
}

// NewMemoryClaims is an empty MemoryClaims.
func NewMemoryClaims() *MemoryClaims {
	return &MemoryClaims{claims: map[string]Claim{}, now: time.Now}
}

func (m *MemoryClaims) Get(_ context.Context, network, hash string) (Claim, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.claims[network+"/"+hash]
	return c, ok, nil
}

func (m *MemoryClaims) Create(_ context.Context, c Claim) (Claim, bool, error) {
	if err := validKey(c.Network, c.TxHash); err != nil {
		return Claim{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	k := c.Network + "/" + c.TxHash
	if old, ok := m.claims[k]; ok {
		return old, false, nil
	}
	now := m.now().Unix()
	c.CreatedUnix, c.UpdatedUnix = now, now
	m.claims[k] = c
	return c, true, nil
}

func (m *MemoryClaims) SetState(_ context.Context, network, hash string, state ClaimState, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := network + "/" + hash
	c, ok := m.claims[k]
	if !ok {
		return fmt.Errorf("x402: no claim on %s", hash)
	}
	if c.State != ClaimPending {
		return nil
	}
	c.State, c.Reason, c.UpdatedUnix = state, reason, m.now().Unix()
	m.claims[k] = c
	return nil
}

// FileClaims is a ClaimStore in a directory, one file per claim. Every
// process on the host that opens the same directory shares it: creating a
// claim is a hard link of a fully written, synced file to the claim's
// name, which the filesystem makes atomic (exactly one link succeeds), and
// a state change writes a synced file and renames it over the claim. It is
// shared only by processes that see the same directory: settling
// instances on several hosts need a store they all reach.
type FileClaims struct {
	dir string
	mu  sync.Mutex // orders this process's own state changes
	now func() time.Time
}

// OpenFileClaims opens (creating if needed) a claim directory.
func OpenFileClaims(dir string) (*FileClaims, error) {
	if dir == "" {
		return nil, errors.New("x402: empty claims directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("x402: claims directory: %w", err)
	}
	return &FileClaims{dir: dir, now: time.Now}, nil
}

// path names a claim's file: the network hashed (it holds a colon), then
// the transaction hash.
func (f *FileClaims) path(network, hash string) string {
	n := sha256.Sum256([]byte(network))
	return filepath.Join(f.dir, hex.EncodeToString(n[:8])+"-"+hash+".json")
}

func (f *FileClaims) Get(_ context.Context, network, hash string) (Claim, bool, error) {
	if err := validKey(network, hash); err != nil {
		return Claim{}, false, err
	}
	return f.read(f.path(network, hash))
}

func (f *FileClaims) read(p string) (Claim, bool, error) {
	bz, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return Claim{}, false, nil
	}
	if err != nil {
		return Claim{}, false, err
	}
	var c Claim
	if err := json.Unmarshal(bz, &c); err != nil {
		return Claim{}, false, fmt.Errorf("x402: claim %s: %w", p, err)
	}
	return c, true, nil
}

// writeTemp writes c to a synced temporary file in the directory.
func (f *FileClaims) writeTemp(c Claim) (string, error) {
	bz, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(f.dir, ".claim-*")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	if _, err := tmp.Write(bz); err != nil {
		tmp.Close()
		os.Remove(name)
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

// syncDir makes a link or rename in the directory durable.
func (f *FileClaims) syncDir() error {
	d, err := os.Open(f.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (f *FileClaims) Create(_ context.Context, c Claim) (Claim, bool, error) {
	if err := validKey(c.Network, c.TxHash); err != nil {
		return Claim{}, false, err
	}
	now := f.now().Unix()
	c.CreatedUnix, c.UpdatedUnix = now, now
	tmp, err := f.writeTemp(c)
	if err != nil {
		return Claim{}, false, err
	}
	defer os.Remove(tmp)
	p := f.path(c.Network, c.TxHash)
	if err := os.Link(tmp, p); err != nil {
		if errors.Is(err, os.ErrExist) {
			old, ok, rerr := f.read(p)
			if rerr != nil {
				return Claim{}, false, rerr
			}
			if !ok {
				return Claim{}, false, fmt.Errorf("x402: claim %s vanished", p)
			}
			return old, false, nil
		}
		return Claim{}, false, err
	}
	if err := f.syncDir(); err != nil {
		return Claim{}, false, err
	}
	return c, true, nil
}

func (f *FileClaims) SetState(_ context.Context, network, hash string, state ClaimState, reason string) error {
	if err := validKey(network, hash); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	unlock, err := lockDir(f.dir)
	if err != nil {
		return err
	}
	defer unlock()
	p := f.path(network, hash)
	c, ok, err := f.read(p)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("x402: no claim on %s", hash)
	}
	if c.State != ClaimPending {
		return nil
	}
	c.State, c.Reason, c.UpdatedUnix = state, reason, f.now().Unix()
	tmp, err := f.writeTemp(c)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return f.syncDir()
}
