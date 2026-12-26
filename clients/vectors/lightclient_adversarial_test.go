package vectors

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/crypto/ed25519"
	cmtcrypto "github.com/cometbft/cometbft/proto/tendermint/crypto"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cometbft/cometbft/types"
	ics23 "github.com/cosmos/ics23/go"
	"github.com/stretchr/testify/require"
)

// The adversarial half of clients/testdata/lightclient.json: blocks, proofs
// and signatures made to be refused (or, where the chain's own code accepts
// something surprising, to be accepted the same way). As everywhere in the
// file, the expected answer is never written by hand: it is what CometBFT's
// light verifier, the SDK store's proof runtime and CometBFT's ed25519
// verification answer, and the build fails if a forgery isn't refused by
// them.

// ---- headers and commits

func lcAdversarialCases(t *testing.T, s *lcSyn,
	add func(name string, trusted, height int64, forged *types.LightBlock, expect string, tweak func(*lcCase)),
	scenario func(name string, trust, target int64, overrides map[string]string, expect string)) {
	timeOf := func(h int64) time.Time { return s.blocks[h].Time }
	nilFlag := cmtproto.BlockIDFlagNil

	// An absent entry is empty: CometBFT refuses a commit whose absent
	// entries carry anything, counted or not.
	padded := lcCopy(t, s.blocks[9]) // validator 3 is absent at 9
	padded.Commit.Signatures[2].ValidatorAddress = padded.ValidatorSet.Validators[2].Address
	padded.Commit.Signatures[2].Signature = bytes.Repeat([]byte{1}, 64)
	add("an absent entry that carries an address and a signature", 8, 9, padded, "invalid_commit", nil)
	timed := lcCopy(t, s.blocks[9])
	timed.Commit.Signatures[2].Timestamp = timeOf(9)
	add("an absent entry that carries a time", 8, 9, timed, "invalid_commit", nil)

	// Flags are not signed over on their own: what is signed says which
	// block (or none), so a relabelled vote no longer verifies or counts.
	asCommit := s.make(6, lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{1: nilFlag}})
	asCommit.Commit.Signatures[0].BlockIDFlag = types.BlockIDFlagCommit
	add("a nil precommit relabelled as a commit", 5, 6, asCommit, "bad_signature", nil)
	asNil := lcCopy(t, s.blocks[6])
	asNil.Commit.Signatures[0].BlockIDFlag = types.BlockIDFlagNil
	add("a commit vote relabelled as nil: it no longer counts", 5, 6, asNil, "insufficient_voting_power", nil)
	lateRelabel := lcCopy(t, s.blocks[7]) // validator 3 precommits nil at 7, after 80 of 100 commit
	lateRelabel.Commit.Signatures[2].BlockIDFlag = types.BlockIDFlagCommit
	add("a nil precommit relabelled as a commit after two thirds is already reached (never read, as in CometBFT)", 6, 7, lateRelabel, "ok", nil)
	renamed := lcCopy(t, s.blocks[6])
	renamed.Commit.Signatures[0].ValidatorAddress = s.key(7).PubKey().Address()
	add("a valid signature attributed to an address outside the set", 5, 6, renamed, "invalid_commit", nil)

	// Everything a vote signs.
	rounded := lcCopy(t, s.blocks[6])
	rounded.Commit.Round = 1
	add("the commit's round changed", 5, 6, rounded, "bad_signature", nil)
	parts := lcCopy(t, s.blocks[6])
	parts.Commit.BlockID.PartSetHeader.Hash[0] ^= 0x01
	add("the commit's part-set hash changed", 5, 6, parts, "bad_signature", nil)
	total := lcCopy(t, s.blocks[6])
	total.Commit.BlockID.PartSetHeader.Total = 2
	add("the commit's part count changed", 5, 6, total, "bad_signature", nil)

	// Signature sizes and ed25519's malleable form.
	long := lcCopy(t, s.blocks[6])
	long.Commit.Signatures[2].Signature = append(long.Commit.Signatures[2].Signature, 0)
	add("a 65-byte signature in an entry that is never read (as in CometBFT, whose size limit is that of its largest key type)", 5, 6, long, "ok", nil)
	longRead := lcCopy(t, s.blocks[6])
	longRead.Commit.Signatures[0].Signature = append(longRead.Commit.Signatures[0].Signature, 0)
	add("a 65-byte signature in an entry that is read", 5, 6, longRead, "bad_signature", nil)
	huge := lcCopy(t, s.blocks[6])
	huge.Commit.Signatures[2].Signature = make([]byte, types.MaxSignatureSize+1)
	add("a signature above CometBFT's size limit, in an entry that is never read", 5, 6, huge, "invalid_commit", nil)
	missing := lcCopy(t, s.blocks[6])
	missing.Commit.Signatures[2].Signature = nil
	add("a commit entry with no signature, never read", 5, 6, missing, "invalid_commit", nil)
	clipped := lcCopy(t, s.blocks[6])
	clipped.Commit.Signatures[2].Signature = clipped.Commit.Signatures[2].Signature[:63]
	add("a 63-byte signature in an entry that is never read (as in CometBFT: only its presence is checked)", 5, 6, clipped, "ok", nil)
	clippedRead := lcCopy(t, s.blocks[6])
	clippedRead.Commit.Signatures[0].Signature = clippedRead.Commit.Signatures[0].Signature[:63]
	add("a 63-byte signature in an entry that is read", 5, 6, clippedRead, "bad_signature", nil)
	malleable := lcCopy(t, s.blocks[6])
	sig := malleable.Commit.Signatures[0].Signature
	sPlusL := new(big.Int).Add(new(big.Int).SetBytes(edReverse(sig[32:])), edL)
	copy(sig[32:], edReverse(sPlusL.FillBytes(make([]byte, 32))))
	add("a signature with the group order added to s (ed25519's malleable twin)", 5, 6, malleable, "bad_signature", nil)

	// Time, at its edges.
	// Found by the differential run. CometBFT checks a commit of two or
	// more entries as a batch: who signed and how much power they hold
	// first, the signatures themselves after. So a block the trusted
	// validators hold too little of is "look for one in between" whether
	// or not one of its signatures is also broken; and the trusting period
	// is judged before anything in the new block.
	broken := lcCopy(t, s.blocks[31]) // of the validators trusted at 24, only validator 5 (30 of 100) is in 31's set
	broken.Commit.Signatures[1].Signature[5] ^= 0x01
	add("skipping to a block the trusted validators hold too little of, one of their signatures also broken", 24, 31, broken, "insufficient_trust", nil)
	otherRound := lcCopy(t, s.blocks[29])
	otherRound.Commit.Round = 1
	add("skipping to a block the trusted validators hold too little of, its round also changed", 18, 29, otherRound, "insufficient_trust", nil)
	cut := lcCopy(t, s.blocks[33])
	cut.Commit.Signatures[1].ValidatorAddress = cut.Commit.Signatures[1].ValidatorAddress[:10]
	add("a commit entry with half an address", 18, 33, cut, "invalid_commit", nil)
	add("a commit entry with half an address, the trusted header past its period: the period is judged first", 18, 33, cut, "trust_expired", func(c *lcCase) {
		c.Now = timeOf(18).Add(lcPeriod).Unix()
	})

	add("the trusting period ends exactly now", 5, 6, nil, "trust_expired", func(c *lcCase) {
		c.Now = timeOf(5).Add(lcPeriod).Unix()
	})
	add("a header exactly at the allowed clock drift", 5, 20, nil, "header_from_future", func(c *lcCase) {
		c.Now = timeOf(20).Unix() - int64(lcDrift/time.Second)
	})
	add("a header one second inside the allowed clock drift", 5, 20, nil, "ok", func(c *lcCase) {
		c.Now = timeOf(20).Unix() - int64(lcDrift/time.Second) + 1
	})
	add("a header a nanosecond inside the allowed clock drift", 5, 20, s.make(20, lcBlockOpts{time: timeOf(20).Add(time.Second - time.Nanosecond)}), "ok", func(c *lcCase) {
		c.Now = timeOf(20).Unix() - int64(lcDrift/time.Second) + 1
	})
	add("a header a nanosecond past the allowed clock drift", 5, 20, s.make(20, lcBlockOpts{time: timeOf(20).Add(time.Nanosecond)}), "header_from_future", func(c *lcCase) {
		c.Now = timeOf(20).Unix() - int64(lcDrift/time.Second)
	})
	add("a later height with the trusted header's own time", 5, 8, s.make(8, lcBlockOpts{time: timeOf(5)}), "time_not_after_trusted", nil)
	add("a later height a nanosecond after the trusted header", 5, 8, s.make(8, lcBlockOpts{time: timeOf(5).Add(time.Nanosecond)}), "ok", nil)

	// A block of another protocol version, signed by everyone.
	add("a block of protocol version 10, fully signed", 5, 6, s.make(6, lcBlockOpts{protocol: 10}), "malformed", nil)

	// One validator named twice. Validator 3 holds 20 of the trusted 100:
	// counted twice it would pass a third, and it holds 40 of 41 in the
	// set it brings. CometBFT refuses the second vote.
	v3 := func() *types.Validator { return types.NewValidator(s.key(3).PubKey(), 20) }
	twice := &types.ValidatorSet{Validators: []*types.Validator{v3(), v3(), types.NewValidator(s.key(7).PubKey(), 1)}}
	add("a fork by one trusted validator listed twice in its own set", 5, 9, s.make(9, lcBlockOpts{valset: twice}), "invalid_commit", nil)
	// The same validator twice among strangers: the copies after the first
	// are refused before the strangers are even looked at.
	v1 := func() *types.Validator { return types.NewValidator(s.key(1).PubKey(), 50) }
	twiceBig := &types.ValidatorSet{Validators: []*types.Validator{types.NewValidator(s.key(7).PubKey(), 60), v3(), v3(), v1()}}
	add("a later block that lists a trusted validator twice before enough trusted power is reached", 5, 9, s.make(9, lcBlockOpts{valset: twiceBig}), "invalid_commit", nil)

	// A node that lies only at a height the client bisects through.
	strangers := map[int]int64{7: 60, 8: 40}
	add("a fork at 24 by validators nobody trusts", 23, 24, s.make(24, lcBlockOpts{powers: strangers, next: strangers}), "next_validators_mismatch", nil)
	scenario("the node serves a fork at 24, a height the client only asks for while bisecting from 5 to 40", 5, 40,
		map[string]string{"24": "a fork at 24 by validators nobody trusts"}, "next_validators_mismatch")
	scenario("the node serves the first block with an absent entry that carries a signature", 8, 9,
		map[string]string{"9": "an absent entry that carries an address and a signature"}, "invalid_commit")
}

