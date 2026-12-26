package vectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/store/rootmulti"
	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/crypto/merkle"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/light"
	"github.com/cometbft/cometbft/light/provider"
	mockp "github.com/cometbft/cometbft/light/provider/mock"
	dbs "github.com/cometbft/cometbft/light/store/db"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cmtversion "github.com/cometbft/cometbft/proto/tendermint/version"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	ics23 "github.com/cosmos/ics23/go"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/x/accountauth"
)

// clients/testdata/lightclient.json: what the light clients in clients/ts
// and clients/python must accept and refuse (docs/LIGHT-CLIENT.md), with
// every expected answer taken from the Go code the chain runs: CometBFT's
// light verifier and light client for headers and commits, and the SDK
// store's proof runtime (ICS-23) for state.
//
// Two chains:
//
//   - "synthetic": 40 blocks built here with CometBFT's own types from
//     fixed ed25519 keys, so the cases can be exact: a validator set that
//     turns over completely (so skipping has to bisect), nil precommits
//     that carry real signatures, a commit at exactly two thirds, a
//     signer at exactly one third of the trusted set, forks.
//   - "devnet": headers, commits, validator sets and state proofs
//     recorded from a three-validator aether-rc devnet whose voting power
//     follows mining work across epoch boundaries
//     (scripts/rc/light-client.sh), plus forgeries made from them.
//
// go test ./clients/vectors -update-vectors rebuilds the file from this
// code and the recording already in it. Recording again needs the devnet:
// RECORD=yes scripts/rc/light-client.sh.

var (
	lcRPC      = flag.String("lightclient-rpc", "", "with -update-vectors: record the devnet half of lightclient.json from this CometBFT RPC")
	lcFrom     = flag.Int64("lightclient-from", 0, "first height to record")
	lcTo       = flag.Int64("lightclient-to", 0, "last height to record")
	lcAccounts = flag.String("lightclient-accounts", "", "comma-separated addresses whose balances, accounts and rotation records to record")
)

const (
	lcSynChainID = "aether-rc-lightvectors"
	// A denom nobody holds: its balance is proven absent.
	lcAbsentDenom = "ibc/0000000000000000000000000000000000000000000000000000000000000000"
	lcPeriod      = 24 * time.Hour
	lcDrift       = 10 * time.Second
)

// A block as a node's RPC gives it: the results of /commit and /validators.
type lcBlock struct {
	Height     int64           `json:"height"`
	Commit     json.RawMessage `json:"commit"`
	Validators json.RawMessage `json:"validators"`
}

type lcHashes struct {
	Height         int64    `json:"height"`
	HeaderHash     string   `json:"headerHash"`
	ValidatorsHash string   `json:"validatorsHash"`
	TotalPower     string   `json:"totalPower"`
	SignBytes      []string `json:"signBytes,omitempty"` // what each commit signature signs, hex; "" for an absent one
}

// One step of verification: from the chain's block at Trusted to Block (or
// the chain's block at Height), at time Now.
type lcCase struct {
	Name                  string   `json:"name"`
	Trusted               int64    `json:"trusted"`
	Height                int64    `json:"height"`
	Block                 *lcBlock `json:"block,omitempty"`
	Now                   int64    `json:"now"` // unix seconds
	TrustingPeriodSeconds int64    `json:"trustingPeriodSeconds"`
	MaxClockDriftSeconds  int64    `json:"maxClockDriftSeconds"`
	Expect                string   `json:"expect"` // "ok", or why it is refused
}

// A whole client run: trust the block at Trust, ask for Target. Overrides
// replaces what the node serves at a height by a case's forged block.
type lcScenario struct {
	Name                  string            `json:"name"`
	Trust                 int64             `json:"trust"`
	Target                int64             `json:"target"`
	Now                   int64             `json:"now"`
	TrustingPeriodSeconds int64             `json:"trustingPeriodSeconds"`
	Overrides             map[string]string `json:"overrides,omitempty"`
	Expect                string            `json:"expect"`
}

type lcChain struct {
	ChainID   string       `json:"chainId"`
	Note      string       `json:"note"`
	Blocks    []lcBlock    `json:"blocks"`
	Hashes    []lcHashes   `json:"hashes"`
	Cases     []lcCase     `json:"cases"`
	Scenarios []lcScenario `json:"scenarios"`
}

// A state proof: the value under Key in Store at Height, as abci_query
// (prove=true) answered, checked against AppHash: the app hash in the
// header at Height+1.
type lcProof struct {
	Name     string          `json:"name"`
	Note     string          `json:"note,omitempty"`
	Recorded bool            `json:"recorded,omitempty"` // as the devnet answered; the others are forgeries
	Kind     string          `json:"kind"`               // balance | account | rotation
	Address  string          `json:"address"`
	Denom    string          `json:"denom,omitempty"`
	Height   int64           `json:"height"`
	Store    string          `json:"store"`
	Key      string          `json:"key"`     // hex
	AppHash  string          `json:"appHash"` // hex
	Response json.RawMessage `json:"response"`
	Expect   string          `json:"expect"` // "ok", "invalid_proof", or "unprovable_absence"
	Result   *lcProofResult  `json:"result,omitempty"`
}

type lcProofResult struct {
	Exists bool `json:"exists"`
	// balance
	Amount string `json:"amount,omitempty"`
	// account
	TypeURL       string `json:"typeUrl,omitempty"`
	PubKey        string `json:"pubKey,omitempty"` // hex; "" when none is stored
	AccountNumber string `json:"accountNumber,omitempty"`
	Sequence      string `json:"sequence,omitempty"`
	// rotation
	Nonce         string `json:"nonce,omitempty"`
	RecoveryNonce string `json:"recoveryNonce,omitempty"`
	PendingPubKey string `json:"pendingPubKey,omitempty"`
	PendingHeight string `json:"pendingHeight,omitempty"`
}

type lcVectors struct {
	Note      string    `json:"note"`
	Synthetic lcChain   `json:"synthetic"`
	Solo      lcChain   `json:"solo"`
	Devnet    lcChain   `json:"devnet"`
	Proofs    []lcProof `json:"proofs"`
	Ed25519   []lcSig   `json:"ed25519"`
}

// ---- blocks to and from the RPC's JSON

func lcEncode(t *testing.T, lb *types.LightBlock) lcBlock {
	commit, err := cmtjson.Marshal(ctypes.ResultCommit{SignedHeader: *lb.SignedHeader, CanonicalCommit: true})
	require.NoError(t, err)
	n := len(lb.ValidatorSet.Validators)
	vals, err := cmtjson.Marshal(ctypes.ResultValidators{BlockHeight: lb.Height, Validators: lb.ValidatorSet.Validators, Count: n, Total: n})
	require.NoError(t, err)
	return lcBlock{Height: lb.Height, Commit: commit, Validators: vals}
}

func (b lcBlock) light(t *testing.T) *types.LightBlock {
	lb, err := b.lightErr()
	require.NoError(t, err)
	return lb
}

// lightErr reads a block as CometBFT's RPC client would; an error is a
// block it refuses before any verification.
func (b lcBlock) lightErr() (*types.LightBlock, error) {
	var rc ctypes.ResultCommit
	if err := cmtjson.Unmarshal(b.Commit, &rc); err != nil {
		return nil, err
	}
	var rv ctypes.ResultValidators
	if err := cmtjson.Unmarshal(b.Validators, &rv); err != nil {
		return nil, err
	}
	// A forged set may name one validator twice. CometBFT's constructor
	// panics on that (so its RPC provider can't even hand such a set
	// over); the set is taken as given, to put the verifier itself to it.
	seen := map[string]bool{}
	for _, v := range rv.Validators {
		if seen[string(v.Address)] {
			return &types.LightBlock{SignedHeader: &rc.SignedHeader, ValidatorSet: &types.ValidatorSet{Validators: rv.Validators}}, nil
		}
		seen[string(v.Address)] = true
	}
	vs, err := types.ValidatorSetFromExistingValidators(rv.Validators)
	if err != nil {
		return nil, err
	}
	return &types.LightBlock{SignedHeader: &rc.SignedHeader, ValidatorSet: vs}, nil
}

