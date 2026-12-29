package notary

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/whoyoujoshin/aether/wallet"
)

// These pass: they pin down what a forged receipt would have to get past.

func rtLeaves(n int) []Hash {
	out := make([]Hash, n)
	for i := range out {
		out[i] = Leaf(sha256.Sum256([]byte(fmt.Sprintf("doc %d", i))), "")
	}
	return out
}

// For every tree up to 33 leaves: a path verifies only with the tree's own
// size, never when it is cut short or padded, and never for an index
// outside the tree.
func TestRedteam_PathBindsSizeAndLength(t *testing.T) {
	for n := 1; n <= 33; n++ {
		leaves := rtLeaves(n)
		root, _ := Root(leaves)
		for i := 0; i < n; i++ {
			p, _ := Path(leaves, i)
			if got, err := RootFromPath(leaves[i], uint64(i), uint64(n), p); err != nil || got != root {
				t.Fatalf("n=%d i=%d: the true path doesn't verify", n, i)
			}
			if len(p) > 0 {
				if got, err := RootFromPath(leaves[i], uint64(i), uint64(n), p[:len(p)-1]); err == nil && got == root {
					t.Fatalf("n=%d i=%d: a path cut short verified", n, i)
				}
			}
			if got, err := RootFromPath(leaves[i], uint64(i), uint64(n), append(append([]Hash{}, p...), root)); err == nil && got == root {
				t.Fatalf("n=%d i=%d: a padded path verified", n, i)
			}
			if _, err := RootFromPath(leaves[i], uint64(n), uint64(n), p); err == nil {
				t.Fatalf("n=%d: index == size verified", n)
			}
			if _, err := RootFromPath(leaves[i], uint64(i), 0, p); err == nil {
				t.Fatalf("size 0 verified")
			}
		}
	}
}

// An interior node can't stand in for a leaf (the 0x00/0x01 prefixes), nor
// a 64-byte leaf for a node: a receipt whose "leaf" is a subtree's root is
// refused, because its leaf must be SHA-256(0x00 || hash || agent).
func TestRedteam_InteriorNodeIsNoLeaf(t *testing.T) {
	leaves := rtLeaves(4)
	root, _ := Root(leaves)
	left := node(leaves[0], leaves[1]) // an interior node of the anchored tree
	right := node(leaves[2], leaves[3])
	// As a proof, "left at index 0 of a 2-leaf tree" does lead to the root.
	if got, _ := RootFromPath(left, 0, 2, []Hash{right}); got != root {
		t.Fatal("setup")
	}
	// The forger wants a (hash, agent) whose leaf is that node: the node is
	// SHA-256(0x01 || l0 || l1), so hash = l0 and agent = l1's bytes would
	// need prefix 0x00. CheckProof recomputes the leaf with 0x00.
	r := Receipt{Version: 1, Hash: hex.EncodeToString(leaves[0][:]), Agent: "", Leaf: hex.EncodeToString(left[:]),
		Index: 0, TreeSize: 2, Path: []string{hex.EncodeToString(right[:])}, Root: hex.EncodeToString(root[:])}
	if err := r.CheckProof(); err == nil {
		t.Fatal("an interior node was accepted as a leaf")
	}
}

// Only a successful send from a trusted notary to itself anchors: someone
// else's memo, a payment to the notary, a failed transaction, another
// height or a loosely written memo don't.
func TestRedteam_AnchorNeedsTheNotarysOwnSend(t *testing.T) {
	const notaryAddr, mallory = "aether1notary", "aether1mallory"
	h := sha256.Sum256([]byte("backdated"))
	leaves := []Hash{Leaf(h, "")}
	r, err := NewReceipt(h, "", leaves, 0)
	if err != nil {
		t.Fatal(err)
	}
	r.ChainID, r.TxHash, r.Height, r.Notary = "aether-1", "AA", 50, notaryAddr
	root, _ := Root(leaves)
	good := wallet.TransactionDetail{Hash: "AA", Height: 50, Memo: Memo(root, 1),
		Transfers: []wallet.Transfer{{From: notaryAddr, To: notaryAddr}}}
	trusted := func(a string) bool { return a == notaryAddr }
	check := func(tx wallet.TransactionDetail, rc Receipt) Result {
		return Check(rc, "aether-1", func(string) (*wallet.TransactionDetail, error) { return &tx, nil }, trusted)
	}
	if !check(good, r).Valid {
		t.Fatal("setup: the honest receipt must verify")
	}
	cases := map[string]func(tx *wallet.TransactionDetail, rc *Receipt){
		"mallory's own self-send with a notary memo": func(tx *wallet.TransactionDetail, _ *Receipt) {
			tx.Transfers = []wallet.Transfer{{From: mallory, To: mallory}}
		},
		"mallory's payment to the notary with a notary memo": func(tx *wallet.TransactionDetail, _ *Receipt) {
			tx.Transfers = []wallet.Transfer{{From: mallory, To: notaryAddr}}
		},
		"the notary paying someone else": func(tx *wallet.TransactionDetail, _ *Receipt) {
			tx.Transfers = []wallet.Transfer{{From: notaryAddr, To: mallory}}
		},
		"a receipt naming mallory as the notary": func(tx *wallet.TransactionDetail, rc *Receipt) {
			tx.Transfers = []wallet.Transfer{{From: mallory, To: mallory}}
			rc.Notary = mallory
		},
		"a failed transaction":      func(tx *wallet.TransactionDetail, _ *Receipt) { tx.Code = 5 },
		"an earlier claimed height": func(_ *wallet.TransactionDetail, rc *Receipt) { rc.Height = 10 },
		"another chain":             func(_ *wallet.TransactionDetail, rc *Receipt) { rc.ChainID = "aether-rc-x" },
		"a memo with trailing text": func(tx *wallet.TransactionDetail, _ *Receipt) { tx.Memo += ":x" },
		"a memo with a padded size": func(tx *wallet.TransactionDetail, _ *Receipt) { tx.Memo = Memo(root, 1)[:len(Memo(root, 1))-1] + "01" },
		"a memo with a signed size": func(tx *wallet.TransactionDetail, _ *Receipt) { tx.Memo = Memo(root, 1)[:len(Memo(root, 1))-1] + "+1" },
		"an upper-case root in the memo": func(tx *wallet.TransactionDetail, _ *Receipt) {
			tx.Memo = MemoPrefix + hex.EncodeToString(root[:])[:62] + "AB:1"
		},
	}
	for name, change := range cases {
		tx, rc := good, r
		tx.Transfers = append([]wallet.Transfer(nil), good.Transfers...)
		change(&tx, &rc)
		if res := check(tx, rc); res.Valid {
			t.Errorf("%s: verified", name)
		}
	}
}