// ---- state proofs

func lcVarints(vs ...int64) []byte {
	var out []byte
	buf := make([]byte, binary.MaxVarintLen64)
	for _, v := range vs {
		out = append(out, buf[:binary.PutVarint(buf, v)]...)
	}
	return out
}

func lcJoin(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func lcIavlLeaf() *ics23.LeafOp {
	return &ics23.LeafOp{Hash: ics23.HashOp_SHA256, PrehashValue: ics23.HashOp_SHA256, Length: ics23.LengthOp_VAR_PROTO, Prefix: lcVarints(0, 1, lcHandVersion)}
}

const (
	lcHandStore   = "handmade"
	lcHandVersion = 7
)

// A hand-built IAVL tree of four leaves, hashed exactly as IAVL hashes
// (leaf: height, size, version, key, hash of value; inner node: height,
// size, version, left, right), so every existence and absence in it can
// be proven, and every forgery made from real hashes.
type lcHand struct {
	keys, values [][]byte
	proofs       []*ics23.ExistenceProof
	leaves       [][]byte // each leaf's hash
	root         []byte
}

func lcHandTree(t *testing.T) lcHand {
	h := lcHand{}
	for i := 1; i <= 7; i += 2 {
		h.keys = append(h.keys, []byte(fmt.Sprintf("hand/k%d", i)))
		h.values = append(h.values, []byte(fmt.Sprintf("value %d", i)))
	}
	level := make([][]byte, len(h.keys))
	for i := range h.keys {
		p := &ics23.ExistenceProof{Key: h.keys[i], Value: h.values[i], Leaf: lcIavlLeaf()}
		root, err := p.Calculate()
		require.NoError(t, err)
		level[i] = root
		h.proofs = append(h.proofs, p)
	}
	h.leaves = level
	for height, size := int64(1), 2; len(level) > 1; height, size = height+1, size*2 {
		next := make([][]byte, len(level)/2)
		for j := range next {
			l, r := level[2*j], level[2*j+1]
			head := lcJoin(lcVarints(height, int64(size), lcHandVersion), []byte{0x20})
			sum := sha256.Sum256(lcJoin(head, l, []byte{0x20}, r))
			next[j] = sum[:]
			for i := j * size; i < (j+1)*size; i++ {
				op := &ics23.InnerOp{Hash: ics23.HashOp_SHA256, Prefix: head, Suffix: lcJoin([]byte{0x20}, r)}
				if i >= j*size+size/2 {
					op = &ics23.InnerOp{Hash: ics23.HashOp_SHA256, Prefix: lcJoin(head, l, []byte{0x20})}
				}
				h.proofs[i].Path = append(h.proofs[i].Path, op)
			}
		}
		level = next
	}
	h.root = level[0]
	for _, p := range h.proofs {
		root, err := p.Calculate()
		require.NoError(t, err)
		require.Equal(t, h.root, []byte(root))
	}
	return h
}

func lcCloneExist(t *testing.T, p *ics23.ExistenceProof) *ics23.ExistenceProof {
	bz, err := p.Marshal()
	require.NoError(t, err)
	var out ics23.ExistenceProof
	require.NoError(t, out.Unmarshal(bz))
	return &out
}

// lcHandProof wraps one step in a store (proof, whose tree has root
// storeRoot) with the step above it, the store's root in the app hash,
// as a node's abci_query answer. simple changes the app-hash step.
func lcHandProof(t *testing.T, name string, key, value []byte, proof *ics23.CommitmentProof, storeRoot []byte, simple func(*ics23.ExistenceProof)) (lcProof, abci.ResponseQuery) {
	sibling := sha256.Sum256([]byte("another store's root"))
	// A copy of the spec's leaf: a case that changes it must not change
	// the spec every later proof in this process is checked against.
	leaf := *ics23.TendermintSpec.LeafSpec
	leaf.Prefix = append([]byte{}, leaf.Prefix...)
	up := &ics23.ExistenceProof{Key: []byte(lcHandStore), Value: storeRoot, Leaf: &leaf,
		Path: []*ics23.InnerOp{{Hash: ics23.HashOp_SHA256, Prefix: []byte{1}, Suffix: sibling[:]}}}
	if simple != nil {
		simple(up)
	}
	appHash, err := up.Calculate()
	if err != nil { // a step so broken it has no root: any app hash will do, none can match
		appHash = edSum256([]byte("no root"))
	}
	inStore, err := proof.Marshal()
	require.NoError(t, err)
	inApp, err := (&ics23.CommitmentProof{Proof: &ics23.CommitmentProof_Exist{Exist: up}}).Marshal()
	require.NoError(t, err)
	r := abci.ResponseQuery{Key: key, Value: value, Height: 1, ProofOps: &cmtcrypto.ProofOps{Ops: []cmtcrypto.ProofOp{
		{Type: "ics23:iavl", Key: key, Data: inStore},
		{Type: "ics23:simple", Key: []byte(lcHandStore), Data: inApp},
	}}}
	p := lcProof{Name: name, Kind: "raw", Height: 1, Store: lcHandStore, Key: hex.EncodeToString(key),
		AppHash: strings.ToUpper(hex.EncodeToString(appHash)), Response: lcResponseJSON(t, r)}
	return p, r
}

func lcAdversarialProofs(t *testing.T, recorded []lcProof, forge func(name string, base lcProof, change func(p *lcProof, r *abci.ResponseQuery))) []lcProof {
	// ---- forgeries of what the devnet answered
	var held, between lcProof
	var betweenProof ics23.CommitmentProof
	for _, p := range recorded {
		if !p.Recorded || p.Expect != "ok" {
			continue
		}
		r := lcResponse(t, p.Response)
		if len(r.Value) > 0 && p.Kind == "balance" && held.Name == "" {
			held = p
		}
		if len(r.Value) == 0 && between.Name == "" {
			var proof ics23.CommitmentProof
			require.NoError(t, proof.Unmarshal(r.ProofOps.Ops[0].Data))
			if ne := proof.GetNonexist(); ne != nil && ne.Left != nil && ne.Right != nil {
				between, betweenProof = p, proof
			}
		}
	}
	require.NotEmpty(t, held.Name)
	require.NotEmpty(t, between.Name, "the recording needs an absence proven by two neighbours")
	rekey := func(p *lcProof, r *abci.ResponseQuery, key []byte) {
		p.Key, r.Key, r.ProofOps.Ops[0].Key = hex.EncodeToString(key), key, key
	}
	setProof := func(r *abci.ResponseQuery, ne *ics23.NonExistenceProof) {
		bz, err := (&ics23.CommitmentProof{Proof: &ics23.CommitmentProof_Nonexist{Nonexist: ne}}).Marshal()
		require.NoError(t, err)
		r.ProofOps.Ops[0].Data = bz
	}
	ne := betweenProof.GetNonexist()
	forge("an absence proof presented for a key after its right neighbour", between, func(p *lcProof, r *abci.ResponseQuery) {
		rekey(p, r, append(append([]byte{}, ne.Right.Key...), 0))
	})
	forge("an absence proof presented for a key before its left neighbour", between, func(p *lcProof, r *abci.ResponseQuery) {
		rekey(p, r, ne.Left.Key[:len(ne.Left.Key)-1])
	})
	forge("an absence proof presented for its own left neighbour, which is there", between, func(p *lcProof, r *abci.ResponseQuery) {
		rekey(p, r, ne.Left.Key)
	})
	forge("an absence proof with its left neighbour taken out", between, func(_ *lcProof, r *abci.ResponseQuery) {
		setProof(r, &ics23.NonExistenceProof{Key: ne.Key, Right: ne.Right})
	})
	forge("an absence proof with its right neighbour taken out", between, func(_ *lcProof, r *abci.ResponseQuery) {
		setProof(r, &ics23.NonExistenceProof{Key: ne.Key, Left: ne.Left})
	})
	forge("an absence proof with its neighbours swapped", between, func(_ *lcProof, r *abci.ResponseQuery) {
		setProof(r, &ics23.NonExistenceProof{Key: ne.Key, Left: ne.Right, Right: ne.Left})
	})
	forge("an absence proof with no neighbour at all", between, func(_ *lcProof, r *abci.ResponseQuery) {
		setProof(r, &ics23.NonExistenceProof{Key: ne.Key})
	})
	// Found by the differential run (lightclient_fuzz_test.go): bytes after
	// a step that start a field and stop. Go's decoder refuses a message
	// that is cut off; a reader that skips fixed-width fields unchecked
	// would take it.
	forge("the app hash step followed by a field that is cut off (4 bytes promised, none there)", held, func(_ *lcProof, r *abci.ResponseQuery) {
		r.ProofOps.Ops[1].Data = append(append([]byte{}, r.ProofOps.Ops[1].Data...), 0x7d)
	})
	forge("the store step followed by a field that is cut off (8 bytes promised, three there)", held, func(_ *lcProof, r *abci.ResponseQuery) {
		r.ProofOps.Ops[0].Data = append(append([]byte{}, r.ProofOps.Ops[0].Data...), 0x79, 1, 2, 3)
	})
	forge("the store step followed by a field numbered 0", held, func(_ *lcProof, r *abci.ResponseQuery) {
		r.ProofOps.Ops[0].Data = append(append([]byte{}, r.ProofOps.Ops[0].Data...), 0x00, 0x00)
	})
	forge("both steps labelled as the app hash step", held, func(_ *lcProof, r *abci.ResponseQuery) { r.ProofOps.Ops[0].Type = "ics23:simple" })
	forge("both steps labelled as the store step", held, func(_ *lcProof, r *abci.ResponseQuery) { r.ProofOps.Ops[1].Type = "ics23:iavl" })
	forge("the two steps in the other order", held, func(_ *lcProof, r *abci.ResponseQuery) {
		r.ProofOps.Ops[0], r.ProofOps.Ops[1] = r.ProofOps.Ops[1], r.ProofOps.Ops[0]
	})
	forge("the store step names no key", held, func(_ *lcProof, r *abci.ResponseQuery) { r.ProofOps.Ops[0].Key = nil })
	forge("the app hash step names no store", held, func(_ *lcProof, r *abci.ResponseQuery) { r.ProofOps.Ops[1].Key = nil })
	forge("the app hash step given twice", held, func(_ *lcProof, r *abci.ResponseQuery) {
		r.ProofOps.Ops = append(r.ProofOps.Ops, r.ProofOps.Ops[1])
	})
	forge("the store step is empty", held, func(_ *lcProof, r *abci.ResponseQuery) { r.ProofOps.Ops[0].Data = nil })
	forge("the store step is cut short", held, func(_ *lcProof, r *abci.ResponseQuery) {
		r.ProofOps.Ops[0].Data = r.ProofOps.Ops[0].Data[:len(r.ProofOps.Ops[0].Data)/2]
	})

	// ---- a tree built here, so forgeries can be made from real hashes
	var out []lcProof
	hand := lcHandTree(t)
	// must is what the forgery is meant to show; the vector's answer is the SDK's own.
	put := func(must string, p lcProof, r abci.ResponseQuery) {
		p.Expect = "ok"
		if err := lcCheckProof(p, r); err != nil {
			p.Expect = "invalid_proof"
		}
		require.Equal(t, must, p.Expect, p.Name)
		out = append(out, p)
	}
	exist := func(p *ics23.ExistenceProof) *ics23.CommitmentProof {
		return &ics23.CommitmentProof{Proof: &ics23.CommitmentProof_Exist{Exist: p}}
	}
	absent := func(key []byte, left, right *ics23.ExistenceProof) *ics23.CommitmentProof {
		return &ics23.CommitmentProof{Proof: &ics23.CommitmentProof_Nonexist{Nonexist: &ics23.NonExistenceProof{Key: key, Left: left, Right: right}}}
	}
	for _, i := range []int{0, 1, 2, 3} {
		p, r := lcHandProof(t, fmt.Sprintf("hand-built tree: key %d of 4 is there", i+1), hand.keys[i], hand.values[i], exist(hand.proofs[i]), hand.root, nil)
		put("ok", p, r)
	}
	gone := func(must, name string, key []byte, left, right *ics23.ExistenceProof) {
		p, r := lcHandProof(t, "hand-built tree: "+name, key, nil, absent(key, left, right), hand.root, nil)
		put(must, p, r)
	}
	k := func(s string) []byte { return []byte("hand/" + s) }
	gone("ok", "nothing between the second and third keys", k("k4"), hand.proofs[1], hand.proofs[2])
	gone("ok", "nothing between the first and second keys", k("k2"), hand.proofs[0], hand.proofs[1])
	gone("ok", "nothing before the first key", k("k0"), nil, hand.proofs[0])
	gone("ok", "nothing after the last key", k("k9"), hand.proofs[3], nil)
	gone("invalid_proof", "the second key 'proven' absent by the first and third, which are not neighbours", hand.keys[1], hand.proofs[0], hand.proofs[2])
	gone("invalid_proof", "a key 'proven' absent by the first and last keys", k("k4"), hand.proofs[0], hand.proofs[3])
	gone("invalid_proof", "the last key 'proven' absent by the third alone, which is not the last", hand.keys[3], hand.proofs[2], nil)
	gone("invalid_proof", "the first key 'proven' absent by the second alone, which is not the first", hand.keys[0], nil, hand.proofs[1])
	gone("invalid_proof", "a key after the last 'proven' absent by the first key alone", k("k9"), hand.proofs[0], nil)
	gone("invalid_proof", "a key 'proven' absent by a neighbour given on both sides", k("k4"), hand.proofs[1], hand.proofs[1])
	gone("invalid_proof", "the third key 'proven' absent by itself as right neighbour", hand.keys[2], hand.proofs[1], hand.proofs[2])
	// A neighbour from another tree.
	stranger := lcCloneExist(t, hand.proofs[2])
	stranger.Value = []byte("another value")
	gone("invalid_proof", "an absence whose right neighbour is from another tree", k("k4"), hand.proofs[1], stranger)

	// An existence proof alone fixes its root, so one that breaks the
	// tree's shape still leads, hash by hash, to an app hash: only the
	// shape rules stand between it and acceptance.
	shape := func(must, name string, key, value []byte, base int, change func(p *ics23.ExistenceProof)) {
		e := lcCloneExist(t, hand.proofs[base])
		e.Key, e.Value = key, value
		change(e)
		root, err := e.Calculate()
		require.NoError(t, err, name)
		p, r := lcHandProof(t, "hand-built tree: "+name, key, value, exist(e), root, nil)
		put(must, p, r)
	}
	// The classic forgery: the node above the first two leaves hashes
	// height|size|version|0x20|left|0x20|right, which is also a "leaf"
	// whose key is the left hash and whose value is the right leaf's
	// preimage. Its root is the tree's real root.
	rightLeaf := lcJoin(lcIavlLeaf().Prefix, []byte{byte(len(hand.keys[1]))}, hand.keys[1], []byte{0x20}, edSum256(hand.values[1]))
	require.Equal(t, hand.leaves[1], edSum256(rightLeaf))
	inner := lcCloneExist(t, hand.proofs[0])
	inner.Key, inner.Value = hand.leaves[0], rightLeaf
	inner.Leaf.Prefix = lcVarints(1, 2, lcHandVersion)
	inner.Path = inner.Path[1:]
	innerRoot, err := inner.Calculate()
	require.NoError(t, err)
	require.Equal(t, hand.root, []byte(innerRoot), "the forged leaf must lead to the real root")
	p, r := lcHandProof(t, "hand-built tree: an inner node passed off as a leaf, for a key and value never stored", inner.Key, inner.Value, exist(inner), hand.root, nil)
	put("invalid_proof", p, r)

	key, value := hand.keys[0], hand.values[0]
	shape("invalid_proof", "a leaf whose value is not hashed first", key, value, 0, func(p *ics23.ExistenceProof) { p.Leaf.PrehashValue = ics23.HashOp_NO_HASH })
	shape("invalid_proof", "a leaf whose key is hashed first", key, value, 0, func(p *ics23.ExistenceProof) { p.Leaf.PrehashKey = ics23.HashOp_SHA256 })
	shape("invalid_proof", "a leaf with no length before its key", key, value, 0, func(p *ics23.ExistenceProof) { p.Leaf.Length = ics23.LengthOp_NO_PREFIX })
	shape("invalid_proof", "a leaf hashed with SHA-512", key, value, 0, func(p *ics23.ExistenceProof) { p.Leaf.Hash = ics23.HashOp_SHA512 })
	shape("invalid_proof", "a leaf with a byte after its three numbers", key, value, 0, func(p *ics23.ExistenceProof) { p.Leaf.Prefix = append(p.Leaf.Prefix, 0x20) })
	shape("invalid_proof", "a leaf with only two numbers", key, value, 0, func(p *ics23.ExistenceProof) { p.Leaf.Prefix = lcVarints(0, 1) })
	shape("invalid_proof", "a leaf with a negative size", key, value, 0, func(p *ics23.ExistenceProof) { p.Leaf.Prefix = lcVarints(0, -1, lcHandVersion) })
	shape("invalid_proof", "a leaf with no prefix", key, value, 0, func(p *ics23.ExistenceProof) { p.Leaf.Prefix = nil })
	shape("invalid_proof", "an inner node hashed with SHA-512", key, value, 0, func(p *ics23.ExistenceProof) { p.Path[0].Hash = ics23.HashOp_SHA512 })
	shape("invalid_proof", "an inner node of height 0", key, value, 0, func(p *ics23.ExistenceProof) {
		p.Path[0].Prefix = lcJoin(lcVarints(0, 2, lcHandVersion), []byte{0x20})
	})
	shape("invalid_proof", "an inner node whose height is below its place in the proof", key, value, 0, func(p *ics23.ExistenceProof) {
		p.Path[1].Prefix = lcJoin(lcVarints(1, 4, lcHandVersion), []byte{0x20})
	})
	shape("invalid_proof", "an inner node with a negative version", key, value, 0, func(p *ics23.ExistenceProof) {
		p.Path[0].Prefix = lcJoin(lcVarints(1, 2, -3), []byte{0x20})
	})
	shape("invalid_proof", "an inner node with two bytes after its three numbers", key, value, 0, func(p *ics23.ExistenceProof) {
		p.Path[0].Prefix = append(p.Path[0].Prefix, 0x20)
	})
	shape("invalid_proof", "an inner node with nothing after its three numbers", key, value, 0, func(p *ics23.ExistenceProof) {
		p.Path[0].Prefix = lcVarints(1, 2, lcHandVersion)
	})
	shape("invalid_proof", "an inner node with a 32-byte sibling after the child", key, value, 0, func(p *ics23.ExistenceProof) {
		p.Path[0].Suffix = p.Path[0].Suffix[1:]
	})
	// Go's binary.ReadVarint refuses a tenth byte above 1: the number no longer fits 64 bits.
	shape("invalid_proof", "an inner node whose height is a ten-byte number that overflows", key, value, 0, func(p *ics23.ExistenceProof) {
		p.Path[0].Prefix = lcJoin(bytes.Repeat([]byte{0x82}, 9), []byte{0x02}, lcVarints(2, lcHandVersion), []byte{0x20})
	})
	shape("invalid_proof", "an inner node whose height is an eleven-byte number", key, value, 0, func(p *ics23.ExistenceProof) {
		p.Path[0].Prefix = lcJoin(bytes.Repeat([]byte{0x80}, 10), []byte{0x01}, lcVarints(2, lcHandVersion), []byte{0x20})
	})
	shape("invalid_proof", "a proof with no leaf step", key, value, 0, func(p *ics23.ExistenceProof) {
		p.Leaf = &ics23.LeafOp{Hash: ics23.HashOp_SHA256, PrehashValue: ics23.HashOp_SHA256, Length: ics23.LengthOp_VAR_PROTO, Prefix: []byte{0}}
	})
	// What the chain's own verifier lets through: the vectors hold the
	// clients to the same answer, whatever it is.
	loose := func(name string, change func(p *ics23.ExistenceProof)) {
		e := lcCloneExist(t, hand.proofs[0])
		change(e)
		root, err := e.Calculate()
		require.NoError(t, err, name)
		p, r := lcHandProof(t, "hand-built tree: "+name, key, value, exist(e), root, nil)
		p.Expect = "ok"
		if err := lcCheckProof(p, r); err != nil {
			p.Expect = "invalid_proof"
		}
		out = append(out, p)
	}
	loose("numbers written in more bytes than they need", func(p *ics23.ExistenceProof) {
		p.Path[0].Prefix = lcJoin([]byte{0x82, 0x00, 0x84, 0x00}, lcVarints(lcHandVersion), []byte{0x20})
	})
	loose("an inner node with a left child before and a sibling after (three children)", func(p *ics23.ExistenceProof) {
		p.Path[0].Prefix = lcJoin(p.Path[0].Prefix, hand.leaves[1], []byte{0x20})
	})
	loose("an inner node with two siblings after the child", func(p *ics23.ExistenceProof) {
		p.Path[0].Suffix = lcJoin(p.Path[0].Suffix, p.Path[0].Suffix)
	})
	loose("an inner node of height 100 low in the tree", func(p *ics23.ExistenceProof) {
		p.Path[0].Prefix = lcJoin(lcVarints(100, 2, lcHandVersion), []byte{0x20})
	})
	loose("a leaf with a size of a million", func(p *ics23.ExistenceProof) { p.Leaf.Prefix = lcVarints(0, 1_000_000, lcHandVersion) })

	// The step above: the store's root in the app hash.
	top := func(must, name string, change func(up *ics23.ExistenceProof)) {
		p, r := lcHandProof(t, "hand-built tree: "+name, key, value, exist(hand.proofs[0]), hand.root, change)
		if must == "" {
			p.Expect = "ok"
			if err := lcCheckProof(p, r); err != nil {
				p.Expect = "invalid_proof"
			}
			out = append(out, p)
			return
		}
		put(must, p, r)
	}
	top("invalid_proof", "the app hash step's leaf doesn't begin as a leaf", func(up *ics23.ExistenceProof) {
		up.Leaf = &ics23.LeafOp{Hash: ics23.HashOp_SHA256, PrehashValue: ics23.HashOp_SHA256, Length: ics23.LengthOp_VAR_PROTO, Prefix: []byte{1}}
	})
	top("invalid_proof", "the app hash step's leaf hashes the store's root raw", func(up *ics23.ExistenceProof) {
		up.Leaf = &ics23.LeafOp{Hash: ics23.HashOp_SHA256, Length: ics23.LengthOp_VAR_PROTO, Prefix: []byte{0}}
	})
	top("invalid_proof", "the app hash step's inner node begins as a leaf", func(up *ics23.ExistenceProof) { up.Path[0].Prefix = []byte{0} })
	top("invalid_proof", "the app hash step's inner node has no prefix", func(up *ics23.ExistenceProof) { up.Path[0].Prefix = nil })
	top("invalid_proof", "the app hash step's inner node has a 33-byte sibling", func(up *ics23.ExistenceProof) {
		up.Path[0].Suffix = append(up.Path[0].Suffix, 0)
	})
	top("invalid_proof", "the app hash step's inner node has a 35-byte prefix", func(up *ics23.ExistenceProof) {
		up.Path[0].Prefix = append([]byte{1}, bytes.Repeat([]byte{7}, 34)...)
	})
	top("", "the app hash step's inner node has a two-byte prefix", func(up *ics23.ExistenceProof) { up.Path[0].Prefix = []byte{1, 2} })
	top("", "the app hash step has no inner node: one store alone", func(up *ics23.ExistenceProof) { up.Path = nil })
	top("", "the app hash step's leaf has a longer prefix", func(up *ics23.ExistenceProof) { up.Leaf.Prefix = []byte{0, 9} })

	// The answer and the proof must agree on the key and the value.
	other, otherR := lcHandProof(t, "hand-built tree: the first key answered with the second key's value and proof", hand.keys[0], hand.values[1], exist(hand.proofs[1]), hand.root, nil)
	put("invalid_proof", other, otherR)
	wrong, wrongR := lcHandProof(t, "hand-built tree: the first key answered with another value", hand.keys[0], []byte("value 9"), exist(hand.proofs[0]), hand.root, nil)
	put("invalid_proof", wrong, wrongR)
	there, thereR := lcHandProof(t, "hand-built tree: a stored key answered as absent with its neighbours' proof", hand.keys[1], nil, absent(hand.keys[1], hand.proofs[0], hand.proofs[2]), hand.root, nil)
	put("invalid_proof", there, thereR)
	return out
}

// ---- ed25519

// One signature check: what CometBFT's ed25519 verification (ZIP-215
// rules) answers for a key, a message and a signature.
type lcSig struct {
	Name      string `json:"name"`
	PubKey    string `json:"pubKey"`
	Message   string `json:"message"`
	Signature string `json:"signature"`
	Valid     bool   `json:"valid"`
}

// Edwards25519 in affine coordinates with big integers: slow, and only
// here to build signatures no signing library will make (points with a
// small-order part). It decides nothing: validity is CometBFT's answer.
var (
	edP, _ = new(big.Int).SetString("7fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffed", 16)
	edL, _ = new(big.Int).SetString("1000000000000000000000000000000014def9dea2f79cd65812631a5cf5d3ed", 16)
	edD    = func() *big.Int {
		d := new(big.Int).ModInverse(big.NewInt(121666), edP)
		return d.Mul(d, big.NewInt(-121665)).Mod(d, edP)
	}()
)

type edPoint struct{ x, y *big.Int }

func edReverse(b []byte) []byte {
	out := make([]byte, len(b))
	for i := range b {
		out[len(b)-1-i] = b[i]
	}
	return out
}

func edSum256(b []byte) []byte { s := sha256.Sum256(b); return s[:] }

func edMod(v *big.Int) *big.Int { return v.Mod(v, edP) }

func edAdd(a, b edPoint) edPoint {
	x1y2 := new(big.Int).Mul(a.x, b.y)
	x2y1 := new(big.Int).Mul(b.x, a.y)
	y1y2 := new(big.Int).Mul(a.y, b.y)
	x1x2 := new(big.Int).Mul(a.x, b.x)
	dxy := edMod(new(big.Int).Mul(edD, edMod(new(big.Int).Mul(x1x2, y1y2))))
	one := big.NewInt(1)
	xden := new(big.Int).ModInverse(edMod(new(big.Int).Add(one, dxy)), edP)
	yden := new(big.Int).ModInverse(edMod(new(big.Int).Sub(one, dxy)), edP)
	return edPoint{
		x: edMod(new(big.Int).Mul(edMod(new(big.Int).Add(x1y2, x2y1)), xden)),
		y: edMod(new(big.Int).Mul(edMod(new(big.Int).Add(y1y2, x1x2)), yden)),
	}
}

func edMul(k *big.Int, p edPoint) edPoint {
	out := edPoint{big.NewInt(0), big.NewInt(1)}
	for i := k.BitLen() - 1; i >= 0; i-- {
		out = edAdd(out, out)
		if k.Bit(i) == 1 {
			out = edAdd(out, p)
		}
	}
	return out
}

func edEncode(p edPoint) []byte {
	out := edReverse(p.y.FillBytes(make([]byte, 32)))
	out[31] |= byte(p.x.Bit(0)) << 7
	return out
}

func edDecode(t *testing.T, b []byte) edPoint {
	raw := edReverse(b)
	sign := uint(raw[0] >> 7)
	raw[0] &= 0x7f
	y := edMod(new(big.Int).SetBytes(raw))
	yy := edMod(new(big.Int).Mul(y, y))
	u := edMod(new(big.Int).Sub(yy, big.NewInt(1)))
	v := edMod(new(big.Int).Add(new(big.Int).Mul(edD, yy), big.NewInt(1)))
	xx := edMod(new(big.Int).Mul(u, new(big.Int).ModInverse(v, edP)))
	x := new(big.Int).ModSqrt(xx, edP)
	require.NotNil(t, x, "%x is not a point", b)
	if x.Bit(0) != sign {
		x = edMod(new(big.Int).Neg(x))
	}
	return edPoint{x, y}
}

func edScalar(b []byte) *big.Int { return new(big.Int).SetBytes(edReverse(b)) }

// The fourteen encodings of the eight points of small order: six of them
// are not the canonical encoding of their point.
var edSmallOrder = []string{
	"0100000000000000000000000000000000000000000000000000000000000000",
	"0100000000000000000000000000000000000000000000000000000000000080",
	"eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
	"eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
	"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
	"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
	"0000000000000000000000000000000000000000000000000000000000000000",
	"0000000000000000000000000000000000000000000000000000000000000080",
	"edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
	"edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
	"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05",
	"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc85",
	"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a",
	"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac03fa",
}

func buildLCSignatures(t *testing.T) []lcSig {
	var out []lcSig
	add := func(name string, pub, msg, sig []byte) bool {
		require.Len(t, pub, ed25519.PubKeySize, name)
		valid := ed25519.PubKey(pub).VerifySignature(msg, sig)
		out = append(out, lcSig{Name: name, PubKey: hex.EncodeToString(pub), Message: hex.EncodeToString(msg), Signature: hex.EncodeToString(sig), Valid: valid})
		return valid
	}
	unhex := func(s string) []byte {
		b, err := hex.DecodeString(s)
		require.NoError(t, err)
		return b
	}

	// An ordinary key.
	priv := ed25519.GenPrivKeyFromSecret([]byte("aether light client vector signer"))
	pub := priv.PubKey().Bytes()
	msg := []byte("a precommit, as far as ed25519 knows")
	sig, err := priv.Sign(msg)
	require.NoError(t, err)
	require.True(t, add("an ordinary signature", pub, msg, sig))
	require.False(t, add("an ordinary signature over another message", pub, append([]byte("x"), msg...), sig))
	require.True(t, add("an ordinary signature over nothing", pub, nil, func() []byte { s, _ := priv.Sign(nil); return s }()))
	flip := func(i int) []byte { s := append([]byte{}, sig...); s[i] ^= 0x01; return s }
	require.False(t, add("a bit changed in R", pub, msg, flip(3)))
	require.False(t, add("a bit changed in s", pub, msg, flip(40)))
	require.False(t, add("a signature of 63 bytes", pub, msg, sig[:63]))
	require.False(t, add("a signature of 65 bytes", pub, msg, append(append([]byte{}, sig...), 0)))
	require.False(t, add("an empty signature", pub, msg, nil))
	require.False(t, add("a signature of zeros", pub, msg, make([]byte, 64)))
	otherPub := ed25519.GenPrivKeyFromSecret([]byte("someone else")).PubKey().Bytes()
	require.False(t, add("another key's signature", otherPub, msg, sig))
	// s out of range: s + L is the same number to the curve, and refused.
	withS := func(s *big.Int) []byte {
		return append(append([]byte{}, sig[:32]...), edReverse(s.FillBytes(make([]byte, 32)))...)
	}
	s := edScalar(sig[32:])
	require.False(t, add("s with the group order added", pub, msg, withS(new(big.Int).Add(s, edL))))
	require.False(t, add("s with twice the group order added", pub, msg, withS(new(big.Int).Add(s, new(big.Int).Lsh(edL, 1)))))
	// Keys and R that are not points.
	notPoint := unhex("0200000000000000000000000000000000000000000000000000000000000000")
	add("a key that is no point on the curve", notPoint, msg, sig)
	add("an R that is no point on the curve", pub, msg, append(append([]byte{}, notPoint...), sig[32:]...))

	// Points of small order, in every encoding, as key and as R: with
	// s = 0 the checked equation holds for any message once multiplied by
	// the cofactor. ZIP-215 (and so CometBFT) accepts all of them; a
	// verifier that insists on canonical encodings or skips the cofactor
	// does not.
	small := 0
	zcash := []byte("Zcash")
	for i, a := range edSmallOrder {
		for j, r := range edSmallOrder {
			if add(fmt.Sprintf("small-order key %d and R %d, s = 0", i, j), unhex(a), zcash, append(unhex(r), make([]byte, 32)...)) {
				small++
			}
		}
	}
	require.Equal(t, len(edSmallOrder)*len(edSmallOrder), small, "CometBFT verifies by ZIP-215")
	one := make([]byte, 32)
	one[0] = 1
	add("a small-order key and R with s = 1", unhex(edSmallOrder[0]), zcash, append(unhex(edSmallOrder[0]), one...))
	add("a small-order key and R with s = the group order", unhex(edSmallOrder[0]), zcash, append(unhex(edSmallOrder[0]), edReverse(edL.FillBytes(make([]byte, 32)))...))
	add("an ordinary key with a small-order R and s = 0", pub, msg, append(unhex(edSmallOrder[0]), make([]byte, 32)...))

	// Keys and R with a small-order part added: the signature equation
	// then holds only after multiplying by the cofactor.
	base := edDecode(t, unhex("5866666666666666666666666666666666666666666666666666666666666666"))
	seed := sha256.Sum256([]byte("aether light client vector signer"))
	h := sha512.Sum512(seed[:])
	h[0] &= 248
	h[31] &= 127
	h[31] |= 64
	a := edScalar(h[:32])
	A := edMul(a, base)
	require.Equal(t, pub, edEncode(A), "the arithmetic here agrees with CometBFT's key")
	torsion := edDecode(t, unhex(edSmallOrder[12]))
	require.Equal(t, edPoint{big.NewInt(0), big.NewInt(1)}.y.String(), edMul(big.NewInt(8), torsion).y.String(), "a point of order 8")
	mixed := 0
	for n := 0; n < 8; n++ {
		m := []byte(fmt.Sprintf("mixed order %d", n))
		rh := sha512.Sum512(append([]byte("nonce"), m...))
		r := new(big.Int).Mod(edScalar(rh[:]), edL)
		keyPt, rPt := A, edMul(r, base)
		where := "the key"
		switch n % 3 {
		case 0:
			keyPt = edAdd(A, torsion)
		case 1:
			rPt, where = edAdd(rPt, torsion), "R"
		case 2:
			keyPt, rPt, where = edAdd(A, edMul(big.NewInt(3), torsion)), edAdd(rPt, torsion), "the key and R"
		}
		kh := sha512.Sum512(lcJoin(edEncode(rPt), edEncode(keyPt), m))
		kk := new(big.Int).Mod(edScalar(kh[:]), edL)
		ss := new(big.Int).Mod(new(big.Int).Add(r, new(big.Int).Mul(kk, a)), edL)
		if add(fmt.Sprintf("a small-order part added to %s (%d)", where, n), edEncode(keyPt), m, append(edEncode(rPt), edReverse(ss.FillBytes(make([]byte, 32)))...)) {
			mixed++
		}
	}
	require.Equal(t, 8, mixed, "CometBFT checks the equation times the cofactor")
	return out
}