func lcHashesOf(lb *types.LightBlock, chainID string, signBytes bool) lcHashes {
	h := lcHashes{
		Height:         lb.Height,
		HeaderHash:     strings.ToUpper(hex.EncodeToString(lb.Header.Hash())),
		ValidatorsHash: strings.ToUpper(hex.EncodeToString(lb.ValidatorSet.Hash())),
		TotalPower:     fmt.Sprint(lb.ValidatorSet.TotalVotingPower()),
	}
	if signBytes {
		for i, s := range lb.Commit.Signatures {
			if s.BlockIDFlag == types.BlockIDFlagAbsent {
				h.SignBytes = append(h.SignBytes, "")
				continue
			}
			h.SignBytes = append(h.SignBytes, hex.EncodeToString(lb.Commit.VoteSignBytes(chainID, int32(i))))
		}
	}
	return h
}

// lcVerify is one verification step exactly as CometBFT's light client
// makes it: trusted is the block at the trusted height with its own
// validator set.
func lcVerify(trusted, untrusted *types.LightBlock, c lcCase) error {
	return light.Verify(trusted.SignedHeader, trusted.ValidatorSet, untrusted.SignedHeader, untrusted.ValidatorSet,
		time.Duration(c.TrustingPeriodSeconds)*time.Second, time.Unix(c.Now, 0), time.Duration(c.MaxClockDriftSeconds)*time.Second, light.DefaultTrustLevel)
}

// What CometBFT's errors tell apart. Every other refusal is "refused":
// the vectors name the reason, the clients must give that reason, and Go
// must refuse.
func lcClass(err error) string {
	var expired light.ErrOldHeaderExpired
	var untrusted light.ErrNewValSetCantBeTrusted
	switch {
	case err == nil:
		return "ok"
	case errors.As(err, &expired):
		return "trust_expired"
	case errors.As(err, &untrusted):
		return "insufficient_trust"
	}
	return "refused"
}

func lcClassOfExpect(expect string) string {
	switch expect {
	case "ok", "trust_expired", "insufficient_trust":
		return expect
	}
	return "refused"
}

// ---- the synthetic chain

type lcSyn struct {
	t      *testing.T
	keys   map[int]ed25519.PrivKey
	base   time.Time
	blocks map[int64]*types.LightBlock
	// Which chain: its ID and who validates at each height.
	chainID  string
	schedule func(h int64) map[int]int64
}

func (s *lcSyn) key(i int) ed25519.PrivKey {
	if k, ok := s.keys[i]; ok {
		return k
	}
	k := ed25519.GenPrivKeyFromSecret([]byte(fmt.Sprintf("aether light client vector validator %d", i)))
	s.keys[i] = k
	return k
}

func (s *lcSyn) set(powers map[int]int64) *types.ValidatorSet {
	vals := make([]*types.Validator, 0, len(powers))
	for i, p := range powers {
		vals = append(vals, types.NewValidator(s.key(i).PubKey(), p))
	}
	return types.NewValidatorSet(vals)
}

// The schedule: power moves every five blocks ("epochs"), a newcomer
// entering at 10%, until none of the first validators is left.
func lcSchedule(h int64) map[int]int64 {
	switch {
	case h <= 10:
		return map[int]int64{1: 50, 2: 30, 3: 20}
	case h <= 15:
		return map[int]int64{1: 40, 2: 30, 3: 20, 4: 10}
	case h <= 20:
		return map[int]int64{1: 30, 2: 30, 3: 20, 4: 20}
	case h <= 25:
		return map[int]int64{2: 30, 3: 10, 4: 30, 5: 30}
	case h <= 30:
		return map[int]int64{4: 40, 5: 40, 6: 40}
	}
	return map[int]int64{5: 50, 6: 50}
}

type lcBlockOpts struct {
	chainID  string
	powers   map[int]int64                // the signing set; default: the schedule
	next     map[int]int64                // default: the schedule at h+1
	time     time.Time                    // default: base + 6 s per block
	appHash  []byte                       // default: sha256("app <h>")
	dataHash []byte                       // default: sha256("data <h>")
	results  []byte                       // the last results hash; default: sha256("results <h>")
	flags    map[int]cmtproto.BlockIDFlag // by validator number; default: commit
	lastID   types.BlockID                // default: the chain's block at h-1
	noLastID bool
	protocol uint64              // the block protocol version; default 11
	valset   *types.ValidatorSet // the signing set as given (it may name a validator twice); overrides powers
}

func (s *lcSyn) keyOf(addr []byte) ed25519.PrivKey {
	for _, k := range s.keys {
		if bytes.Equal(k.PubKey().Address(), addr) {
			return k
		}
	}
	s.t.Fatalf("no key for validator %X", addr)
	return nil
}

func (s *lcSyn) numberOf(addr []byte) int {
	for i, k := range s.keys {
		if bytes.Equal(k.PubKey().Address(), addr) {
			return i
		}
	}
	return 0
}

func (s *lcSyn) make(h int64, o lcBlockOpts) *types.LightBlock {
	if o.chainID == "" {
		o.chainID = s.chainID
	}
	if o.powers == nil {
		o.powers = s.schedule(h)
	}
	if o.next == nil {
		o.next = s.schedule(h + 1)
	}
	if o.time.IsZero() {
		o.time = s.base.Add(time.Duration(h) * 6 * time.Second)
	}
	if o.appHash == nil {
		sum := sha256.Sum256([]byte(fmt.Sprintf("app %d", h)))
		o.appHash = sum[:]
	}
	if o.lastID.IsZero() && !o.noLastID && h > 1 {
		if prev, ok := s.blocks[h-1]; ok {
			o.lastID = prev.Commit.BlockID
		}
	}
	vals, next := s.set(o.powers), s.set(o.next)
	if o.valset != nil {
		vals, next = o.valset, o.valset
	}
	if o.protocol == 0 {
		o.protocol = 11
	}
	sum := func(text string) []byte { x := sha256.Sum256([]byte(fmt.Sprintf("%s %d", text, h))); return x[:] }
	if o.dataHash == nil {
		o.dataHash = sum("data")
	}
	if o.results == nil {
		o.results = sum("results")
	}
	header := &types.Header{
		Version:            cmtversion.Consensus{Block: o.protocol},
		ChainID:            o.chainID,
		Height:             h,
		Time:               o.time,
		LastBlockID:        o.lastID,
		LastCommitHash:     sum("last commit"),
		DataHash:           o.dataHash,
		ValidatorsHash:     vals.Hash(),
		NextValidatorsHash: next.Hash(),
		ConsensusHash:      sum("consensus"),
		AppHash:            o.appHash,
		LastResultsHash:    o.results,
		EvidenceHash:       sum("evidence"),
		ProposerAddress:    vals.Validators[0].Address,
	}
	blockID := types.BlockID{Hash: header.Hash(), PartSetHeader: types.PartSetHeader{Total: 1, Hash: sum("parts")}}
	commit := &types.Commit{Height: h, Round: 0, BlockID: blockID}
	for i, v := range vals.Validators {
		flag := o.flags[s.numberOf(v.Address)]
		if flag == cmtproto.BlockIDFlagUnknown {
			flag = cmtproto.BlockIDFlagCommit
		}
		if flag == cmtproto.BlockIDFlagAbsent {
			commit.Signatures = append(commit.Signatures, types.NewCommitSigAbsent())
			continue
		}
		// Each vote carries its own time, a little after the block's.
		vote := &types.Vote{
			Type: cmtproto.PrecommitType, Height: h, Round: 0,
			Timestamp:        o.time.Add(time.Duration(1000+137*i) * time.Millisecond),
			ValidatorAddress: v.Address, ValidatorIndex: int32(i),
		}
		if flag == cmtproto.BlockIDFlagCommit {
			vote.BlockID = blockID
		}
		sig, err := s.keyOf(v.Address).Sign(types.VoteSignBytes(o.chainID, vote.ToProto()))
		require.NoError(s.t, err)
		commit.Signatures = append(commit.Signatures, types.CommitSig{
			BlockIDFlag: types.BlockIDFlag(flag), ValidatorAddress: v.Address, Timestamp: vote.Timestamp, Signature: sig,
		})
	}
	return &types.LightBlock{SignedHeader: &types.SignedHeader{Header: header, Commit: commit}, ValidatorSet: vals}
}

