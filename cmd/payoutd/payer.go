package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/types/bech32"

	"github.com/whoyoujoshin/aether/wallet"
)

// chain is what the payer needs from a node and the payout key.
type chain interface {
	Address() string
	Height(ctx context.Context) (int64, error)
	// Balance is the payout account's uaeth.
	Balance(ctx context.Context) (math.Int, error)
	// Account is the payout account's number and next sequence as the
	// node has them.
	Account(ctx context.Context) (number, sequence uint64, err error)
	// Sign builds one MsgMultiSend paying outs from the payout account,
	// with gas and fee worked out, signed at sequence.
	Sign(ctx context.Context, outs []payout, number, sequence, timeout uint64, memo string) (signedTx, error)
	// Broadcast sends tx; code is CheckTx's (0 = accepted into the mempool).
	Broadcast(ctx context.Context, tx signedTx) (code uint32, log string, err error)
	// Tx looks a transaction up; wallet.ErrTransactionNotFound while it
	// isn't in a block.
	Tx(ctx context.Context, hash string) (*wallet.TransactionDetail, error)
}

type signedTx struct {
	Hash string // upper-case hex, as the chain shows it
	Fee  math.Int
	raw  any
}

// payout is one recipient of a send.
type payout struct {
	Address string
	Amount  math.Int // uaeth
}

// limits are the operator's caps on what the helper may send.
type limits struct {
	MaxPerSend    math.Int // uaeth; zero means no cap
	MaxPerDay     math.Int // uaeth per UTC day; zero means no cap
	MaxRecipients int
	DedupeWindow  time.Duration
	// TimeoutBlocks is how many blocks a sent transaction may wait to be
	// included; after that it is dead and a retry pays again.
	TimeoutBlocks uint64
}

// rpcError is a Bitcoin Core style JSON-RPC error.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("%s (%d)", e.Message, e.Code) }

// Bitcoin Core's RPC error codes, so a pool's existing handling applies.
const (
	rpcMiscError         = -1
	rpcTypeError         = -3
	rpcInvalidAddress    = -5
	rpcInvalidParameter  = -8
	rpcWalletError       = -4
	rpcInsufficientFunds = -6
	rpcMethodNotFound    = -32601
	rpcInvalidRequest    = -32600
	rpcParseError        = -32700
)

func newRPCError(code int, format string, args ...any) *rpcError {
	return &rpcError{Code: code, Message: fmt.Sprintf(format, args...)}
}

const (
	// codeTxInMempoolCache is the SDK's CheckTx code for a transaction the
	// node already has.
	codeTxInMempoolCache = 19
	// expiryMargin is how many blocks past its timeout height a send must
	// be before "not found" counts as dead: a node indexes a block's
	// transactions after committing it, so a send included at its timeout
	// height can be missing from the index for a moment.
	expiryMargin = 2
)

// payer sends payouts one transaction at a time.
type payer struct {
	chain  chain
	ledger *ledger
	limits limits
	now    func() time.Time

	mu      sync.Mutex // one send at a time: they share the account's sequence
	nextSeq *uint64    // the sequence after the last accepted send, nil to ask the node
}

// checkAddress accepts only an aether1 address of 32 bytes: an ML-DSA-44
// account. A 20-byte address (what Keplr, Leap or any secp256k1 tool
// makes) is refused: the chain refuses credits to it, since no Aether key
// can sign for it.
func checkAddress(addr string) error {
	// No trimming: the address is used as given (as a map key, in the
	// own-account and duplicate checks, and by the signer).
	if strings.TrimSpace(addr) != addr {
		return fmt.Errorf("%q has whitespace around it", addr)
	}
	hrp, bz, err := bech32.DecodeAndConvert(addr)
	if err != nil {
		return fmt.Errorf("%q is not a valid aether1 address: %v", addr, err)
	}
	if hrp != "aether" {
		return fmt.Errorf("%q is a %s address, not an Aether one (aether1...)", addr, hrp)
	}
	if strings.ToLower(addr) != addr {
		return fmt.Errorf("%q: write the address in lower case", addr)
	}
	switch len(bz) {
	case 32:
		return nil
	case 20:
		return fmt.Errorf("%s is a 20-byte address, the kind a secp256k1 key (Keplr, Leap) makes: no Aether key can sign for it and the chain refuses payments to it. Aether accounts' addresses are 32 bytes (from Aether Pay, the Mine page or aetherd)", addr)
	default:
		return fmt.Errorf("%s is %d bytes; Aether account addresses are 32", addr, len(bz))
	}
}

