package notary

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func leavesN(n int) []Hash {
	out := make([]Hash, n)
	for i := range out {
		out[i] = Leaf(sha256.Sum256([]byte(fmt.Sprint("doc", i))), "")
	}
	return out
}

// A tree of one leaf is the leaf; two is node(a, b); three splits 2 + 1.
func TestRoot_SmallTrees(t *testing.T) {
	l := leavesN(3)
	if r, _ := Root(l[:1]); r != l[0] {
		t.Fatal("one leaf: root isn't the leaf")
	}
	if r, _ := Root(l[:2]); r != node(l[0], l[1]) {
		t.Fatal("two leaves")
	}
	if r, _ := Root(l); r != node(node(l[0], l[1]), l[2]) {
		t.Fatal("three leaves")
	}
	if _, err := Root(nil); err == nil {
		t.Fatal("empty tree accepted")
	}
}

// RFC 6962's leaf and node prefixes: a leaf of the empty string and the
// node over two of them, as other RFC 6962 implementations compute them.
func TestHashes_RFC6962Prefixes(t *testing.T) {
	empty := sha256.Sum256([]byte{0x00})
	if hex.EncodeToString(empty[:]) != "6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d" {
		t.Fatal("SHA-256(0x00) changed")
	}
	want := sha256.Sum256(append(append([]byte{0x01}, empty[:]...), empty[:]...))
	if node(empty, empty) != want {
		t.Fatal("node prefix")
	}
}

// Every leaf of every tree from 1 to 33 leaves has a path that leads to
// the root, and from no other index or leaf. (A path alone doesn't fix the
// tree's size: the anchoring memo does, checked by CheckAnchor.)
func TestPath_EveryLeaf(t *testing.T) {
	for n := 1; n <= 33; n++ {
		l := leavesN(n)
		root, _ := Root(l)
		for i := 0; i < n; i++ {
			p, err := Path(l, i)
			if err != nil {
				t.Fatal(err)
			}
			got, err := RootFromPath(l[i], uint64(i), uint64(n), p)
			if err != nil || got != root {
				t.Fatalf("n=%d i=%d: %v", n, i, err)
			}
			if n > 1 {
				if got, err := RootFromPath(l[i], uint64((i+1)%n), uint64(n), p); err == nil && got == root {
					t.Fatalf("n=%d i=%d: the path also fits index %d", n, i, (i+1)%n)
				}
				if got, err := RootFromPath(l[(i+1)%n], uint64(i), uint64(n), p); err == nil && got == root {
					t.Fatalf("n=%d i=%d: another leaf fits the path", n, i)
				}
			}
		}
	}
}

func TestRootFromPath_Refuses(t *testing.T) {
	l := leavesN(5)
	p, _ := Path(l, 2)
	if _, err := RootFromPath(l[2], 5, 5, p); err == nil {
		t.Fatal("index past the size")
	}
	if _, err := RootFromPath(l[2], 2, 5, append(p, l[0])); err == nil {
		t.Fatal("a path too long")
	}
	if _, err := RootFromPath(l[2], 2, 5, p[:len(p)-1]); err == nil {
		t.Fatal("a path too short")
	}
}

func TestLeaf_AgentBound(t *testing.T) {
	h := sha256.Sum256([]byte("x"))
	if Leaf(h, "") == Leaf(h, "8453:1237117") {
		t.Fatal("the agent doesn't change the leaf")
	}
	if err := CheckAgent("8453:1237117"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"has space", "tab\t", "é", strings.Repeat("a", MaxAgentLength+1)} {
		if CheckAgent(bad) == nil {
			t.Fatalf("agent %q accepted", bad)
		}
	}
}

func TestMemo_RoundTrip(t *testing.T) {
	root := sha256.Sum256([]byte("root"))
	m := Memo(root, 17)
	got, size, err := ParseMemo(m)
	if err != nil || got != root || size != 17 {
		t.Fatalf("%s: %v", m, err)
	}
	for _, bad := range []string{
		"hello",
		MemoPrefix + hex.EncodeToString(root[:]),
		MemoPrefix + strings.ToUpper(hex.EncodeToString(root[:])) + ":17",
		MemoPrefix + hex.EncodeToString(root[:]) + ":0",
		MemoPrefix + hex.EncodeToString(root[:]) + ":017",
		MemoPrefix + hex.EncodeToString(root[:]) + ":-1",
		MemoPrefix + "zz:1",
	} {
		if _, _, err := ParseMemo(bad); err == nil {
			t.Fatalf("memo %q accepted", bad)
		}
	}
}