// A deep copy through the RPC's JSON, to change without touching the original.
func lcCopy(t *testing.T, lb *types.LightBlock) *types.LightBlock { return lcEncode(t, lb).light(t) }

const lcSynLast = 40

func newLCSyn(t *testing.T) *lcSyn {
	s := &lcSyn{t: t, keys: map[int]ed25519.PrivKey{}, base: time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC), blocks: map[int64]*types.LightBlock{},
		chainID: lcSynChainID, schedule: lcSchedule}
	for i := 1; i <= 8; i++ {
		s.key(i)
	}
	return s
}

// What the chain itself does at a height, beyond the schedule.
func lcSynOpts(h int64) lcBlockOpts {
	switch h {
	case 7:
		return lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{3: cmtproto.BlockIDFlagNil}}
	case 9:
		return lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{3: cmtproto.BlockIDFlagAbsent}}
	}
	return lcBlockOpts{}
}

func buildLCSynthetic(t *testing.T) lcChain {
	s := newLCSyn(t)
	const last = lcSynLast
	chain := lcChain{
		ChainID: lcSynChainID,
		Note: "Built by CometBFT's own types from fixed keys. Validators by number and power: heights 1-10 {1:50, 2:30, 3:20}; 11-15 {1:40, 2:30, 3:20, 4:10}; " +
			"16-20 {1:30, 2:30, 3:20, 4:20}; 21-25 {2:30, 3:10, 4:30, 5:30}; 26-30 {4:40, 5:40, 6:40}; 31-40 {5:50, 6:50}. Blocks are 6 s apart. " +
			"In the chain itself validator 3 precommits nil at height 7 and is absent at height 9.",
	}
	for h := int64(1); h <= last; h++ {
		lb := s.make(h, lcSynOpts(h))
		s.blocks[h] = lb
		chain.Blocks = append(chain.Blocks, lcEncode(t, lb))
		chain.Hashes = append(chain.Hashes, lcHashesOf(lb, lcSynChainID, true))
	}
	now := s.base.Add(time.Hour).Unix()
	timeOf := func(h int64) time.Time { return s.blocks[h].Time }
	add := func(name string, trusted, height int64, forged *types.LightBlock, expect string, tweak func(*lcCase)) {
		c := lcCase{Name: name, Trusted: trusted, Height: height, Now: now, TrustingPeriodSeconds: int64(lcPeriod / time.Second), MaxClockDriftSeconds: int64(lcDrift / time.Second), Expect: expect}
		if forged != nil {
			b := lcEncode(t, forged)
			c.Block = &b
		}
		if tweak != nil {
			tweak(&c)
		}
		chain.Cases = append(chain.Cases, c)
	}
	nilFlag, absent := cmtproto.BlockIDFlagNil, cmtproto.BlockIDFlagAbsent

	// What the chain itself holds.
	add("the next block", 5, 6, nil, "ok", nil)
	add("the next block, one validator precommitting nil", 6, 7, nil, "ok", nil)
	add("the next block, one validator absent", 8, 9, nil, "ok", nil)
	add("skipping within one validator set", 2, 10, nil, "ok", nil)
	add("skipping across a boundary: the trusted validators still sign", 5, 15, nil, "ok", nil)
	add("skipping across two boundaries", 5, 20, nil, "ok", nil)
	add("across the boundary itself: the next validators are those the trusted header names", 10, 11, nil, "ok", nil)
	add("skipping to a set the trusted validators hold only 30 of 100 in", 22, 31, nil, "insufficient_trust", nil)
	add("skipping past every trusted validator", 5, 40, nil, "insufficient_trust", nil)
	add("a block below the trusted one", 10, 6, nil, "height_not_above_trusted", nil)
	add("the trusted block again", 10, 10, nil, "height_not_above_trusted", nil)

	// Time.
	add("the trusted header is older than the trusting period", 5, 6, nil, "trust_expired", func(c *lcCase) {
		c.Now = timeOf(5).Add(lcPeriod).Unix() + 1
	})
	add("the trusted header is one second inside the trusting period", 5, 6, nil, "ok", func(c *lcCase) {
		c.Now = timeOf(5).Add(lcPeriod).Unix() - 1
	})
	add("a header from the future", 5, 20, nil, "header_from_future", func(c *lcCase) {
		c.Now = timeOf(20).Unix() - 60
	})
	add("a header inside the allowed clock drift", 5, 20, nil, "ok", func(c *lcCase) {
		c.Now = timeOf(20).Unix() - 5
	})
	add("a later height with an earlier time", 5, 8, s.make(8, lcBlockOpts{time: timeOf(5).Add(-time.Second)}), "time_not_after_trusted", nil)

	// Nil precommits: they carry valid signatures and never count.
	add("nil precommits beside 70 of 100 committing", 5, 6, s.make(6, lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{2: nilFlag}}), "ok", nil)
	add("valid signatures from all, but only 50 of 100 commit: the rest are nil", 5, 6,
		s.make(6, lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{2: nilFlag, 3: nilFlag}}), "insufficient_voting_power", nil)
	add("only 50 of 100 sign", 5, 6, s.make(6, lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{2: absent, 3: absent}}), "insufficient_voting_power", nil)
	add("exactly two thirds commit (80 of 120), one nil", 25, 26, s.make(26, lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{6: nilFlag}}), "insufficient_voting_power", nil)
	add("exactly two thirds commit (80 of 120), one absent", 25, 26, s.make(26, lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{6: absent}}), "insufficient_voting_power", nil)
	add("skipping: nil precommits from trusted validators give no trust", 5, 9,
		s.make(9, lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{1: nilFlag, 2: nilFlag}}), "insufficient_trust", nil)

	// Signatures.
	bad := lcCopy(t, s.blocks[6])
	bad.Commit.Signatures[0].Signature[7] ^= 0x01
	add("a signature with one bit changed", 5, 6, bad, "bad_signature", nil)
	swapped := lcCopy(t, s.blocks[6])
	swapped.Commit.Signatures[0].Signature, swapped.Commit.Signatures[1].Signature = swapped.Commit.Signatures[1].Signature, swapped.Commit.Signatures[0].Signature
	add("two validators' signatures swapped", 5, 6, swapped, "bad_signature", nil)
	stamped := lcCopy(t, s.blocks[6])
	stamped.Commit.Signatures[0].Timestamp = stamped.Commit.Signatures[0].Timestamp.Add(time.Nanosecond)
	add("a signature's timestamp moved by a nanosecond", 5, 6, stamped, "bad_signature", nil)
	// CometBFT stops checking once more than two thirds is reached, in the
	// commit's order: a broken signature after that point is never read.
	late := lcCopy(t, s.blocks[6])
	late.Commit.Signatures[2].Signature[7] ^= 0x01
	add("a broken signature after two thirds is already reached (never read, as in CometBFT)", 5, 6, late, "ok", nil)
	otherChain := s.make(6, lcBlockOpts{chainID: "aether-rc-elsewhere"})
	add("a block signed for another chain ID", 5, 6, otherChain, "chain_id_mismatch", nil)
	replay := lcCopy(t, otherChain)
	replay.Header.ChainID = lcSynChainID
	add("another chain's block relabelled with this chain's ID", 5, 6, replay, "header_hash_mismatch", nil)

	// The header, the commit and the validators must belong together.
	tampered := lcCopy(t, s.blocks[6])
	tampered.Header.AppHash = bytes.Repeat([]byte{0xAA}, 32)
	add("the app hash changed after signing", 5, 6, tampered, "header_hash_mismatch", nil)
	wrongVals := lcCopy(t, s.blocks[6])
	wrongVals.ValidatorSet = s.set(map[int]int64{1: 50, 2: 30, 3: 21})
	add("a validator's power raised in the set handed over", 5, 6, wrongVals, "validators_hash_mismatch", nil)
	wrongHeight := lcCopy(t, s.blocks[6])
	wrongHeight.Commit.Height = 7
	add("a commit for another height", 5, 6, wrongHeight, "invalid_commit", nil)
	short := lcCopy(t, s.blocks[6])
	short.Commit.Signatures = short.Commit.Signatures[:2]
	add("a commit with a signature missing from the list", 5, 6, short, "invalid_commit", nil)
	misplaced := lcCopy(t, s.blocks[6])
	misplaced.Commit.Signatures[0], misplaced.Commit.Signatures[1] = misplaced.Commit.Signatures[1], misplaced.Commit.Signatures[0]
	add("commit signatures out of the validator set's order", 5, 6, misplaced, "invalid_commit", nil)

	// Forks: blocks that are sound in themselves, signed by the wrong people.
	strangers := map[int]int64{7: 60, 8: 40}
	add("the next block signed by validators the trusted header doesn't name", 5, 6,
		s.make(6, lcBlockOpts{powers: strangers, next: strangers}), "next_validators_mismatch", nil)
	add("a later block signed by validators nobody trusts", 5, 12,
		s.make(12, lcBlockOpts{powers: strangers, next: strangers}), "insufficient_trust", nil)
	bad40 := lcCopy(t, s.blocks[40])
	bad40.Commit.Signatures[0].Signature[20] ^= 0x10
	add("the block at 40 with a signature changed", 39, 40, bad40, "bad_signature", nil)
	fork40 := s.make(40, lcBlockOpts{powers: strangers, next: strangers})
	add("a fork at 40 by validators nobody trusts", 39, 40, fork40, "next_validators_mismatch", nil)
	// Validator 5 holds exactly a third of the trusted set at 30 (40 of
	// 120), and signs a fork alone in a set where it holds 100 of 110.
	third := map[int]int64{5: 100, 1: 10}
	add("a fork signed by exactly one third of the trusted power", 30, 35,
		s.make(35, lcBlockOpts{powers: third, next: third, flags: map[int]cmtproto.BlockIDFlag{1: absent}}), "insufficient_trust", nil)
	// Just over a third is enough to mislead a skipping client: the known limit.
	overThird := map[int]int64{5: 100, 6: 100, 1: 20}
	add("a fork signed by two thirds of the trusted power (the limit of any light client: accepted)", 30, 35,
		s.make(35, lcBlockOpts{powers: overThird, next: overThird, flags: map[int]cmtproto.BlockIDFlag{1: absent}}), "ok", nil)
	fork25 := s.make(25, lcBlockOpts{appHash: bytes.Repeat([]byte{0xBB}, 32), flags: map[int]cmtproto.BlockIDFlag{2: absent, 3: absent, 4: absent, 5: absent}})

	scenario := func(name string, trust, target int64, overrides map[string]string, expect string) {
		chain.Scenarios = append(chain.Scenarios, lcScenario{Name: name, Trust: trust, Target: target, Now: now, TrustingPeriodSeconds: int64(lcPeriod / time.Second), Overrides: overrides, Expect: expect})
	}
	add("an unsigned block at 25 with another app hash", 26, 25, fork25, "height_not_above_trusted", nil)
	lcAdversarialCases(t, s, add, scenario)
	scenario("follow the chain from 5 to 40: every first validator is gone, so the client bisects", 5, 40, nil, "ok")
	scenario("from 1 to 13", 1, 13, nil, "ok")
	scenario("the next block", 39, 40, nil, "ok")
	scenario("a height already trusted", 12, 12, nil, "ok")
	scenario("backwards from 30 to 22, by the hash each header keeps of the one before", 30, 22, nil, "ok")
	scenario("the node serves a fork at 40 by validators nobody trusts", 5, 40, map[string]string{"40": "a fork at 40 by validators nobody trusts"}, "next_validators_mismatch")
	scenario("the node serves the block at 40 with a signature changed", 5, 40, map[string]string{"40": "the block at 40 with a signature changed"}, "bad_signature")
	scenario("backwards: the node serves another block at 25", 30, 22, map[string]string{"25": "an unsigned block at 25 with another app hash"}, "header_hash_mismatch")
	return chain
}

