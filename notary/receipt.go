package notary

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/whoyoujoshin/aether/wallet"
)

// MemoPrefix starts the memo of every anchoring transaction:
// "notary:v1:<root, 64 lowercase hex>:<leaves>".
const MemoPrefix = "notary:v1:"

// Memo is the memo that anchors a tree of size leaves with root.
func Memo(root Hash, size int) string {
	return MemoPrefix + hex.EncodeToString(root[:]) + ":" + strconv.Itoa(size)
}

// ParseMemo reads a memo Memo wrote.
func ParseMemo(memo string) (Hash, uint64, error) {
	rest, ok := strings.CutPrefix(memo, MemoPrefix)
	if !ok {
		return Hash{}, 0, errors.New("not a notary memo")
	}
	rootHex, sizeText, ok := strings.Cut(rest, ":")
	if !ok {
		return Hash{}, 0, errors.New("a notary memo names a root and a size")
	}
	root, err := ParseHash(rootHex)
	if err != nil {
		return Hash{}, 0, err
	}
	if rootHex != strings.ToLower(rootHex) {
		return Hash{}, 0, errors.New("the root must be lowercase hex")
	}
	size, err := strconv.ParseUint(sizeText, 10, 64)
	if err != nil || size == 0 || strconv.FormatUint(size, 10) != sizeText {
		return Hash{}, 0, errors.New("the size must be a positive whole number")
	}
	return root, size, nil
}

// ParseHash reads 64 hex digits (either case) into a hash.
func ParseHash(s string) (Hash, error) {
	var h Hash
	if len(s) != 64 {
		return h, fmt.Errorf("a hash is 64 hex digits (SHA-256), not %d characters", len(s))
	}
	if _, err := hex.Decode(h[:], []byte(s)); err != nil {
		return h, errors.New("a hash is 64 hex digits (SHA-256)")
	}
	return h, nil
}

// CheckAgent says whether agent may be named in a leaf: at most
// MaxAgentLength printable ASCII characters, e.g. an aether1 address or
// an ERC-8004 agent as chainId:agentId. "" names none.
func CheckAgent(agent string) error {
	if len(agent) > MaxAgentLength {
		return fmt.Errorf("agent is at most %d characters", MaxAgentLength)
	}
	for _, c := range agent {
		if c < 0x21 || c > 0x7e {
			return errors.New("agent must be printable ASCII without spaces")
		}
	}
	return nil
}

// ReceiptVersion is the version of the receipt format.
const ReceiptVersion = 1

// Receipt proves a hash was in a tree whose root aether-1 recorded at a
// height. Hashes are lowercase hex.
type Receipt struct {
	Version int    `json:"version"`
	Hash    string `json:"hash"`
	Agent   string `json:"agent,omitempty"`
	// Leaf is Leaf(Hash, Agent); Index its place among TreeSize leaves.
	Leaf     string   `json:"leaf"`
	Index    uint64   `json:"index"`
	TreeSize uint64   `json:"treeSize"`
	Path     []string `json:"path"`
	Root     string   `json:"root"`
	// ChainID, TxHash, Height and Time say where the root is written:
	// the memo of TxHash, a send from Notary to itself.
	ChainID string `json:"chainId"`
	TxHash  string `json:"txHash"`
	Height  int64  `json:"height"`
	Time    string `json:"time,omitempty"`
	Notary  string `json:"notary"`
}

// NewReceipt is the receipt for leaf index of leaves, before its anchoring
// transaction is known (the caller fills in ChainID through Notary).
func NewReceipt(hash Hash, agent string, leaves []Hash, index int) (Receipt, error) {
	if leaves[index] != Leaf(hash, agent) {
		return Receipt{}, errors.New("the leaf isn't that hash and agent")
	}
	root, err := Root(leaves)
	if err != nil {
		return Receipt{}, err
	}
	p, err := Path(leaves, index)
	if err != nil {
		return Receipt{}, err
	}
	r := Receipt{
		Version:  ReceiptVersion,
		Hash:     hex.EncodeToString(hash[:]),
		Agent:    agent,
		Leaf:     hex.EncodeToString(leaves[index][:]),
		Index:    uint64(index),
		TreeSize: uint64(len(leaves)),
		Path:     make([]string, len(p)),
		Root:     hex.EncodeToString(root[:]),
	}
	for i, h := range p {
		r.Path[i] = hex.EncodeToString(h[:])
	}
	return r, nil
}

// CheckProof checks the receipt on its own: its leaf is its hash and
// agent, and its path leads from the leaf to its root. It says nothing
// about the chain (CheckAnchor does).
func (r Receipt) CheckProof() error {
	if r.Version != ReceiptVersion {
		return fmt.Errorf("receipt version %d isn't %d", r.Version, ReceiptVersion)
	}
	hash, err := ParseHash(r.Hash)
	if err != nil {
		return fmt.Errorf("hash: %w", err)
	}
	if err := CheckAgent(r.Agent); err != nil {
		return err
	}
	leaf, err := ParseHash(r.Leaf)
	if err != nil {
		return fmt.Errorf("leaf: %w", err)
	}
	if leaf != Leaf(hash, r.Agent) {
		return errors.New("the leaf isn't SHA-256(0x00 || hash || agent)")
	}
	path := make([]Hash, len(r.Path))
	for i, s := range r.Path {
		if path[i], err = ParseHash(s); err != nil {
			return fmt.Errorf("path[%d]: %w", i, err)
		}
	}
	root, err := ParseHash(r.Root)
	if err != nil {
		return fmt.Errorf("root: %w", err)
	}
	got, err := RootFromPath(leaf, r.Index, r.TreeSize, path)
	if err != nil {
		return err
	}
	if got != root {
		return errors.New("the path doesn't lead to the root")
	}
	return nil
}

