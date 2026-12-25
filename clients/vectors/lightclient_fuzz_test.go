package vectors

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	ics23 "github.com/cosmos/ics23/go"
	"github.com/stretchr/testify/require"
)

// A differential test of the light clients against the chain's own code
// (docs/LIGHT-CLIENT.md, "Checked against"): random blocks and state
// proofs, most of them broken somewhere, each with the answer CometBFT's
// light verifier or the SDK store's proof runtime gives. The clients'
// test suites read the file and must never accept what the Go code
// refuses:
//
//	LIGHTCLIENT_FUZZ=/tmp/lcfuzz.json go test ./clients/vectors -run TestLightClientDifferential
//	(cd clients/ts && LIGHTCLIENT_FUZZ=/tmp/lcfuzz.json npm test)
//	(cd clients/python && LIGHTCLIENT_FUZZ=/tmp/lcfuzz.json python3 -m pytest -q tests/test_light_client.py)
//
// LIGHTCLIENT_FUZZ_N sets how many of each (2,000), LIGHTCLIENT_FUZZ_SEED
// the seed (1). Nothing is written, and the test is skipped, without
// LIGHTCLIENT_FUZZ.

type lcFuzzCase struct {
	lcCase
	Class string `json:"class"` // ok | refused | trust_expired | insufficient_trust: CometBFT's answer
	How   string `json:"how"`
}

type lcFuzzProof struct {
	Store    string          `json:"store"`
	Key      string          `json:"key"`
	AppHash  string          `json:"appHash"`
	Response json.RawMessage `json:"response"`
	OK       bool            `json:"ok"` // the SDK store's answer
	How      string          `json:"how"`
}

type lcFuzzFile struct {
	ChainID string        `json:"chainId"`
	Blocks  []lcBlock     `json:"blocks"`
	Cases   []lcFuzzCase  `json:"cases"`
	Proofs  []lcFuzzProof `json:"proofs"`
}

func lcEnvInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

// lcSafe is fn's error, with a panic counted as a refusal (CometBFT's
// validator-set arithmetic panics on sets it would never build).
func lcSafe(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return fn()
}

func TestLightClientDifferential(t *testing.T) {
	path := os.Getenv("LIGHTCLIENT_FUZZ")
	if path == "" {
		t.Skip("set LIGHTCLIENT_FUZZ to a file to write")
	}
	n := lcEnvInt("LIGHTCLIENT_FUZZ_N", 2000)
	rng := rand.New(rand.NewSource(int64(lcEnvInt("LIGHTCLIENT_FUZZ_SEED", 1))))
	out := lcFuzzFile{ChainID: lcSynChainID}

	s := newLCSyn(t)
	for h := int64(1); h <= lcSynLast; h++ {
		s.blocks[h] = s.make(h, lcSynOpts(h))
		out.Blocks = append(out.Blocks, lcEncode(t, s.blocks[h]))
	}
	classes := map[string]int{}
	for i := 0; i < n; i++ {
		c := lcFuzzBlock(t, rng, s)
		classes[c.Class]++
		out.Cases = append(out.Cases, c)
	}
	require.Greater(t, classes["ok"], n/20, "too few accepted blocks to mean anything: %v", classes)
	require.Greater(t, classes["refused"], n/20, "%v", classes)

	hand := lcHandTree(t)
	accepted := 0
	for i := 0; i < n; i++ {
		p := lcFuzzProofOf(t, rng, hand)
		if p.OK {
			accepted++
		}
		out.Proofs = append(out.Proofs, p)
	}
	require.Greater(t, accepted, n/20, "too few accepted proofs to mean anything")
	require.Greater(t, n-accepted, n/20)

	bz, err := json.Marshal(out)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, bz, 0o644))
	t.Logf("%d blocks %v, %d proofs (%d accepted) -> %s", n, classes, n, accepted, path)
}

// ---- blocks