// ---- a chain that starts with one validator

const (
	lcSoloChainID = "aether-rc-lightsolo"
	lcSoloLast    = 20
)

// One validator alone, as aether-1 at launch, then a second entering at
// 10% and gaining 10 points every four blocks.
func lcSoloSchedule(h int64) map[int]int64 {
	switch {
	case h <= 8:
		return map[int]int64{1: 100}
	case h <= 12:
		return map[int]int64{1: 90, 2: 10}
	case h <= 16:
		return map[int]int64{1: 80, 2: 20}
	}
	return map[int]int64{1: 70, 2: 30}
}

// buildLCSolo is a chain whose first blocks carry one signature each.
// CometBFT checks such a commit one signature at a time, the signature
// before the power it adds; a commit of two or more goes through its
// batch path, power first. The cases here are the single path's.
func buildLCSolo(t *testing.T) lcChain {
	s := newLCSyn(t)
	s.chainID, s.schedule = lcSoloChainID, lcSoloSchedule
	chain := lcChain{
		ChainID: lcSoloChainID,
		Note: "Built by CometBFT's own types from fixed keys. Validators by number and power: heights 1-8 {1:100}; 9-12 {1:90, 2:10}; 13-16 {1:80, 2:20}; 17-20 {1:70, 2:30}. " +
			"Blocks are 6 s apart. A commit of one entry is checked signature first; of two or more, power first.",
	}
	for h := int64(1); h <= lcSoloLast; h++ {
		lb := s.make(h, lcBlockOpts{})
		s.blocks[h] = lb
		chain.Blocks = append(chain.Blocks, lcEncode(t, lb))
		chain.Hashes = append(chain.Hashes, lcHashesOf(lb, lcSoloChainID, true))
	}
	now := s.base.Add(time.Hour).Unix()
	add := func(name string, trusted, height int64, forged *types.LightBlock, expect string, tweak func(*lcCase)) {
		c := lcCase{Name: name, Trusted: trusted, Height: height, Now: now, TrustingPeriodSeconds: int64(lcPeriod / time.Second), MaxClockDriftSeconds: int64(lcDrift / time.Second), Expect: expect}
		if forged != nil {
			b := lcEncode(t, forged)
			c.Block = &b
		}
		if tweak != nil {
			tweak(&c)
		}
		chain.Cases = append(chain.Cases, c)
	}
	scenario := func(name string, trust, target int64, overrides map[string]string, expect string) {
		chain.Scenarios = append(chain.Scenarios, lcScenario{Name: name, Trust: trust, Target: target, Now: now, TrustingPeriodSeconds: int64(lcPeriod / time.Second), Overrides: overrides, Expect: expect})
	}
	nilFlag, absent := cmtproto.BlockIDFlagNil, cmtproto.BlockIDFlagAbsent
	change := func(h int64, f func(lb *types.LightBlock)) *types.LightBlock {
		lb := lcCopy(t, s.blocks[h])
		f(lb)
		return lb
	}
	sig := func(lb *types.LightBlock) *types.CommitSig { return &lb.Commit.Signatures[0] }

	// What the chain itself holds.
	add("the next block, signed by the one validator", 3, 4, nil, "ok", nil)
	add("skipping within the one-validator set", 2, 8, nil, "ok", nil)
	add("across the boundary where a second validator enters", 8, 9, nil, "ok", nil)
	add("skipping from the one-validator set to the two-validator one", 4, 20, nil, "ok", nil)
	add("the trusted header is older than the trusting period", 3, 4, nil, "trust_expired", func(c *lcCase) {
		c.Now = s.blocks[3].Time.Add(lcPeriod).Unix() + 1
	})

	// The one signature.
	add("the one signature with a bit changed", 3, 4, change(4, func(lb *types.LightBlock) { sig(lb).Signature[7] ^= 0x01 }), "bad_signature", nil)
	add("the one signature a byte too long (read, unlike an unread entry of a larger commit)", 3, 4,
		change(4, func(lb *types.LightBlock) { sig(lb).Signature = append(sig(lb).Signature, 0) }), "bad_signature", nil)
	add("the one signature a byte too short", 3, 4, change(4, func(lb *types.LightBlock) { sig(lb).Signature = sig(lb).Signature[:63] }), "bad_signature", nil)
	add("the one signature missing", 3, 4, change(4, func(lb *types.LightBlock) { sig(lb).Signature = nil }), "invalid_commit", nil)
	add("the one signature's timestamp moved by a nanosecond", 3, 4,
		change(4, func(lb *types.LightBlock) { sig(lb).Timestamp = sig(lb).Timestamp.Add(time.Nanosecond) }), "bad_signature", nil)
	add("the commit's round changed", 3, 4, change(4, func(lb *types.LightBlock) { lb.Commit.Round = 1 }), "bad_signature", nil)
	add("the one validator precommits nil: nothing commits the block", 3, 4,
		s.make(4, lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{1: nilFlag}}), "insufficient_voting_power", nil)
	add("the one validator's nil precommit relabelled as a commit", 3, 4,
		change0(t, s.make(4, lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{1: nilFlag}}), func(lb *types.LightBlock) { sig(lb).BlockIDFlag = types.BlockIDFlagCommit }), "bad_signature", nil)
	add("the one validator absent", 3, 4, s.make(4, lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{1: absent}}), "insufficient_voting_power", nil)
	add("the one signature given twice", 3, 4,
		change(4, func(lb *types.LightBlock) {
			lb.Commit.Signatures = append(lb.Commit.Signatures, lb.Commit.Signatures[0])
		}), "invalid_commit", nil)
	add("the one signature attributed to another address", 3, 4,
		change(4, func(lb *types.LightBlock) { sig(lb).ValidatorAddress = s.key(7).PubKey().Address() }), "invalid_commit", nil)
	add("a block signed for another chain ID", 3, 4, s.make(4, lcBlockOpts{chainID: "aether-rc-elsewhere"}), "chain_id_mismatch", nil)
	add("the app hash changed after signing", 3, 4, change(4, func(lb *types.LightBlock) { lb.Header.AppHash = bytes.Repeat([]byte{0xAA}, 32) }), "header_hash_mismatch", nil)

	// Skipping to a one-entry commit: the signature is read before any
	// power is counted, so a broken one refuses the block outright.
	add("skipping to a block whose one signature is broken", 3, 6, change(6, func(lb *types.LightBlock) { sig(lb).Signature[7] ^= 0x01 }), "bad_signature", nil)
	add("skipping to a block whose round was changed", 3, 6, change(6, func(lb *types.LightBlock) { lb.Commit.Round = 1 }), "bad_signature", nil)
	// Skipping from one validator to a two-entry commit goes the batch way:
	// the trusted validator's entry is gathered, its power is enough, and
	// only then is its broken signature found.
	add("skipping to a two-validator block with the trusted validator's signature broken", 4, 12,
		change(12, func(lb *types.LightBlock) { lb.Commit.Signatures[0].Signature[7] ^= 0x01 }), "bad_signature", nil)
	add("skipping to a two-validator block where the trusted validator precommits nil", 4, 12,
		s.make(12, lcBlockOpts{flags: map[int]cmtproto.BlockIDFlag{1: nilFlag}}), "insufficient_trust", nil)

	// Forks by a lone stranger.
	stranger := map[int]int64{7: 100}
	add("the next block signed by one validator the trusted header doesn't name", 3, 4,
		s.make(4, lcBlockOpts{powers: stranger, next: stranger}), "next_validators_mismatch", nil)
	fork6 := s.make(6, lcBlockOpts{powers: stranger, next: stranger})
	add("a fork at 6 by one validator nobody trusts", 3, 6, fork6, "insufficient_trust", nil)
	add("a fork at 6 by one validator nobody trusts, its signature also broken (never read: it isn't trusted)", 3, 6,
		change0(t, fork6, func(lb *types.LightBlock) { sig(lb).Signature[7] ^= 0x01 }), "insufficient_trust", nil)

	scenario("follow the chain from 1 to 20, through the second validator's entry", 1, 20, nil, "ok")
	scenario("the next block", 3, 4, nil, "ok")
	scenario("backwards from 12 to 2, by the hash each header keeps of the one before", 12, 2, nil, "ok")
	scenario("the node serves a fork at 6 by one validator nobody trusts", 1, 6, map[string]string{"6": "a fork at 6 by one validator nobody trusts"}, "next_validators_mismatch")
	scenario("the node serves the block at 6 with its one signature broken", 1, 6, map[string]string{"6": "skipping to a block whose one signature is broken"}, "bad_signature")
	return chain
}