// A receipt's proof and anchor check out, survive a JSON round trip, and
// any change to the hash, agent, path, index, root or transaction fails.
func TestReceipt_Checks(t *testing.T) {
	const notary = "aether1notary"
	hashes := make([]Hash, 7)
	agents := []string{"", "8453:1237117", "", "aether1x", "", "", "1:56977"}
	leaves := make([]Hash, 7)
	for i := range hashes {
		hashes[i] = sha256.Sum256([]byte(fmt.Sprint("file", i)))
		leaves[i] = Leaf(hashes[i], agents[i])
	}
	root, _ := Root(leaves)
	anchor := Anchor{Height: 100, Memo: Memo(root, 7), Timestamp: "2026-12-20T15:00:00Z", Sends: []Send{{From: notary, To: "aether1feecollector"}, {From: notary, To: notary}}}
	for i := range hashes {
		r, err := NewReceipt(hashes[i], agents[i], leaves, i)
		if err != nil {
			t.Fatal(err)
		}
		r.ChainID, r.TxHash, r.Height, r.Time, r.Notary = "aether-1", "ABC", 100, anchor.Timestamp, notary
		b, _ := json.Marshal(r)
		var back Receipt
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		if err := back.CheckProof(); err != nil {
			t.Fatalf("leaf %d: %v", i, err)
		}
		if err := back.CheckAnchor(anchor); err != nil {
			t.Fatalf("leaf %d anchor: %v", i, err)
		}

		bad := []func(*Receipt){
			func(r *Receipt) { r.Hash = hex.EncodeToString(hashes[(i+1)%7][:]) },
			func(r *Receipt) { r.Agent = "someone" },
			func(r *Receipt) { r.Index = (r.Index + 1) % r.TreeSize },
			func(r *Receipt) { r.Root = r.Leaf },
			func(r *Receipt) { r.Path[0] = r.Leaf },
			func(r *Receipt) { r.Path = r.Path[1:] },
			func(r *Receipt) { r.Version = 2 },
		}
		for j, f := range bad {
			c := back
			c.Path = append([]string(nil), back.Path...)
			f(&c)
			if c.CheckProof() == nil {
				t.Fatalf("leaf %d: change %d passed the proof check", i, j)
			}
		}
		anchors := []Anchor{
			{Height: 100, Code: 5, Memo: anchor.Memo, Sends: anchor.Sends},
			{Height: 101, Memo: anchor.Memo, Sends: anchor.Sends},
			{Height: 100, Memo: Memo(leaves[0], 7), Sends: anchor.Sends},
			{Height: 100, Memo: Memo(root, 8), Sends: anchor.Sends},
			{Height: 100, Memo: anchor.Memo, Sends: []Send{{From: "aether1other", To: notary}}},
			{Height: 100, Memo: anchor.Memo, Sends: []Send{{From: notary, To: "aether1other"}}},
		}
		grown := back
		grown.TreeSize++
		if grown.CheckAnchor(anchor) == nil {
			t.Fatalf("leaf %d: a size the memo doesn't name passed", i)
		}
		for j, a := range anchors {
			if back.CheckAnchor(a) == nil {
				t.Fatalf("leaf %d: anchor %d passed", i, j)
			}
		}
	}
	if _, err := NewReceipt(hashes[0], "someone", leaves, 0); err == nil {
		t.Fatal("a receipt for a leaf that isn't there")
	}
}

// The test vectors of RFC 6962's reference implementation
// (certificate-transparency): eight leaves and the roots of their first
// 1..8.
func TestRoot_RFC6962Vectors(t *testing.T) {
	data := []string{"", "00", "10", "2021", "3031", "40414243", "5051525354555657", "606162636465666768696a6b6c6d6e6f"}
	roots := []string{
		"6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d",
		"fac54203e7cc696cf0dfcb42c92a1d9dbaf70ad9e621f4bd8d98662f00e3c125",
		"aeb6bcfe274b70a14fb067a5e5578264db0fa9b51af5e0ba159158f329e06e77",
		"d37ee418976dd95753c1c73862b9398fa2a2cf9b4ff0fdfe8b30cd95209614b7",
		"4e3bbb1f7b478dcfe71fb631631519a3bca12c9aefca1612bfce4c13a86264d4",
		"76e67dadbcdf1e10e1b74ddc608abd2f98dfb16fbce75277b5232a127f2087ef",
		"ddb89be403809e325750d3d263cd78929c2942b7942a34b77e122c9594a74c8c",
		"5dc9da79a70659a9ad559cb701ded9a2ab9d823aad2f4960cfe370eff4604328",
	}
	leaves := make([]Hash, len(data))
	for i, d := range data {
		b, _ := hex.DecodeString(d)
		leaves[i] = sha256.Sum256(append([]byte{0x00}, b...))
	}
	for n := 1; n <= len(leaves); n++ {
		r, _ := Root(leaves[:n])
		if got := hex.EncodeToString(r[:]); got != roots[n-1] {
			t.Fatalf("%d leaves: root %s, want %s", n, got, roots[n-1])
		}
	}
}