func lcFuzzBlock(t *testing.T, rng *rand.Rand, s *lcSyn) lcFuzzCase {
	pick := func(n int) int { return rng.Intn(n) }
	trusted := int64(1 + pick(lcSynLast-1))
	height := trusted + 1 + int64(pick(int(lcSynLast-trusted)))
	var how []string
	note := func(f string, a ...any) { how = append(how, fmt.Sprintf(f, a...)) }
	if pick(40) == 0 {
		height = int64(1 + pick(lcSynLast))
		note("any height")
	}
	now := s.base.Add(time.Hour).Unix()

	// What is signed.
	o := lcSynOpts(height)
	signed := pick(3) == 0
	if signed {
		switch pick(9) {
		case 0:
			o.powers = map[int]int64{}
			for len(o.powers) < 1+pick(5) {
				o.powers[1+pick(8)] = int64(1 + pick(60))
			}
			o.next = o.powers
			note("signed by %v", o.powers)
		case 1:
			o.flags = map[int]cmtproto.BlockIDFlag{}
			for j := 0; j < 1+pick(3); j++ {
				o.flags[1+pick(8)] = []cmtproto.BlockIDFlag{cmtproto.BlockIDFlagNil, cmtproto.BlockIDFlagAbsent}[pick(2)]
			}
			note("flags %v", o.flags)
		case 2:
			o.time = s.blocks[trusted].Time.Add(time.Duration(pick(5)-2) * time.Nanosecond)
			note("time at the trusted header's")
		case 3:
			o.time = time.Unix(now, 0).Add(lcDrift).Add(time.Duration(pick(5)-2) * time.Nanosecond)
			note("time at the drift limit")
		case 4:
			o.chainID = lcSynChainID + "x"
			note("another chain")
		case 5:
			o.protocol = uint64(10 + pick(3))
			note("protocol %d", o.protocol)
		case 6:
			// A set that names validators twice.
			var vals []*types.Validator
			for j := 0; j < 2+pick(4); j++ {
				vals = append(vals, types.NewValidator(s.key(1+pick(4)).PubKey(), int64(1+pick(60))))
			}
			o.valset = &types.ValidatorSet{Validators: vals}
			note("a set with repeats")
		case 7:
			o.appHash = bytes.Repeat([]byte{byte(pick(256))}, 32)
			note("another app hash, signed")
		case 8:
			o.noLastID = true
			note("no last block id")
		}
	}
	lb := lcCopy(t, s.make(height, o))

	// What is changed after signing.
	sigs := lb.Commit.Signatures
	for m := 0; m < pick(3); m++ {
		i := pick(len(sigs))
		switch pick(22) {
		case 0:
			sigs[i].BlockIDFlag = types.BlockIDFlag(1 + pick(3))
			note("flag %d of entry %d", sigs[i].BlockIDFlag, i)
		case 1:
			sigs[i] = types.NewCommitSigAbsent()
			note("entry %d absent", i)
		case 2:
			sigs[i].BlockIDFlag = types.BlockIDFlagAbsent
			note("entry %d marked absent, not emptied", i)
		case 3:
			if len(sigs[i].Signature) > 0 {
				sigs[i].Signature[pick(len(sigs[i].Signature))] ^= 1 << pick(8)
				note("bit in signature %d", i)
			}
		case 4:
			sigs[i].Signature = sigs[i].Signature[:pick(len(sigs[i].Signature)+1)]
			note("signature %d cut to %d", i, len(sigs[i].Signature))
		case 5:
			sigs[i].Signature = append(sigs[i].Signature, make([]byte, []int{1, 32, types.MaxSignatureSize - 64, types.MaxSignatureSize - 63}[pick(4)])...)
			note("signature %d grown to %d", i, len(sigs[i].Signature))
		case 6:
			j := pick(len(sigs))
			sigs[i], sigs[j] = sigs[j], sigs[i]
			note("entries %d and %d swapped", i, j)
		case 7:
			sigs[i] = sigs[pick(len(sigs))]
			note("entry %d repeated", i)
		case 8:
			sigs[i].ValidatorAddress = s.key(1 + pick(8)).PubKey().Address()
			note("address of entry %d", i)
		case 9:
			sigs[i].ValidatorAddress = sigs[i].ValidatorAddress[:pick(len(sigs[i].ValidatorAddress)+1)]
			note("address of entry %d cut", i)
		case 10:
			sigs[i].Timestamp = sigs[i].Timestamp.Add(time.Duration(pick(3)-1) * time.Second)
			note("time of entry %d", i)
		case 11:
			lb.Commit.Signatures = append(sigs, sigs[i])
			sigs = lb.Commit.Signatures
			note("an entry added")
		case 12:
			lb.Commit.Signatures = sigs[:len(sigs)-1]
			sigs = lb.Commit.Signatures
			note("an entry dropped")
			if len(sigs) == 0 {
				m = 99
			}
		case 13:
			lb.Commit.Round = int32(pick(3))
			note("round %d", lb.Commit.Round)
		case 14:
			lb.Commit.Height += int64(pick(3) - 1)
			note("commit height %d", lb.Commit.Height)
		case 15:
			lb.Commit.BlockID.Hash = s.blocks[int64(1+pick(lcSynLast))].Commit.BlockID.Hash
			note("commit for another block")
		case 16:
			vals := lb.ValidatorSet.Validators
			v := vals[pick(len(vals))].Copy()
			v.VotingPower += int64(pick(3) - 1)
			lb.ValidatorSet = &types.ValidatorSet{Validators: append([]*types.Validator{v}, vals...)}
			note("a validator added to the set handed over")
		case 17:
			if vals := lb.ValidatorSet.Validators; len(vals) > 1 {
				lb.ValidatorSet = &types.ValidatorSet{Validators: vals[:len(vals)-1]}
				note("a validator dropped from the set handed over")
			}
		case 18:
			lb.ValidatorSet = s.blocks[int64(1+pick(lcSynLast))].ValidatorSet
			note("another height's validators")
		case 19:
			switch pick(6) {
			case 0:
				lb.Header.AppHash = bytes.Repeat([]byte{1}, 32)
			case 1:
				lb.Header.Time = lb.Header.Time.Add(time.Nanosecond)
			case 2:
				lb.Header.NextValidatorsHash = lb.Header.ValidatorsHash
			case 3:
				lb.Header.Height++
			case 4:
				lb.Header.ChainID += "x"
			case 5:
				lb.Header.LastBlockID = types.BlockID{}
			}
			note("header changed after signing")
		case 20:
			lb.Commit.BlockID.PartSetHeader.Total += uint32(pick(2))
			note("part count")
		case 21:
			sigs[i].Timestamp = time.Time{}
			note("zero time on entry %d", i)
		}
	}
	c := lcCase{Trusted: trusted, Height: height, Now: now, TrustingPeriodSeconds: int64(lcPeriod / time.Second), MaxClockDriftSeconds: int64(lcDrift / time.Second)}
	switch pick(30) {
	case 0:
		c.Now = s.blocks[trusted].Time.Add(lcPeriod).Unix() + int64(pick(3)-1)
		note("now at the trusting period's end")
	case 1:
		c.Now = lb.Time.Unix() - c.MaxClockDriftSeconds + int64(pick(3)-1)
		note("now at the drift limit")
	}
	b := lcEncode(t, lb)
	c.Block = &b
	c.Name = fmt.Sprintf("%d -> %d", trusted, height)
	class := "refused"
	if decoded, err := b.lightErr(); err == nil {
		// CometBFT's RPC provider sorts the set a node serves; the clients
		// take it in the order served (a node serves it sorted, and the
		// header's hash is over that order). So Go is given it as served.
		var rv ctypes.ResultValidators
		require.NoError(t, cmtjson.Unmarshal(b.Validators, &rv))
		for i, v := range rv.Validators {
			if i >= len(decoded.ValidatorSet.Validators) || !bytes.Equal(v.Address, decoded.ValidatorSet.Validators[i].Address) {
				decoded.ValidatorSet = &types.ValidatorSet{Validators: rv.Validators}
				break
			}
		}
		class = lcClass(lcSafe(func() error { return lcVerify(s.blocks[trusted], decoded, c) }))
	}
	return lcFuzzCase{lcCase: c, Class: class, How: strings.Join(how, "; ")}
}