// change0 copies a block that isn't the chain's own and changes the copy.
func change0(t *testing.T, lb *types.LightBlock, f func(lb *types.LightBlock)) *types.LightBlock {
	c := lcCopy(t, lb)
	f(c)
	return c
}

// ---- recording a devnet

func lcGet(t *testing.T, rpc, method string, params url.Values, out any) {
	resp, err := http.Get(strings.TrimRight(rpc, "/") + "/" + method + "?" + params.Encode())
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	require.NoError(t, json.Unmarshal(body, &env), string(body))
	require.Empty(t, string(env.Error), method)
	require.NoError(t, json.Unmarshal(env.Result, out))
}

func lcCompact(t *testing.T, raw json.RawMessage) json.RawMessage {
	var buf bytes.Buffer
	require.NoError(t, json.Compact(&buf, raw))
	return buf.Bytes()
}

func lcStoreKey(t *testing.T, kind, address, denom string) (store string, key []byte) {
	addr, err := sdk.AccAddressFromBech32(address)
	require.NoError(t, err)
	switch kind {
	case "balance":
		// The key x/bank's own collection writes: Balances, by (address, denom).
		key, err := collections.EncodeKeyWithPrefix(banktypes.BalancesPrefix, collections.PairKeyCodec(sdk.AccAddressKey, collections.StringKey), collections.Join(addr, denom))
		require.NoError(t, err)
		return banktypes.StoreKey, key
	case "account":
		// x/auth's Accounts collection, by address.
		key, err := collections.EncodeKeyWithPrefix(authtypes.AddressStoreKeyPrefix, sdk.AccAddressKey, addr)
		require.NoError(t, err)
		return authtypes.StoreKey, key
	case "rotation":
		return accountauth.StoreKey, append(append([]byte{}, accountauth.KeyRotationPrefix...), addr...)
	}
	t.Fatalf("unknown kind %s", kind)
	return "", nil
}