// Anchor is what the chain says about a receipt's transaction (from
// wallet.TransactionDetail).
type Anchor struct {
	Height    int64
	Code      uint32
	Memo      string
	Timestamp string
	// Sends are the transaction's transfers.
	Sends []Send
}

// Send is one transfer in a transaction.
type Send struct{ From, To string }

// CheckAnchor checks the transaction the receipt names against what the
// chain returned for it: it succeeded, at the receipt's height, sent from
// the receipt's notary to itself, and its memo is the receipt's root and
// tree size. It doesn't say whether the notary is one the caller trusts.
func (r Receipt) CheckAnchor(a Anchor) error {
	if a.Code != 0 {
		return fmt.Errorf("the transaction failed (code %d)", a.Code)
	}
	if a.Height != r.Height {
		return fmt.Errorf("the transaction is at height %d, the receipt says %d", a.Height, r.Height)
	}
	root, size, err := ParseMemo(a.Memo)
	if err != nil {
		return fmt.Errorf("the transaction's memo: %w", err)
	}
	if hex.EncodeToString(root[:]) != strings.ToLower(r.Root) || size != r.TreeSize {
		return errors.New("the transaction's memo names another root or size")
	}
	if r.Notary == "" {
		return errors.New("the receipt names no notary")
	}
	for _, s := range a.Sends {
		if s.From == r.Notary && s.To == r.Notary {
			return nil
		}
	}
	return errors.New("the transaction isn't a send from the notary to itself")
}

// AnchorOf is what CheckAnchor needs from a transaction as a node returns
// it.
func AnchorOf(tx *wallet.TransactionDetail) Anchor {
	a := Anchor{Height: tx.Height, Code: tx.Code, Memo: tx.Memo, Timestamp: tx.Timestamp}
	for _, t := range tx.Transfers {
		a.Sends = append(a.Sends, Send{From: t.From, To: t.To})
	}
	return a
}

// Result is a receipt checked against the chain.
type Result struct {
	// Valid: Proof, Anchored and TrustedNotary all hold.
	Valid bool `json:"valid"`
	// Proof: the path leads from the hash (and agent) to the root.
	Proof bool `json:"proof"`
	// Anchored: the root and tree size are the memo of a successful send
	// from the receipt's notary to itself, at the receipt's height.
	Anchored bool `json:"anchored"`
	// TrustedNotary: the notary is one the checker trusts.
	TrustedNotary bool     `json:"trustedNotary"`
	Notary        string   `json:"notary,omitempty"`
	Height        int64    `json:"height,omitempty"`
	Time          string   `json:"time,omitempty"`
	Problems      []string `json:"problems,omitempty"`
}

// Check checks r on chainID, reading its transaction with lookup
// (wallet.ErrTransactionNotFound for one in no block), and trusting the
// notaries trusted says yes to.
func Check(r Receipt, chainID string, lookup func(hash string) (*wallet.TransactionDetail, error), trusted func(notary string) bool) Result {
	out := Result{Notary: r.Notary, TrustedNotary: r.Notary != "" && trusted(r.Notary)}
	if err := r.CheckProof(); err != nil {
		out.Problems = append(out.Problems, "proof: "+err.Error())
	} else {
		out.Proof = true
	}
	switch {
	case r.ChainID != chainID:
		out.Problems = append(out.Problems, fmt.Sprintf("the receipt is for chain %q, not %s", r.ChainID, chainID))
	case r.TxHash == "":
		out.Problems = append(out.Problems, "the receipt names no transaction")
	default:
		tx, err := lookup(r.TxHash)
		switch {
		case errors.Is(err, wallet.ErrTransactionNotFound):
			out.Problems = append(out.Problems, "the transaction is in no block")
		case err != nil:
			out.Problems = append(out.Problems, "couldn't read the transaction: "+err.Error())
		default:
			if err := r.CheckAnchor(AnchorOf(tx)); err != nil {
				out.Problems = append(out.Problems, "anchor: "+err.Error())
			} else {
				out.Anchored, out.Height, out.Time = true, tx.Height, tx.Timestamp
			}
		}
	}
	if !out.TrustedNotary {
		out.Problems = append(out.Problems, "the notary "+r.Notary+" isn't one this checker trusts")
	}
	out.Valid = out.Proof && out.Anchored && out.TrustedNotary
	return out
}

// Known lists, by chain ID, every account the Aether notary has used
// (docs/NOTARY.md, "The notary's account"). Receipts from an earlier one
// still check.
var Known = map[string][]string{
	"aether-1": {
		// From 2026-12-20, block 257,342 (opened by the opener in EF0A5832…4B19).
		"aether15aymgl76wkvlnnf5vkqe7738jp4e2dudsfyv5pmw7h8gjjcqw23qxu6v8j",
	},
}

// IsKnown says whether addr is one of chainID's notary accounts in Known.
func IsKnown(chainID, addr string) bool {
	for _, a := range Known[chainID] {
		if a == addr {
			return true
		}
	}
	return false
}