// ---- proofs

func lcFuzzBytes(rng *rand.Rand, b []byte) []byte {
	out := append([]byte{}, b...)
	switch rng.Intn(6) {
	case 0:
		if len(out) > 0 {
			out[rng.Intn(len(out))] ^= 1 << rng.Intn(8)
		}
	case 1:
		out = out[:rng.Intn(len(out)+1)]
	case 2:
		out = append(out, byte(rng.Intn(256)))
	case 3:
		out = append([]byte{byte(rng.Intn(256))}, out...)
	case 4:
		if len(out) > 0 {
			i := rng.Intn(len(out))
			out = append(out[:i], out[i+1:]...)
		}
	case 5:
		extra := make([]byte, []int{1, 31, 32, 33, 34}[rng.Intn(5)])
		rng.Read(extra)
		out = append(out, extra...)
	}
	return out
}

// A random IAVL-like node prefix: three numbers in any encoding, then
// what may follow them.
func lcFuzzPrefix(rng *rand.Rand, layer int) []byte {
	num := func() []byte {
		v := []int64{0, 1, 2, int64(layer), int64(layer) - 1, int64(layer) + 1, -1, 7, 127, 128, 1 << 40, -1 << 40}[rng.Intn(12)]
		b := lcVarints(v)
		switch rng.Intn(12) {
		case 0: // not the shortest encoding
			b[len(b)-1] |= 0x80
			b = append(b, 0)
		case 1: // ten bytes, the last one too large
			b = append(bytes.Repeat([]byte{0x80 | byte(rng.Intn(128))}, 9), byte(rng.Intn(4)))
		case 2:
			b = bytes.Repeat([]byte{0xff}, 1+rng.Intn(11))
		}
		return b
	}
	var out []byte
	for i := 0; i < []int{3, 3, 3, 3, 3, 3, 2, 4}[rng.Intn(8)]; i++ {
		out = append(out, num()...)
	}
	tail := make([]byte, []int{0, 1, 1, 1, 34, 34, 2, 33, 35}[rng.Intn(9)])
	rng.Read(tail)
	if len(tail) > 0 && rng.Intn(2) == 0 {
		tail[0] = 0x20
	}
	return append(out, tail...)
}