func recordLCDevnet(t *testing.T, rpc string, from, to int64, accounts []string) (string, []lcBlock, []lcProof) {
	require.Greater(t, to, from+20, "record more than one epoch")
	var status struct {
		NodeInfo struct {
			Network string `json:"network"`
		} `json:"node_info"`
	}
	lcGet(t, rpc, "status", url.Values{}, &status)
	var blocks []lcBlock
	for h := from; h <= to; h++ {
		var commit, vals json.RawMessage
		lcGet(t, rpc, "commit", url.Values{"height": {fmt.Sprint(h)}}, &commit)
		lcGet(t, rpc, "validators", url.Values{"height": {fmt.Sprint(h)}, "per_page": {"100"}}, &vals)
		blocks = append(blocks, lcBlock{Height: h, Commit: lcCompact(t, commit), Validators: lcCompact(t, vals)})
	}
	var proofs []lcProof
	at := to - 1 // proven by the app hash in the header at to
	for i, address := range accounts {
		for _, q := range []struct{ kind, denom string }{{"balance", "uaeth"}, {"balance", lcAbsentDenom}, {"account", ""}, {"rotation", ""}} {
			store, key := lcStoreKey(t, q.kind, address, q.denom)
			var res struct {
				Response json.RawMessage `json:"response"`
			}
			lcGet(t, rpc, "abci_query", url.Values{
				"path": {fmt.Sprintf("%q", "/store/"+store+"/key")}, "data": {"0x" + hex.EncodeToString(key)},
				"height": {fmt.Sprint(at)}, "prove": {"true"},
			}, &res)
			name := fmt.Sprintf("account %d: %s", i+1, q.kind)
			if q.denom != "" {
				name += " of " + q.denom
			}
			proofs = append(proofs, lcProof{Name: name, Recorded: true, Kind: q.kind, Address: address, Denom: q.denom, Height: at, Store: store,
				Key: hex.EncodeToString(key), Response: lcCompact(t, res.Response)})
		}
	}
	return status.NodeInfo.Network, blocks, proofs
}

// ---- state proofs

func lcResponse(t *testing.T, raw json.RawMessage) abci.ResponseQuery {
	var r abci.ResponseQuery
	require.NoError(t, cmtjson.Unmarshal(raw, &r))
	return r
}

// lcResponseJSON writes a response as a node's RPC writes it (the
// pointer's own JSON: proofOps, every field present). Written from the
// value instead, the proof lands under "proof_ops", where no client
// looks, and every forgery is refused for having no proof at all.
func lcResponseJSON(t *testing.T, r abci.ResponseQuery) json.RawMessage {
	bz, err := json.Marshal(&r)
	require.NoError(t, err)
	var keys map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(bz, &keys))
	require.Contains(t, keys, "proofOps")
	return bz
}

// lcCheckProof is the SDK store's own verification of what a node answered.
func lcCheckProof(p lcProof, r abci.ResponseQuery) error {
	key, err := hex.DecodeString(p.Key)
	if err != nil {
		return err
	}
	appHash, err := hex.DecodeString(p.AppHash)
	if err != nil {
		return err
	}
	if r.ProofOps == nil {
		return errors.New("no proof")
	}
	path := merkle.KeyPath{}.AppendKey([]byte(p.Store), merkle.KeyEncodingURL).AppendKey(key, merkle.KeyEncodingHex).String()
	prt := rootmulti.DefaultProofRuntime()
	if len(r.Value) == 0 {
		return prt.VerifyAbsence(r.ProofOps, appHash, path)
	}
	return prt.VerifyValue(r.ProofOps, appHash, path, r.Value)
}

// lcEmptyNeighbour reports whether r is an absence proof one of whose
// neighbours has an empty value.
func lcEmptyNeighbour(t *testing.T, r abci.ResponseQuery) bool {
	if len(r.Value) != 0 || r.ProofOps == nil || len(r.ProofOps.Ops) == 0 {
		return false
	}
	var proof ics23.CommitmentProof
	require.NoError(t, proof.Unmarshal(r.ProofOps.Ops[0].Data))
	ne := proof.GetNonexist()
	if ne == nil {
		return false
	}
	return (ne.Left != nil && len(ne.Left.Value) == 0) || (ne.Right != nil && len(ne.Right.Value) == 0)
}

func lcCodec() codec.Codec {
	registry := codectypes.NewInterfaceRegistry()
	cryptocodec.RegisterInterfaces(registry)
	authtypes.RegisterInterfaces(registry)
	mldsa.RegisterInterfaces(registry)
	return codec.NewProtoCodec(registry)
}

// lcResult decodes a proven value as the chain's own types read it.
func lcResult(t *testing.T, p lcProof, value []byte) *lcProofResult {
	res := &lcProofResult{Exists: len(value) > 0}
	switch p.Kind {
	case "balance":
		res.Amount = "0"
		if res.Exists {
			amount, err := banktypes.BalanceValueCodec.Decode(value)
			require.NoError(t, err)
			res.Amount = amount.String()
		}
	case "account":
		if !res.Exists {
			return res
		}
		var any codectypes.Any
		require.NoError(t, any.Unmarshal(value))
		res.TypeURL = any.TypeUrl
		var acc sdk.AccountI
		require.NoError(t, lcCodec().UnmarshalInterface(value, &acc))
		res.AccountNumber, res.Sequence = fmt.Sprint(acc.GetAccountNumber()), fmt.Sprint(acc.GetSequence())
		if pk := acc.GetPubKey(); pk != nil {
			res.PubKey = hex.EncodeToString(pk.Bytes())
		}
	case "rotation":
		res.Nonce, res.RecoveryNonce = "0", "0"
		if !res.Exists {
			return res
		}
		var st accountauth.RotationState
		require.NoError(t, st.Unmarshal(value))
		res.Nonce, res.RecoveryNonce = fmt.Sprint(st.Nonce), fmt.Sprint(st.RecoveryNonce)
		if st.PendingRotation != nil {
			res.PendingPubKey = hex.EncodeToString(st.PendingRotation.NewPubkey)
			res.PendingHeight = fmt.Sprint(st.PendingRotation.ApplyHeight)
		}
	}
	return res
}

