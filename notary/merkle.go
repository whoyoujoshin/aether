// Package notary is Aether's notary (docs/NOTARY.md): a hash an agent
// gives is put, with the others gathered over a few seconds, into a
// Merkle tree, and the tree's root is written on aether-1 in the memo of
// one transaction from the notary's account to itself. A receipt is the
// leaf, its audit path to the root and that transaction: anyone can check
// it from the chain alone, without trusting the notary's server.
//
// The tree is RFC 6962's (RFC 9162 §2.1): a leaf is SHA-256(0x00 ||
// data), an interior node SHA-256(0x01 || left || right), and a tree of n
// leaves splits at the largest power of two below n. The data of a leaf
// is the 32-byte hash notarized followed by the agent it names, if any.
//
// Nothing here is imported by aetherd: it's off chain.
package notary

import (
	"crypto/sha256"
	"errors"
)

// Hash is a SHA-256 digest.
type Hash = [32]byte

// MaxAgentLength is the longest agent a leaf may name.
const MaxAgentLength = 128

// Leaf is the leaf for hash, naming agent ("" for none): SHA-256(0x00 ||
// hash || agent). hash is a fixed 32 bytes, so the agent is the rest and
// no two (hash, agent) pairs share a leaf.
func Leaf(hash Hash, agent string) Hash {
	h := sha256.New()
	h.Write([]byte{0x00})
	h.Write(hash[:])
	h.Write([]byte(agent))
	var out Hash
	copy(out[:], h.Sum(nil))
	return out
}

// node is an interior node: SHA-256(0x01 || left || right).
func node(left, right Hash) Hash {
	h := sha256.New()
	h.Write([]byte{0x01})
	h.Write(left[:])
	h.Write(right[:])
	var out Hash
	copy(out[:], h.Sum(nil))
	return out
}

// split is the largest power of two smaller than n (n > 1).
func split(n int) int {
	k := 1
	for k<<1 < n {
		k <<= 1
	}
	return k
}

// ErrEmpty is a tree with no leaves.
var ErrEmpty = errors.New("a tree needs at least one leaf")

// Root is the root of the tree over leaves (RFC 9162's MTH).
func Root(leaves []Hash) (Hash, error) {
	if len(leaves) == 0 {
		return Hash{}, ErrEmpty
	}
	return mth(leaves), nil
}

func mth(d []Hash) Hash {
	if len(d) == 1 {
		return d[0]
	}
	k := split(len(d))
	return node(mth(d[:k]), mth(d[k:]))
}

// Path is the audit path of leaf index in the tree over leaves, from the
// leaf up (RFC 9162's PATH).
func Path(leaves []Hash, index int) ([]Hash, error) {
	if len(leaves) == 0 {
		return nil, ErrEmpty
	}
	if index < 0 || index >= len(leaves) {
		return nil, errors.New("index outside the tree")
	}
	return path(leaves, index), nil
}

func path(d []Hash, m int) []Hash {
	if len(d) == 1 {
		return nil
	}
	k := split(len(d))
	if m < k {
		return append(path(d[:k], m), mth(d[k:]))
	}
	return append(path(d[k:], m-k), mth(d[:k]))
}

// RootFromPath is the root that leaf, at index in a tree of size leaves,
// leads to along path (RFC 9162 §2.1.3.2). An error means the path can't
// belong to such a tree at all.
func RootFromPath(leaf Hash, index, size uint64, path []Hash) (Hash, error) {
	if size == 0 || index >= size {
		return Hash{}, errors.New("index outside the tree")
	}
	fn, sn := index, size-1
	r := leaf
	for _, p := range path {
		if sn == 0 {
			return Hash{}, errors.New("the path is longer than the tree is deep")
		}
		if fn&1 == 1 || fn == sn {
			r = node(p, r)
			if fn&1 == 0 {
				for fn&1 == 0 && fn != 0 {
					fn >>= 1
					sn >>= 1
				}
			}
		} else {
			r = node(r, p)
		}
		fn >>= 1
		sn >>= 1
	}
	if sn != 0 {
		return Hash{}, errors.New("the path is shorter than the tree is deep")
	}
	return r, nil
}