func lcFuzzExistence(rng *rand.Rand, p *ics23.ExistenceProof) string {
	hashes := []ics23.HashOp{ics23.HashOp_NO_HASH, ics23.HashOp_SHA256, ics23.HashOp_SHA256, ics23.HashOp_SHA512, ics23.HashOp_KECCAK256}
	lengths := []ics23.LengthOp{ics23.LengthOp_NO_PREFIX, ics23.LengthOp_VAR_PROTO, ics23.LengthOp_VAR_PROTO, ics23.LengthOp_REQUIRE_32_BYTES}
	if p.Leaf == nil {
		return "no leaf"
	}
	i := 0
	if len(p.Path) > 0 {
		i = rng.Intn(len(p.Path))
	}
	switch rng.Intn(17) {
	case 0:
		p.Leaf.Prefix = lcFuzzPrefix(rng, 0)
		return "leaf prefix"
	case 1:
		p.Leaf.Hash = hashes[rng.Intn(len(hashes))]
		return "leaf hash"
	case 2:
		p.Leaf.PrehashKey = hashes[rng.Intn(len(hashes))]
		return "leaf key prehash"
	case 3:
		p.Leaf.PrehashValue = hashes[rng.Intn(len(hashes))]
		return "leaf value prehash"
	case 4:
		p.Leaf.Length = lengths[rng.Intn(len(lengths))]
		return "leaf length"
	case 5:
		p.Leaf.Prefix = lcFuzzBytes(rng, p.Leaf.Prefix)
		return "leaf prefix bytes"
	case 6:
		if len(p.Path) > 0 {
			p.Path[i].Prefix = lcFuzzPrefix(rng, i+1)
			return "inner prefix"
		}
	case 7:
		if len(p.Path) > 0 {
			p.Path[i].Prefix = lcFuzzBytes(rng, p.Path[i].Prefix)
			return "inner prefix bytes"
		}
	case 8:
		if len(p.Path) > 0 {
			p.Path[i].Suffix = lcFuzzBytes(rng, p.Path[i].Suffix)
			return "inner suffix bytes"
		}
	case 9:
		if len(p.Path) > 0 {
			p.Path[i].Hash = hashes[rng.Intn(len(hashes))]
			return "inner hash"
		}
	case 10:
		if len(p.Path) > 0 {
			p.Path = append(p.Path[:i], p.Path[i+1:]...)
			return "inner step dropped"
		}
	case 11:
		if len(p.Path) > 0 {
			p.Path = append(p.Path, p.Path[i])
			return "inner step repeated"
		}
	case 12:
		if len(p.Path) > 1 {
			p.Path[0], p.Path[1] = p.Path[1], p.Path[0]
			return "inner steps swapped"
		}
	case 13:
		p.Path = nil
		return "no inner steps"
	case 14:
		p.Leaf = nil
		return "no leaf"
	case 15:
		if len(p.Path) > 0 {
			// Move bytes between the prefix and the suffix: the node hashes the same.
			op := p.Path[i]
			if len(op.Suffix) > 0 && rng.Intn(2) == 0 {
				op.Suffix = op.Suffix[:len(op.Suffix)-1]
			} else {
				op.Prefix = append(op.Prefix, byte(rng.Intn(256)))
			}
			return "inner bytes moved"
		}
	case 16:
		return "as it is"
	}
	return "as it is"
}