func buildLCProofs(t *testing.T, recorded []lcProof, blocks map[int64]*types.LightBlock) []lcProof {
	var out []lcProof
	find := func(kind, denom string, exists bool) (lcProof, abci.ResponseQuery) {
		for _, p := range out {
			if r := lcResponse(t, p.Response); p.Recorded && p.Kind == kind && p.Denom == denom && (len(r.Value) > 0) == exists {
				return p, r
			}
		}
		t.Fatalf("the recording has no %s %s proof with exists=%v", kind, denom, exists)
		return lcProof{}, abci.ResponseQuery{}
	}
	for _, p := range recorded {
		header, ok := blocks[p.Height+1]
		require.True(t, ok, "the recording has no header at %d for the proofs at %d", p.Height+1, p.Height)
		p.AppHash = strings.ToUpper(hex.EncodeToString(header.AppHash))
		store, key := lcStoreKey(t, p.Kind, p.Address, p.Denom)
		require.Equal(t, store, p.Store)
		require.Equal(t, hex.EncodeToString(key), p.Key)
		r := lcResponse(t, p.Response)
		require.EqualValues(t, 0, r.Code, p.Name)
		require.Equal(t, p.Height, r.Height, p.Name)
		require.Equal(t, key, r.Key, p.Name)
		if err := lcCheckProof(p, r); err != nil {
			// The one absence the store cannot prove: ICS-23 refuses a leaf
			// with an empty value, and x/bank's index of holders by denom
			// (prefix 3, right after the balances) keeps empty values. So
			// a balance that would sort after every balance in the store has
			// an unverifiable right neighbour, for the Go verifier too.
			require.True(t, lcEmptyNeighbour(t, r), "%s: %v", p.Name, err)
			p.Note = "Not provable: the neighbouring key in the store has an empty value, which ICS-23 refuses. The Go verifier refuses this proof too."
			p.Expect = "unprovable_absence"
			out = append(out, p)
			continue
		}
		p.Expect, p.Result = "ok", lcResult(t, p, r.Value)
		out = append(out, p)
	}
	forge := func(name string, base lcProof, change func(p *lcProof, r *abci.ResponseQuery)) {
		p, r := base, lcResponse(t, base.Response)
		p.Name, p.Recorded, p.Result, p.Expect = name, false, nil, "invalid_proof"
		change(&p, &r)
		p.Response = lcResponseJSON(t, r)
		require.Error(t, lcCheckProof(p, r), name)
		out = append(out, p)
	}
	held, _ := find("balance", "uaeth", true)
	none, _ := find("balance", lcAbsentDenom, false)
	account, _ := find("account", "", true)
	var other lcProof
	for _, p := range out {
		if r := lcResponse(t, p.Response); p.Recorded && p.Kind == "balance" && p.Denom == "uaeth" && len(r.Value) > 0 && p.Address != held.Address {
			other = p
		}
	}
	require.NotEmpty(t, other.Address, "the recording needs two accounts holding uaeth")

	forge("a balance checked against the app hash of the block before", held, func(p *lcProof, _ *abci.ResponseQuery) {
		p.AppHash = strings.ToUpper(hex.EncodeToString(blocks[p.Height].AppHash))
	})
	forge("a balance with a digit added", held, func(_ *lcProof, r *abci.ResponseQuery) { r.Value = append(r.Value, '0') })
	forge("a balance with a digit added, in the proof too", held, func(_ *lcProof, r *abci.ResponseQuery) {
		// The value inside the existence proof is changed to match: the hashes above it no longer do.
		r.Value = append(r.Value, '0')
		op := &r.ProofOps.Ops[0]
		i := bytes.Index(op.Data, r.Value[:len(r.Value)-1])
		require.Greater(t, i, 0)
		// Same length, so the proof still parses: the last digit becomes another.
		r.Value = r.Value[:len(r.Value)-1]
		last := &op.Data[i+len(r.Value)-1]
		*last = '0' + (*last-'0'+1)%10
		r.Value[len(r.Value)-1] = *last
	})
	forge("one account's balance proof presented for another account", held, func(p *lcProof, r *abci.ResponseQuery) {
		p.Address, p.Key = other.Address, other.Key
		key, _ := hex.DecodeString(other.Key)
		r.Key = key
	})
	forge("a held balance answered as absent, with its own proof", held, func(_ *lcProof, r *abci.ResponseQuery) { r.Value = nil })
	forge("a held balance answered as absent, with another key's absence proof", held, func(_ *lcProof, r *abci.ResponseQuery) {
		r.Value, r.ProofOps = nil, lcResponse(t, none.Response).ProofOps
	})
	forge("an absent balance answered as held, with another key's proof", none, func(_ *lcProof, r *abci.ResponseQuery) {
		h := lcResponse(t, held.Response)
		r.Value, r.ProofOps = h.Value, h.ProofOps
	})
	forge("a bank proof presented for the account store", held, func(p *lcProof, _ *abci.ResponseQuery) { p.Store = authtypes.StoreKey })
	forge("the store's own root passed off as the app hash", held, func(p *lcProof, r *abci.ResponseQuery) {
		// Only the first step of the proof, checked against the bank store's root.
		root, err := rootmulti.DefaultProofRuntime().DecodeProof(r.ProofOps)
		require.NoError(t, err)
		args, err := root[0].Run([][]byte{r.Value})
		require.NoError(t, err)
		p.AppHash = strings.ToUpper(hex.EncodeToString(args[0]))
		r.ProofOps.Ops = r.ProofOps.Ops[:1]
	})
	forge("a proof with a byte changed in a step", account, func(_ *lcProof, r *abci.ResponseQuery) {
		op := &r.ProofOps.Ops[0]
		op.Data[len(op.Data)-3] ^= 0x01
	})
	forge("an account with its sequence changed", account, func(_ *lcProof, r *abci.ResponseQuery) {
		r.Value = append([]byte{}, r.Value...)
		r.Value[len(r.Value)-1] ^= 0x01
	})
	forge("no proof at all", held, func(_ *lcProof, r *abci.ResponseQuery) { r.ProofOps = nil })
	extra := lcAdversarialProofs(t, out, forge)
	return append(out, extra...)
}

func buildLCDevnet(t *testing.T, chainID string, raw []lcBlock) (lcChain, map[int64]*types.LightBlock) {
	require.NotEmpty(t, raw, "no recording: run RECORD=yes scripts/rc/light-client.sh")
	chain := lcChain{ChainID: chainID, Blocks: raw,
		Note: "Recorded from a three-validator aether-rc devnet with 20-block epochs (scripts/rc/light-client.sh): voting power follows mining work, and a third validator enters and gains power across the boundaries. Every block here was verified by CometBFT's light verifier, each from the one before."}
	blocks := map[int64]*types.LightBlock{}
	sets := map[string]bool{}
	for i, b := range raw {
		lb := b.light(t)
		require.Equal(t, b.Height, lb.Height)
		require.Equal(t, chainID, lb.ChainID)
		blocks[b.Height] = lb
		sets[string(lb.ValidatorSet.Hash())] = true
		chain.Hashes = append(chain.Hashes, lcHashesOf(lb, chainID, i < 2))
	}
	require.GreaterOrEqual(t, len(sets), 3, "the recording must cross boundaries where power changes")
	first, last := raw[0].Height, raw[len(raw)-1].Height
	now := blocks[last].Time.Unix() + 60
	add := func(name string, trusted, height int64, forged *types.LightBlock, expect string) {
		c := lcCase{Name: name, Trusted: trusted, Height: height, Now: now, TrustingPeriodSeconds: int64(lcPeriod / time.Second), MaxClockDriftSeconds: int64(lcDrift / time.Second), Expect: expect}
		if forged != nil {
			b := lcEncode(t, forged)
			c.Block = &b
		}
		if expect == "" { // whatever CometBFT says
			c.Expect = lcClass(lcVerify(blocks[trusted], blocks[height], c))
		}
		chain.Cases = append(chain.Cases, c)
	}
	// The first height whose validators differ from the first block's.
	changed := first
	for h := first; h <= last; h++ {
		if !bytes.Equal(blocks[h].ValidatorSet.Hash(), blocks[first].ValidatorSet.Hash()) {
			changed = h
			break
		}
	}
	add("the next block", first, first+1, nil, "ok")
	add("across the first boundary where power changes", changed-1, changed, nil, "ok")
	add("skipping from the first block to the first changed set", first, changed, nil, "")
	add("skipping from the first block to the last", first, last, nil, "")

	bad := lcCopy(t, blocks[first+1])
	for i := range bad.Commit.Signatures {
		if bad.Commit.Signatures[i].BlockIDFlag == types.BlockIDFlagCommit {
			bad.Commit.Signatures[i].Signature[0] ^= 0x80
			break
		}
	}
	add("a signature with one bit changed", first, first+1, bad, "bad_signature")
	// Drop the largest validators' signatures until a third or more is gone.
	thin := lcCopy(t, blocks[last])
	var dropped int64
	for i, v := range thin.ValidatorSet.Validators {
		if dropped*3 >= thin.ValidatorSet.TotalVotingPower() {
			break
		}
		thin.Commit.Signatures[i] = types.NewCommitSigAbsent()
		dropped += v.VotingPower
	}
	add("the largest validator's signature removed: two thirds or less sign", last-1, last, thin, "insufficient_voting_power")
	tampered := lcCopy(t, blocks[last])
	tampered.Header.AppHash = bytes.Repeat([]byte{0xAA}, 32)
	add("the app hash changed after signing", last-1, last, tampered, "header_hash_mismatch")
	wrongVals := lcCopy(t, blocks[last])
	wrongVals.ValidatorSet = blocks[first].ValidatorSet
	add("the first block's validators handed over with the last block", last-1, last, wrongVals, "validators_hash_mismatch")

	chain.Scenarios = []lcScenario{
		{Name: "follow the devnet from its first recorded block to its last", Trust: first, Target: last, Now: now, TrustingPeriodSeconds: int64(lcPeriod / time.Second), Expect: "ok"},
		{Name: "the node serves a last block whose app hash was changed", Trust: first, Target: last, Now: now, TrustingPeriodSeconds: int64(lcPeriod / time.Second),
			Overrides: map[string]string{fmt.Sprint(last): "the app hash changed after signing"}, Expect: "header_hash_mismatch"},
	}
	return chain, blocks
}