var (
	million = big.NewRat(1_000_000, 1)
	// numberPattern is JSON's number grammar: no fractions ("1/2"), hex
	// or other forms big.Rat would also read.
	numberPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]{1,2})?$`)
)

// parseCoins reads an amount in AETH as a pool sends it: a JSON number
// or numeric string, possibly in exponent form ("1e-05") or with more
// than 6 decimal places as long as those are zeros. A value that isn't a
// whole number of uaeth is refused, never rounded: rounding someone's
// payout is the pool's call.
func parseCoins(s string) (math.Int, error) {
	s = strings.TrimSpace(s)
	if !numberPattern.MatchString(s) || len(s) > 40 {
		return math.Int{}, fmt.Errorf("amount %q is not a number", s)
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return math.Int{}, fmt.Errorf("amount %q is not a number", s)
	}
	u := new(big.Rat).Mul(r, million)
	if !u.IsInt() {
		return math.Int{}, fmt.Errorf("amount %s AETH is not a whole number of uaeth (6 decimal places at most)", s)
	}
	n := u.Num()
	if n.Sign() <= 0 {
		return math.Int{}, fmt.Errorf("amount %s must be greater than zero", s)
	}
	if !n.IsInt64() {
		return math.Int{}, fmt.Errorf("amount %s is too large", s)
	}
	return math.NewIntFromBigInt(n), nil
}

// formatCoins writes uaeth as AETH with 6 decimal places, the form the
// RPC answers in (a JSON number, never a float rounded in transit).
func formatCoins(u math.Int) string {
	neg := u.IsNegative()
	if neg {
		u = u.Neg()
	}
	s := u.String()
	for len(s) < 7 {
		s = "0" + s
	}
	out := s[:len(s)-6] + "." + s[len(s)-6:]
	if neg {
		out = "-" + out
	}
	return out
}

// batchKey identifies a send by what it pays: the same recipients and
// amounts with the same comment, in any order.
func batchKey(outs []payout, comment string) string {
	lines := make([]string, len(outs))
	for i, o := range outs {
		lines[i] = o.Address + "=" + o.Amount.String()
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n") + "\n#" + comment))
	return hex.EncodeToString(sum[:])
}

// send pays outs in one transaction and returns its hash. A send that
// repeats one accepted within the dedupe window returns that one's hash
// instead of paying again: Bitcoin's sendmany has no idempotency key, and
// a pool that retries after a timeout must not pay twice.
func (p *payer) send(ctx context.Context, outs []payout, comment string) (string, error) {
	if len(outs) == 0 {
		return "", newRPCError(rpcInvalidParameter, "no recipients")
	}
	if p.limits.MaxRecipients > 0 && len(outs) > p.limits.MaxRecipients {
		return "", newRPCError(rpcInvalidParameter, "%d recipients; this helper sends at most %d in one transaction (split the payout)", len(outs), p.limits.MaxRecipients)
	}
	if len(comment) > 200 {
		return "", newRPCError(rpcInvalidParameter, "the comment is %d bytes; at most 200 (it becomes the transaction's public memo)", len(comment))
	}
	seen := map[string]bool{}
	total := math.ZeroInt()
	for _, o := range outs {
		if err := checkAddress(o.Address); err != nil {
			return "", newRPCError(rpcInvalidAddress, "%v", err)
		}
		if o.Address == p.chain.Address() {
			return "", newRPCError(rpcInvalidParameter, "%s is this helper's own payout account", o.Address)
		}
		if seen[o.Address] {
			return "", newRPCError(rpcInvalidParameter, "Invalid parameter, duplicated address: %s", o.Address)
		}
		seen[o.Address] = true
		if !o.Amount.IsPositive() {
			return "", newRPCError(rpcTypeError, "Invalid amount for %s", o.Address)
		}
		total = total.Add(o.Amount)
	}
	if !p.limits.MaxPerSend.IsNil() && p.limits.MaxPerSend.IsPositive() && total.GT(p.limits.MaxPerSend) {
		return "", newRPCError(rpcWalletError, "this send totals %s AETH; the operator's cap is %s AETH a send (--max-per-send)", formatCoins(total), formatCoins(p.limits.MaxPerSend))
	}

	key := batchKey(outs, comment)
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()

	tip, err := p.chain.Height(ctx)
	if err != nil {
		return "", newRPCError(rpcMiscError, "reading the chain's height: %v", err)
	}
	// Every earlier send of this batch that is inside the window, or that
	// may still land however old it is (a halted or slow chain keeps a
	// send in the mempool past the window), newest first.
	since := now.Add(-p.limits.DedupeWindow)
	for _, prev := range p.ledger.earlier(key, since) {
		if p.dead(ctx, prev, tip) {
			continue
		}
		// dead brought prev's status up to date: one older than the
		// window counts only while it still isn't in a block.
		if prev.Status == statusSent || !prev.At.Before(since) {
			return prev.TxID, nil
		}
	}
	if !p.limits.MaxPerDay.IsNil() && p.limits.MaxPerDay.IsPositive() {
		spent := p.ledger.sentOn(now)
		if spent.Add(total).GT(p.limits.MaxPerDay) {
			return "", newRPCError(rpcWalletError, "this send (%s AETH) would take today's payouts (UTC) to %s AETH; the operator's cap is %s AETH a day (--max-per-day)", formatCoins(total), formatCoins(spent.Add(total)), formatCoins(p.limits.MaxPerDay))
		}
	}
	bal, err := p.chain.Balance(ctx)
	if err != nil {
		return "", newRPCError(rpcMiscError, "reading the payout account's balance: %v", err)
	}
	if bal.LT(total) {
		return "", newRPCError(rpcInsufficientFunds, "Insufficient funds: the payout account holds %s AETH; this send needs %s AETH plus its fee", formatCoins(bal), formatCoins(total))
	}

	timeout := uint64(tip) + p.limits.TimeoutBlocks
	for attempt := 0; ; attempt++ {
		number, seq, err := p.sequence(ctx)
		if err != nil {
			return "", newRPCError(rpcMiscError, "reading the payout account: %v", err)
		}
		tx, err := p.chain.Sign(ctx, outs, number, seq, timeout, comment)
		if err != nil {
			return "", newRPCError(rpcWalletError, "building the transaction: %v", err)
		}
		// Written (and synced) before the broadcast: if this process dies
		// after the node took the transaction, a retry finds it here.
		e := &entry{Key: key, TxID: tx.Hash, Total: total.String(), Fee: tx.Fee.String(), Outs: toLedgerOuts(outs), Comment: comment,
			At: now.UTC(), Timeout: timeout, Status: statusSent}
		if err := p.ledger.put(e); err != nil {
			return "", newRPCError(rpcWalletError, "recording the send before broadcasting it: %v", err)
		}
		code, log, err := p.chain.Broadcast(ctx, tx)
		if err != nil {
			// Unknown whether the node took it: the entry stays, so a retry
			// gets this hash, and gettransaction says what became of it.
			p.nextSeq = nil
			return "", newRPCError(rpcMiscError, "broadcasting %s: %v (it may still land: gettransaction %s, or retry the same sendmany, which won't pay twice)", tx.Hash, err, tx.Hash)
		}
		if code == 0 || code == codeTxInMempoolCache {
			// "Already in the mempool cache" means the node holds this very
			// transaction: it may land, so it is no refusal.
			next := seq + 1
			p.nextSeq = &next
			return tx.Hash, nil
		}
		e.Status, e.Error = statusRefused, fmt.Sprintf("code %d: %s", code, log)
		_ = p.ledger.put(e)
		p.nextSeq = nil
		if code == 32 && attempt == 0 {
			continue // account sequence mismatch: ask the node again, once
		}
		if code == 5 {
			return "", newRPCError(rpcInsufficientFunds, "Insufficient funds: the node refused the send (%s)", log)
		}
		return "", newRPCError(rpcWalletError, "the node refused the send (code %d): %s", code, log)
	}
}

func (p *payer) sequence(ctx context.Context) (uint64, uint64, error) {
	number, seq, err := p.chain.Account(ctx)
	if err != nil {
		return 0, 0, err
	}
	// The node counts only committed transactions; a send accepted a
	// moment ago is in its mempool, so the next one goes after it.
	if p.nextSeq != nil && *p.nextSeq > seq {
		seq = *p.nextSeq
	}
	return number, seq, nil
}

// dead reports whether e can no longer land: refused, failed in its
// block, or past its timeout height without being included. It records
// what it finds.
func (p *payer) dead(ctx context.Context, e *entry, tip int64) bool {
	switch e.Status {
	case statusRefused, statusFailed, statusExpired:
		return true
	case statusConfirmed:
		return false
	}
	d, err := p.chain.Tx(ctx, e.TxID)
	switch {
	case err == nil && d.Code == 0:
		e.Status, e.Height = statusConfirmed, d.Height
		_ = p.ledger.put(e)
		return false
	case err == nil:
		e.Status, e.Height, e.Error = statusFailed, d.Height, fmt.Sprintf("code %d: %s", d.Code, d.RawLog)
		_ = p.ledger.put(e)
		return true
	case errors.Is(err, wallet.ErrTransactionNotFound) && uint64(tip) > e.Timeout+expiryMargin:
		e.Status = statusExpired
		_ = p.ledger.put(e)
		return true
	}
	return false
}

// txStatus is gettransaction's view of one send.
type txStatus struct {
	Entry         *entry
	Detail        *wallet.TransactionDetail
	Confirmations int64
}

// lookup says what became of txid: from the chain, with the ledger's
// record of what it paid when this helper sent it.
func (p *payer) lookup(ctx context.Context, txid string) (*txStatus, error) {
	txid = strings.ToUpper(strings.TrimSpace(txid))
	if len(txid) != 64 {
		return nil, newRPCError(rpcInvalidParameter, "txid must be 64 hex characters")
	}
	if _, err := hex.DecodeString(txid); err != nil {
		return nil, newRPCError(rpcInvalidParameter, "txid must be 64 hex characters")
	}
	tip, err := p.chain.Height(ctx)
	if err != nil {
		return nil, newRPCError(rpcMiscError, "reading the chain's height: %v", err)
	}
	p.mu.Lock()
	e := p.ledger.byTx(txid)
	p.mu.Unlock()
	d, err := p.chain.Tx(ctx, txid)
	switch {
	case err == nil:
		st := &txStatus{Entry: e, Detail: d, Confirmations: tip - d.Height + 1}
		if d.Code != 0 {
			st.Confirmations = -1
		}
		if e != nil {
			p.mu.Lock()
			p.dead(ctx, e, tip)
			p.mu.Unlock()
		}
		return st, nil
	case errors.Is(err, wallet.ErrTransactionNotFound):
		if e == nil {
			return nil, newRPCError(rpcInvalidAddress, "Invalid or non-wallet transaction id")
		}
		p.mu.Lock()
		gone := p.dead(ctx, e, tip)
		p.mu.Unlock()
		st := &txStatus{Entry: e}
		if gone {
			st.Confirmations = -1
		}
		return st, nil
	default:
		return nil, newRPCError(rpcMiscError, "looking up %s: %v", txid, err)
	}
}