func lcFuzzProofOf(t *testing.T, rng *rand.Rand, hand lcHand) lcFuzzProof {
	exist := func(p *ics23.ExistenceProof) *ics23.CommitmentProof {
		return &ics23.CommitmentProof{Proof: &ics23.CommitmentProof_Exist{Exist: p}}
	}
	i := rng.Intn(len(hand.proofs))
	key, value := hand.keys[i], hand.values[i]
	var how []string
	var proof *ics23.CommitmentProof
	root := hand.root
	// rooted: the forged step's own root is taken as the store's, so only
	// the shape rules can refuse it.
	rooted := func(p *ics23.ExistenceProof) bool {
		if p.Leaf == nil {
			return false
		}
		r, err := p.Calculate()
		if err != nil {
			return false
		}
		root = r
		return true
	}
	switch kind := rng.Intn(10); {
	case kind < 5: // one key, there
		e := lcCloneExist(t, hand.proofs[i])
		how = append(how, "existence: "+lcFuzzExistence(rng, e))
		if rng.Intn(4) == 0 {
			how = append(how, lcFuzzExistence(rng, e))
		}
		if rng.Intn(8) > 0 && rooted(e) {
			how = append(how, "rooted")
		}
		proof = exist(e)
	case kind < 8: // a key that is not there, by one or two neighbours
		l, r := rng.Intn(len(hand.proofs)+1)-1, rng.Intn(len(hand.proofs)+1)-1
		if rng.Intn(2) == 0 { // true neighbours
			l = rng.Intn(len(hand.proofs)+1) - 1
			r = l + 1
			if r == len(hand.proofs) {
				r = -1
			}
		}
		var left, right *ics23.ExistenceProof
		if l >= 0 {
			left = lcCloneExist(t, hand.proofs[l])
		}
		if r >= 0 {
			right = lcCloneExist(t, hand.proofs[r])
		}
		key = []byte(fmt.Sprintf("hand/k%d", rng.Intn(10)))
		if rng.Intn(6) == 0 {
			key = hand.keys[rng.Intn(len(hand.keys))]
		}
		value = nil
		how = append(how, fmt.Sprintf("absence of %s by %d and %d", key, l, r))
		if rng.Intn(2) == 0 {
			side := left
			if side == nil || (right != nil && rng.Intn(2) == 0) {
				side = right
			}
			if side != nil {
				how = append(how, lcFuzzExistence(rng, side))
				if (left == nil || right == nil) && rooted(side) {
					how = append(how, "rooted")
				}
			}
		}
		proof = &ics23.CommitmentProof{Proof: &ics23.CommitmentProof_Nonexist{Nonexist: &ics23.NonExistenceProof{Key: key, Left: left, Right: right}}}
	case kind == 8: // the answer disagrees with the proof
		proof = exist(lcCloneExist(t, hand.proofs[i]))
		switch rng.Intn(3) {
		case 0:
			value = lcFuzzBytes(rng, value)
			how = append(how, "answered value changed")
		case 1:
			key = lcFuzzBytes(rng, key)
			how = append(how, "answered key changed")
		case 2:
			value = nil
			how = append(how, "answered as absent")
		}
	default:
		proof = exist(lcCloneExist(t, hand.proofs[i]))
		how = append(how, "as it is")
	}
	var simple func(*ics23.ExistenceProof)
	if rng.Intn(5) == 0 {
		simple = func(up *ics23.ExistenceProof) {
			switch rng.Intn(8) {
			case 0:
				up.Path[0].Prefix = lcFuzzBytes(rng, up.Path[0].Prefix)
			case 1:
				up.Path[0].Suffix = lcFuzzBytes(rng, up.Path[0].Suffix)
			case 2:
				up.Leaf = &ics23.LeafOp{Hash: ics23.HashOp_SHA256, PrehashValue: ics23.HashOp_SHA256, Length: ics23.LengthOp_VAR_PROTO, Prefix: lcFuzzBytes(rng, []byte{0})}
			case 3:
				up.Path = nil
			case 4:
				up.Path = append(up.Path, &ics23.InnerOp{Hash: ics23.HashOp_SHA256, Prefix: append([]byte{1}, bytes.Repeat([]byte{9}, 32)...)})
			case 5:
				up.Path[0] = &ics23.InnerOp{Hash: ics23.HashOp_SHA256, Prefix: append([]byte{byte(rng.Intn(3))}, bytes.Repeat([]byte{9}, []int{31, 32, 33}[rng.Intn(3)])...)}
			case 6:
				up.Leaf = &ics23.LeafOp{Hash: ics23.HashOp_SHA256, PrehashKey: ics23.HashOp(rng.Intn(2)), PrehashValue: ics23.HashOp(rng.Intn(2)), Length: ics23.LengthOp(rng.Intn(2)), Prefix: []byte{0}}
			case 7:
				up.Key = lcFuzzBytes(rng, up.Key)
			}
			how = append(how, "app hash step changed")
		}
	}
	p, r := lcHandProof(t, "", key, value, proof, root, simple)
	// The answer's envelope.
	switch rng.Intn(25) {
	case 0:
		r.ProofOps.Ops[rng.Intn(2)].Type = []string{"ics23:iavl", "ics23:simple", "ics23:smt", ""}[rng.Intn(4)]
		how = append(how, "step type")
	case 1:
		j := rng.Intn(2)
		r.ProofOps.Ops[j].Key = lcFuzzBytes(rng, r.ProofOps.Ops[j].Key)
		how = append(how, "step key")
	case 2:
		j := rng.Intn(2)
		r.ProofOps.Ops[j].Data = lcFuzzBytes(rng, r.ProofOps.Ops[j].Data)
		how = append(how, "step bytes")
	case 3:
		r.ProofOps.Ops = r.ProofOps.Ops[:1]
		how = append(how, "one step")
	case 4:
		r.ProofOps.Ops = append(r.ProofOps.Ops, r.ProofOps.Ops[rng.Intn(2)])
		how = append(how, "three steps")
	case 5:
		r.Key = lcFuzzBytes(rng, r.Key)
		how = append(how, "answer key")
	}
	p.Response = lcResponseJSON(t, r)
	// The clients are asked for the key in p.Key and check the answer against it.
	err := lcSafe(func() error { return lcCheckProof(p, r) })
	if err == nil && !bytes.Equal(r.Key, mustHex(t, p.Key)) {
		err = fmt.Errorf("the answer is for another key")
	}
	// The clients take only what a store gives: a tree's proof, then the
	// app hash's. The SDK also takes a proof whose steps are labelled the
	// other way round when its shape happens to fit the other rule.
	if err == nil && (len(r.ProofOps.Ops) != 2 || r.ProofOps.Ops[0].Type != "ics23:iavl" || r.ProofOps.Ops[1].Type != "ics23:simple") {
		err = fmt.Errorf("not a tree's proof and then the app hash's")
	}
	return lcFuzzProof{Store: p.Store, Key: p.Key, AppHash: p.AppHash, Response: p.Response, OK: err == nil, How: strings.Join(how, "; ")}
}

func mustHex(t *testing.T, s string) []byte {
	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	return b
}

var _ = abci.ResponseQuery{}