// ---- checking a chain's vectors with CometBFT

func checkLCChain(t *testing.T, chain lcChain) {
	blocks := map[int64]*types.LightBlock{}
	for _, b := range chain.Blocks {
		blocks[b.Height] = b.light(t)
	}
	heights := make([]int64, 0, len(blocks))
	for h := range blocks {
		heights = append(heights, h)
	}
	sort.Slice(heights, func(i, j int) bool { return heights[i] < heights[j] })
	// The chain itself: every block follows from the one before.
	step := lcCase{TrustingPeriodSeconds: int64(lcPeriod / time.Second), MaxClockDriftSeconds: int64(lcDrift / time.Second), Now: blocks[heights[len(heights)-1]].Time.Unix() + 60}
	for i := 1; i < len(heights); i++ {
		require.NoError(t, lcVerify(blocks[heights[i-1]], blocks[heights[i]], step), "%s: %d from %d", chain.ChainID, heights[i], heights[i-1])
		require.Equal(t, blocks[heights[i-1]].Hash().Bytes(), blocks[heights[i]].LastBlockID.Hash.Bytes())
	}
	forged := map[string]*types.LightBlock{}
	names := map[string]bool{}
	for _, c := range chain.Cases {
		require.False(t, names[c.Name], "two cases named %q", c.Name)
		names[c.Name] = true
		untrusted := blocks[c.Height]
		if c.Block != nil {
			untrusted = c.Block.light(t)
			forged[c.Name] = untrusted
		}
		require.NotNil(t, untrusted, c.Name)
		got := lcClass(lcVerify(blocks[c.Trusted], untrusted, c))
		require.Equal(t, lcClassOfExpect(c.Expect), got, "%s: %s", chain.ChainID, c.Name)
	}
	// Whole runs, by CometBFT's own light client over a provider that
	// serves these blocks.
	for _, sc := range chain.Scenarios {
		headers, vals := map[int64]*types.SignedHeader{}, map[int64]*types.ValidatorSet{}
		for h, lb := range blocks {
			headers[h], vals[h] = lb.SignedHeader, lb.ValidatorSet
		}
		for h, name := range sc.Overrides {
			lb, ok := forged[name]
			require.True(t, ok, "scenario %q names no forged case %q", sc.Name, name)
			var height int64
			_, err := fmt.Sscan(h, &height)
			require.NoError(t, err)
			headers[height], vals[height] = lb.SignedHeader, lb.ValidatorSet
		}
		node := mockp.New(chain.ChainID, headers, vals)
		ctx := context.Background()
		client, err := light.NewClient(ctx, chain.ChainID,
			light.TrustOptions{Period: time.Duration(sc.TrustingPeriodSeconds) * time.Second, Height: sc.Trust, Hash: blocks[sc.Trust].Hash()},
			node, []provider.Provider{node}, dbs.New(dbm.NewMemDB(), chain.ChainID), light.SkippingVerification(light.DefaultTrustLevel))
		require.NoError(t, err, sc.Name)
		lb, err := client.VerifyLightBlockAtHeight(ctx, sc.Target, time.Unix(sc.Now, 0))
		if sc.Expect == "ok" {
			require.NoError(t, err, sc.Name)
			require.Equal(t, blocks[sc.Target].Hash(), lb.Hash(), sc.Name)
		} else {
			require.Error(t, err, sc.Name)
		}
	}
}

func buildLightClient(t *testing.T, existing *lcVectors) lcVectors {
	v := lcVectors{
		Note: "Light client vectors (docs/LIGHT-CLIENT.md). Blocks are the results of a node's /commit and /validators; proofs are abci_query responses with prove=true. " +
			"Every 'expect' is what the chain's own Go code answers: CometBFT's light verifier and light client, and the SDK store's ICS-23 proof runtime; every 'valid' under ed25519 is what CometBFT's ed25519 verification answers. " +
			"A proof at height H is checked against the app hash in the header at H+1. Regenerate: go test ./clients/vectors -update-vectors; record the devnet again: RECORD=yes scripts/rc/light-client.sh.",
		Synthetic: buildLCSynthetic(t),
		Solo:      buildLCSolo(t),
	}
	chainID, raw := existing.Devnet.ChainID, existing.Devnet.Blocks
	var recorded []lcProof
	for _, p := range existing.Proofs {
		if p.Recorded {
			recorded = append(recorded, p)
		}
	}
	if *lcRPC != "" {
		chainID, raw, recorded = recordLCDevnet(t, *lcRPC, *lcFrom, *lcTo, strings.Split(*lcAccounts, ","))
	}
	devnet, blocks := buildLCDevnet(t, chainID, raw)
	v.Devnet = devnet
	v.Proofs = buildLCProofs(t, recorded, blocks)
	v.Ed25519 = buildLCSignatures(t)
	return v
}

func TestLightClientVectors(t *testing.T) {
	path := filepath.Join("..", "testdata", "lightclient.json")
	var existing lcVectors
	old, err := os.ReadFile(path)
	if err == nil {
		require.NoError(t, json.Unmarshal(old, &existing))
	}
	if !*update {
		require.NoError(t, err, "run: go test ./clients/vectors -update-vectors (the devnet half needs RECORD=yes scripts/rc/light-client.sh)")
	}
	v := buildLightClient(t, &existing)
	checkLCChain(t, v.Synthetic)
	checkLCChain(t, v.Solo)
	checkLCChain(t, v.Devnet)
	got, err := json.Marshal(v)
	require.NoError(t, err)
	got = append(got, '\n')
	if *update {
		require.NoError(t, os.WriteFile(path, got, 0o644))
		return
	}
	require.True(t, bytes.Equal(old, got), "clients/testdata/lightclient.json is stale: go test ./clients/vectors -update-vectors")
}
