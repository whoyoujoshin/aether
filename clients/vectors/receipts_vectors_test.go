package vectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/log"
	sdkmath "cosmossdk.io/math"
	"cosmossdk.io/store/metrics"
	"cosmossdk.io/store/rootmulti"
	storetypes "cosmossdk.io/store/types"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/crypto/merkle"
	"github.com/cometbft/cometbft/crypto/tmhash"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	cosmosdb "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/notary"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

// clients/testdata/receipts.json: verified receipts (docs/VERIFIED-RECEIPTS.md).
// What the clients in clients/ts and clients/python must accept and refuse
// when they check a transaction, a payment, a notarization, an escrow, a
// job's outcome or a bond against light-client-verified headers, with every
// expected answer taken from the code the chain runs:
//
//   - the chain is built here with CometBFT's own types: each block's data
//     hash is types.Txs.Hash, each last-results hash types.ABCIResults.Hash,
//     each proof types.Txs.Proof, and what a node's RPC would answer is
//     CometBFT's own JSON of ResultTx, ResultBlockResults, ResultCommit and
//     ResultValidators;
//   - the escrows are made, settled and expired by x/escrow's own keeper and
//     message server on an SDK root store, whose commit hashes are the app
//     hashes and whose proofs are the store's own;
//   - every "expect" is what rcNode says below: CometBFT's TxProof.Validate
//     and ABCIResults.Hash for a transaction and its result, the SDK's
//     decoders for what a transaction says, the store's proof runtime for
//     state, package notary for a notary receipt and package jobs for a bond.
//
// go test ./clients/vectors -update-vectors rebuilds the file.

const (
	rcChainID = "aether-rc-receipts"
	rcLast    = 18
	rcPeriod  = 24 * time.Hour
)

// What a node serves: the answers to /tx?prove=true (by upper-case hash),
// /block_results (by height), /commit and /validators (by height) and
// abci_query with prove=true (by "<store>/<KEY HEX>/<height>").
type rcServe struct {
	Txs          map[string]json.RawMessage `json:"txs,omitempty"`
	BlockResults map[string]json.RawMessage `json:"blockResults,omitempty"`
	Blocks       map[string]lcBlock         `json:"blocks,omitempty"`
	Proofs       map[string]json.RawMessage `json:"proofs,omitempty"`
}

// A transaction and its result, proven.
type rcTxResult struct {
	Hash      string   `json:"hash"`
	Height    int64    `json:"height"`
	Index     int64    `json:"index"`
	Time      int64    `json:"time"`
	Code      uint32   `json:"code"`
	Data      string   `json:"data"` // hex
	GasWanted string   `json:"gasWanted"`
	GasUsed   string   `json:"gasUsed"`
	Memo      string   `json:"memo"`
	Messages  []string `json:"messages"` // type URLs
}

type rcInclusionCase struct {
	Name   string      `json:"name"`
	Hash   string      `json:"hash"`
	Serve  *rcServe    `json:"serve,omitempty"` // replaces what the node serves
	Expect string      `json:"expect"`
	Result *rcTxResult `json:"result,omitempty"`
}

type rcPaymentWant struct {
	To     string `json:"to"`
	Amount string `json:"amount"`
	Denom  string `json:"denom"`
	Memo   string `json:"memo,omitempty"`
	From   string `json:"from,omitempty"`
}

type rcPayment struct {
	TxHash string `json:"txHash"`
	Height int64  `json:"height"`
	Time   int64  `json:"time"`
	From   string `json:"from"`
	To     string `json:"to"`
	Amount string `json:"amount"`
	Denom  string `json:"denom"`
	Memo   string `json:"memo"`
}

type rcPaymentCase struct {
	Name   string        `json:"name"`
	Hash   string        `json:"hash"`
	Want   rcPaymentWant `json:"want"`
	Serve  *rcServe      `json:"serve,omitempty"`
	Expect string        `json:"expect"`
	Result *rcPayment    `json:"result,omitempty"`
}

type rcNotarization struct {
	Valid         bool   `json:"valid"`
	Proof         bool   `json:"proof"`
	Anchored      bool   `json:"anchored"`
	TrustedNotary bool   `json:"trustedNotary"`
	DataMatches   bool   `json:"dataMatches"`
	Height        int64  `json:"height"`
	Time          int64  `json:"time"`
	Notary        string `json:"notary"`
}

type rcNotarizationCase struct {
	Name    string          `json:"name"`
	Receipt json.RawMessage `json:"receipt"`
	Hash    string          `json:"hash,omitempty"` // the data's hash the caller holds
	Trusted []string        `json:"trusted"`
	Serve   *rcServe        `json:"serve,omitempty"`
	Expect  string          `json:"expect"`
	Result  *rcNotarization `json:"result,omitempty"`
}

type rcCoin struct {
	Denom  string `json:"denom"`
	Amount string `json:"amount"`
}

type rcEscrow struct {
	ID            string   `json:"id"`
	Payer         string   `json:"payer"`
	Payee         string   `json:"payee"`
	Arbiter       string   `json:"arbiter"`
	Amount        []rcCoin `json:"amount"`
	ExpiresAt     int64    `json:"expiresAt"`
	OnExpiry      string   `json:"onExpiry"` // release | refund
	Terms         string   `json:"terms"`
	CreatedHeight int64    `json:"createdHeight"`
}

type rcEscrowState struct {
	// Existed: the chain has given this id out. Open: it holds money now.
	Existed bool      `json:"existed"`
	Open    bool      `json:"open"`
	Escrow  *rcEscrow `json:"escrow,omitempty"`
	// The height whose state this is: one below the newest header.
	Height int64 `json:"height"`
}

type rcEscrowCase struct {
	Name   string         `json:"name"`
	ID     string         `json:"id"`
	Serve  *rcServe       `json:"serve,omitempty"`
	Expect string         `json:"expect"`
	Result *rcEscrowState `json:"result,omitempty"`
}

type rcCreatedCase struct {
	Name   string     `json:"name"`
	Hash   string     `json:"hash"`
	Serve  *rcServe   `json:"serve,omitempty"`
	Expect string     `json:"expect"`
	Result []rcEscrow `json:"result,omitempty"`
}

type rcSettlement struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"` // released | refunded
	By      string `json:"by"`
	TxHash  string `json:"txHash"`
	Height  int64  `json:"height"`
	Time    int64  `json:"time"`
}

type rcSettlementCase struct {
	Name   string        `json:"name"`
	Hash   string        `json:"hash"`
	ID     string        `json:"id"`
	Serve  *rcServe      `json:"serve,omitempty"`
	Expect string        `json:"expect"`
	Result *rcSettlement `json:"result,omitempty"`
}

type rcJobOutcome struct {
	JobID    string `json:"jobId"`
	EscrowID string `json:"escrowId"`
	Buyer    string `json:"buyer"`
	Seller   string `json:"seller"`
	Arbiter  string `json:"arbiter"`
	// Poster and SpecHash come from the job's post, when it was given.
	Poster   string   `json:"poster,omitempty"`
	SpecHash string   `json:"specHash,omitempty"`
	Amount   []rcCoin `json:"amount"`
	OnExpiry string   `json:"onExpiry"`
	// released-by-buyer | released-by-arbiter | refunded-by-seller |
	// refunded-by-arbiter | open | gone
	Outcome       string `json:"outcome"`
	HiredHeight   int64  `json:"hiredHeight"`
	HiredTime     int64  `json:"hiredTime"`
	SettledHeight int64  `json:"settledHeight,omitempty"`
	SettledTime   int64  `json:"settledTime,omitempty"`
	SettledBy     string `json:"settledBy,omitempty"`
}

type rcJobCase struct {
	Name     string        `json:"name"`
	HireTx   string        `json:"hireTx"`
	JobID    string        `json:"jobId,omitempty"`
	PostTx   string        `json:"postTx,omitempty"`
	SettleTx string        `json:"settleTx,omitempty"`
	Serve    *rcServe      `json:"serve,omitempty"`
	Expect   string        `json:"expect"`
	Result   *rcJobOutcome `json:"result,omitempty"`
}

type rcBond struct {
	EscrowID      string   `json:"escrowId"`
	Seller        string   `json:"seller"`
	Uaeth         string   `json:"uaeth"`
	UnlocksAt     int64    `json:"unlocksAt"`
	Arbiters      []string `json:"arbiters"`
	CreatedHeight int64    `json:"createdHeight"`
	Height        int64    `json:"height"`
}

type rcBondCase struct {
	Name   string   `json:"name"`
	ID     string   `json:"id"`
	Seller string   `json:"seller,omitempty"`
	Serve  *rcServe `json:"serve,omitempty"`
	Expect string   `json:"expect"`
	Result *rcBond  `json:"result,omitempty"`
}

// One answer of Tendermint's Merkle tree (RFC 6962 shape) and of the
// deterministic result encoding, for the clients' own unit checks.
type rcMerkle struct {
	Leaves []string `json:"leaves"` // hex
	Root   string   `json:"root"`
}

type rcResultEncoding struct {
	Result  json.RawMessage `json:"result"`  // as /block_results writes it
	Encoded string          `json:"encoded"` // what is hashed, hex
}

type rcVectors struct {
	Note                  string               `json:"note"`
	ChainID               string               `json:"chainId"`
	Board                 string               `json:"board"`
	Now                   int64                `json:"now"`
	TrustingPeriodSeconds int64                `json:"trustingPeriodSeconds"`
	Trust                 int64                `json:"trust"`
	TrustHash             string               `json:"trustHash"`
	Latest                int64                `json:"latest"`
	Blocks                []lcBlock            `json:"blocks"`
	Node                  rcServe              `json:"node"`
	Merkle                []rcMerkle           `json:"merkle"`
	Results               []rcResultEncoding   `json:"results"`
	Inclusion             []rcInclusionCase    `json:"inclusion"`
	Payments              []rcPaymentCase      `json:"payments"`
	Notarizations         []rcNotarizationCase `json:"notarizations"`
	Escrows               []rcEscrowCase       `json:"escrows"`
	Created               []rcCreatedCase      `json:"created"`
	Settlements           []rcSettlementCase   `json:"settlements"`
	Jobs                  []rcJobCase          `json:"jobs"`
	Bonds                 []rcBondCase         `json:"bonds"`
}

// ---- the chain

type rcNoBank struct{}

func (rcNoBank) SendCoinsFromAccountToModule(context.Context, sdk.AccAddress, string, sdk.Coins) error {
	return nil
}
func (rcNoBank) SendCoinsFromModuleToAccount(context.Context, string, sdk.AccAddress, sdk.Coins) error {
	return nil
}

// One transaction of the chain: its messages, and for a bank send whether
// it fails (the escrow messages succeed or fail as x/escrow says).
type rcTxSpec struct {
	name string
	memo string
	msgs []sdk.Msg
	fail *errorsmod.Error
}

type rcBuilt struct {
	t      *testing.T
	syn    *lcSyn
	ms     *rootmulti.Store
	key    *storetypes.KVStoreKey
	keeper escrow.Keeper
	srv    escrow.MsgServer
	// By name: each transaction's hash (upper-case hex) and height.
	hash    map[string]string
	height  map[string]int64
	txs     map[int64]types.Txs
	res     map[int64][]*abci.ExecTxResult
	blocks  map[int64]*types.LightBlock
	commits map[int64][]byte
	v       *rcVectors
}

func rcAddr(name string) string {
	sum := sha256.Sum256([]byte("aether verified receipts vector account " + name))
	return sdk.AccAddress(sum[:]).String()
}

func rcCoins(uaeth int64) sdk.Coins { return sdk.NewCoins(sdk.NewInt64Coin("uaeth", uaeth)) }

func rcSend(from, to string, uaeth int64) sdk.Msg {
	return &banktypes.MsgSend{FromAddress: from, ToAddress: to, Amount: rcCoins(uaeth)}
}

func rcTxBytes(t *testing.T, s rcTxSpec) types.Tx {
	body := &txtypes.TxBody{Memo: s.memo}
	for _, m := range s.msgs {
		a, err := codectypes.NewAnyWithValue(m)
		require.NoError(t, err)
		body.Messages = append(body.Messages, a)
	}
	bodyBz, err := proto.Marshal(body)
	require.NoError(t, err)
	authBz, err := proto.Marshal(&txtypes.AuthInfo{Fee: &txtypes.Fee{Amount: rcCoins(40), GasLimit: 400000}})
	require.NoError(t, err)
	// The signature isn't checked by a light client: the chain checked it
	// before the transaction got into a block.
	sig := sha256.Sum256(append([]byte(s.name), bodyBz...))
	raw, err := proto.Marshal(&txtypes.TxRaw{BodyBytes: bodyBz, AuthInfoBytes: authBz, Signatures: [][]byte{sig[:]}})
	require.NoError(t, err)
	return raw
}

// run executes one transaction as the chain would: every message through
// its handler, all or nothing.
func (b *rcBuilt) run(ctx sdk.Context, s rcTxSpec) *abci.ExecTxResult {
	gas := int64(60000 + 7000*len(s.msgs) + 13*len(s.memo))
	failed := func(err error) *abci.ExecTxResult {
		space, code, text := errorsmod.ABCIInfo(err, false)
		return &abci.ExecTxResult{Code: code, Codespace: space, Log: text, GasWanted: 400000, GasUsed: gas / 2,
			Events: []abci.Event{{Type: "tx", Attributes: []abci.EventAttribute{{Key: "fee", Value: "40uaeth", Index: true}}}}}
	}
	if s.fail != nil {
		return failed(s.fail)
	}
	cache, write := ctx.CacheContext()
	cache = cache.WithEventManager(sdk.NewEventManager())
	data := &sdk.TxMsgData{}
	for _, m := range s.msgs {
		var resp proto.Message
		var err error
		switch m := m.(type) {
		case *banktypes.MsgSend:
			resp = &banktypes.MsgSendResponse{}
			cache.EventManager().EmitEvent(sdk.NewEvent("transfer", sdk.NewAttribute("recipient", m.ToAddress), sdk.NewAttribute("sender", m.FromAddress), sdk.NewAttribute("amount", m.Amount.String())))
		case *escrow.MsgCreateEscrow:
			resp, err = b.srv.CreateEscrow(cache, m)
		case *escrow.MsgReleaseEscrow:
			resp, err = b.srv.ReleaseEscrow(cache, m)
		case *escrow.MsgRefundEscrow:
			resp, err = b.srv.RefundEscrow(cache, m)
		default:
			b.t.Fatalf("no handler for %T", m)
		}
		if err != nil {
			return failed(err)
		}
		a, err := codectypes.NewAnyWithValue(resp)
		require.NoError(b.t, err)
		data.MsgResponses = append(data.MsgResponses, a)
	}
	write()
	bz, err := proto.Marshal(data)
	require.NoError(b.t, err)
	events := []abci.Event{{Type: "tx", Attributes: []abci.EventAttribute{{Key: "fee", Value: "40uaeth", Index: true}}}}
	for _, e := range cache.EventManager().ABCIEvents() {
		events = append(events, e)
	}
	return &abci.ExecTxResult{Code: 0, Data: bz, GasWanted: 400000, GasUsed: gas, Events: events}
}

func (b *rcBuilt) time(h int64) time.Time { return b.syn.base.Add(time.Duration(h) * 6 * time.Second) }

// block executes height h's transactions and its end block, commits the
// store and signs the header.
func (b *rcBuilt) block(h int64, specs []rcTxSpec) {
	ctx := sdk.NewContext(b.ms, cmtproto.Header{ChainID: rcChainID, Height: h, Time: b.time(h)}, false, log.NewNopLogger())
	txs := types.Txs{}
	var results []*abci.ExecTxResult
	for _, s := range specs {
		tx := rcTxBytes(b.t, s)
		txs = append(txs, tx)
		results = append(results, b.run(ctx, s))
		_, dup := b.hash[s.name]
		require.False(b.t, dup, s.name)
		b.hash[s.name] = strings.ToUpper(hex.EncodeToString(tx.Hash()))
		b.height[s.name] = h
	}
	end := ctx.WithEventManager(sdk.NewEventManager())
	b.keeper.ProcessExpired(end)
	b.ms.Commit()
	b.commitHash(h)
	b.txs[h], b.res[h] = txs, results

	o := lcBlockOpts{dataHash: txs.Hash()}
	if h > 1 {
		o.results = types.NewResults(b.res[h-1]).Hash()
		// The app hash in a header is the state after the block before
		// it: the commit made at h-1.
		o.appHash = b.commitHash(h - 1)
	}
	b.blocks[h] = b.syn.make(h, o)
	b.syn.blocks[h] = b.blocks[h]

	br, err := cmtjson.Marshal(ctypes.ResultBlockResults{Height: h, TxsResults: results, FinalizeBlockEvents: end.EventManager().ABCIEvents(), AppHash: b.commitHash(h)})
	require.NoError(b.t, err)
	b.v.Node.BlockResults[fmt.Sprint(h)] = br
	for i, tx := range txs {
		rt, err := cmtjson.Marshal(ctypes.ResultTx{Hash: tx.Hash(), Height: h, Index: uint32(i), TxResult: *results[i], Tx: tx, Proof: txs.Proof(i)})
		require.NoError(b.t, err)
		b.v.Node.Txs[strings.ToUpper(hex.EncodeToString(tx.Hash()))] = rt
	}
}

func (b *rcBuilt) commitHash(h int64) []byte {
	if h == b.ms.LastCommitID().Version {
		b.commits[h] = append([]byte{}, b.ms.LastCommitID().Hash...)
	}
	require.NotNil(b.t, b.commits[h], "commit %d", h)
	return b.commits[h]
}

func rcProofKey(store string, key []byte, h int64) string {
	return fmt.Sprintf("%s/%X/%d", store, key, h)
}

// prove asks the store for key at height h, as abci_query with prove=true.
func (b *rcBuilt) prove(key []byte, h int64) abci.ResponseQuery {
	r, err := b.ms.Query(&storetypes.RequestQuery{Path: "/" + escrow.StoreKey + "/key", Data: key, Height: h, Prove: true})
	require.NoError(b.t, err)
	return abci.ResponseQuery{Code: r.Code, Log: r.Log, Info: r.Info, Index: r.Index, Key: r.Key, Value: r.Value, ProofOps: r.ProofOps, Height: r.Height, Codespace: r.Codespace}
}

func rcEscrowKey(id uint64) []byte {
	return append(append([]byte{}, escrow.KeyEscrowPrefix...), binary.BigEndian.AppendUint64(nil, id)...)
}

// ---- what a node says, and the chain's own code judging it

type rcNode struct {
	t    *testing.T
	v    *rcVectors
	over *rcServe
	base map[int64]*types.LightBlock
	// The heights this run has verified, as a client would hold them.
	verifiedBefore map[int64]bool
}

func (n *rcNode) markVerified(h int64) { n.verifiedBefore[h] = true }

func (n *rcNode) txJSON(hash string) (json.RawMessage, bool) {
	if n.over != nil {
		if r, ok := n.over.Txs[hash]; ok {
			return r, len(r) > 0 && string(r) != "null"
		}
	}
	r, ok := n.v.Node.Txs[hash]
	return r, ok
}

func (n *rcNode) resultsJSON(h int64) (json.RawMessage, bool) {
	if n.over != nil {
		if r, ok := n.over.BlockResults[fmt.Sprint(h)]; ok {
			return r, true
		}
	}
	r, ok := n.v.Node.BlockResults[fmt.Sprint(h)]
	return r, ok
}

// header is the header at h once a client that trusts the first block has
// verified it, or "refused" where CometBFT's light verifier refuses what
// the node serves there.
func (n *rcNode) header(h int64) (*types.Header, string) {
	if n.over != nil {
		if forged, ok := n.over.Blocks[fmt.Sprint(h)]; ok {
			lb, err := forged.lightErr()
			if err != nil {
				return nil, "refused"
			}
			// The client verifies h from the nearest block below it that
			// it holds: the trusted one, or h-1 when it has just verified it.
			from := n.base[n.v.Trust]
			if prev, ok := n.base[h-1]; ok && h-1 > n.v.Trust {
				if _, forgedToo := n.over.Blocks[fmt.Sprint(h-1)]; !forgedToo && n.verifiedBefore[h-1] {
					from = prev
				}
			}
			c := lcCase{Now: n.v.Now, TrustingPeriodSeconds: n.v.TrustingPeriodSeconds, MaxClockDriftSeconds: int64(lcDrift / time.Second)}
			if lcClass(lcVerify(from, lb, c)) != "ok" {
				return nil, "refused"
			}
			n.markVerified(h)
			return lb.Header, "ok"
		}
	}
	lb, ok := n.base[h]
	require.True(n.t, ok, "no block %d", h)
	n.markVerified(h)
	return lb.Header, "ok"
}

func (n *rcNode) proof(store string, key []byte, h int64) (abci.ResponseQuery, bool) {
	k := rcProofKey(store, key, h)
	raw, ok := n.v.Node.Proofs[k]
	if n.over != nil {
		if r, has := n.over.Proofs[k]; has {
			raw, ok = r, true
		}
	}
	if !ok {
		return abci.ResponseQuery{}, false
	}
	return lcResponse(n.t, raw), true
}

// state is the value under key in the escrow store one block below the
// newest header, proven against that header's app hash by the SDK store's
// proof runtime.
func (n *rcNode) state(key []byte) ([]byte, string) {
	tip, code := n.header(n.v.Latest)
	if code != "ok" {
		return nil, code
	}
	at := n.v.Latest - 1
	r, ok := n.proof(escrow.StoreKey, key, at)
	require.True(n.t, ok, "no proof for %X at %d", key, at)
	if r.Height != at {
		return nil, "wrong_height"
	}
	p := lcProof{Store: escrow.StoreKey, Key: hex.EncodeToString(key), AppHash: hex.EncodeToString(tip.AppHash)}
	if err := lcCheckProof(p, r); err != nil {
		if lcEmptyNeighbour(n.t, r) {
			return nil, "unprovable_absence"
		}
		return nil, "invalid_proof"
	}
	return r.Value, "ok"
}

// A transaction once the chain's code has checked it is in a block and
// what its result was.
type rcTx struct {
	rcTxResult
	msgs      []sdk.Msg
	responses []*codectypes.Any
}

func rcDecodeMsgs(body *txtypes.TxBody) ([]sdk.Msg, []string, error) {
	var msgs []sdk.Msg
	var urls []string
	for _, a := range body.Messages {
		urls = append(urls, a.TypeUrl)
		var m sdk.Msg
		switch a.TypeUrl {
		case "/cosmos.bank.v1beta1.MsgSend":
			m = &banktypes.MsgSend{}
		case "/aether.escrow.v1.MsgCreateEscrow":
			m = &escrow.MsgCreateEscrow{}
		case "/aether.escrow.v1.MsgReleaseEscrow":
			m = &escrow.MsgReleaseEscrow{}
		case "/aether.escrow.v1.MsgRefundEscrow":
			m = &escrow.MsgRefundEscrow{}
		default:
			msgs = append(msgs, nil)
			continue
		}
		if err := proto.Unmarshal(a.Value, m); err != nil {
			return nil, nil, err
		}
		msgs = append(msgs, m)
	}
	return msgs, urls, nil
}

// tx checks the node's answer for hash the way docs/VERIFIED-RECEIPTS.md
// says, each step by CometBFT's own code.
func (n *rcNode) tx(hash string) (*rcTx, string) {
	raw, ok := n.txJSON(hash)
	if !ok {
		return nil, "tx_not_found"
	}
	var rt ctypes.ResultTx
	if err := cmtjson.Unmarshal(raw, &rt); err != nil {
		return nil, "malformed"
	}
	tx := rt.Proof.Data
	if !strings.EqualFold(hex.EncodeToString(tmhash.Sum(tx)), hash) {
		return nil, "tx_hash_mismatch"
	}
	h := rt.Height
	if h < 1 {
		return nil, "malformed"
	}
	if h+1 > n.v.Latest {
		return nil, "result_not_final"
	}
	header, code := n.header(h)
	if code != "ok" {
		return nil, code
	}
	next, code := n.header(h + 1)
	if code != "ok" {
		return nil, code
	}
	if !bytes.Equal(rt.Proof.RootHash, header.DataHash) {
		return nil, "data_hash_mismatch"
	}
	if err := rt.Proof.Validate(header.DataHash); err != nil {
		return nil, "invalid_tx_proof"
	}
	rawResults, ok := n.resultsJSON(h)
	require.True(n.t, ok, "no block results at %d", h)
	var br ctypes.ResultBlockResults
	if err := cmtjson.Unmarshal(rawResults, &br); err != nil {
		return nil, "malformed"
	}
	if br.Height != h {
		return nil, "wrong_height"
	}
	if int64(len(br.TxsResults)) != rt.Proof.Proof.Total {
		return nil, "results_count_mismatch"
	}
	if !bytes.Equal(types.NewResults(br.TxsResults).Hash(), next.LastResultsHash) {
		return nil, "results_hash_mismatch"
	}
	res := br.TxsResults[rt.Proof.Proof.Index]

	var txRaw txtypes.TxRaw
	if err := proto.Unmarshal(tx, &txRaw); err != nil {
		return nil, "malformed"
	}
	var body txtypes.TxBody
	if err := proto.Unmarshal(txRaw.BodyBytes, &body); err != nil {
		return nil, "malformed"
	}
	msgs, urls, err := rcDecodeMsgs(&body)
	if err != nil {
		return nil, "malformed"
	}
	out := &rcTx{rcTxResult: rcTxResult{
		Hash: strings.ToUpper(hash), Height: h, Index: rt.Proof.Proof.Index, Time: header.Time.Unix(),
		Code: res.Code, Data: hex.EncodeToString(res.Data), GasWanted: fmt.Sprint(res.GasWanted), GasUsed: fmt.Sprint(res.GasUsed),
		Memo: body.Memo, Messages: urls,
	}, msgs: msgs}
	if res.Code == 0 && len(res.Data) > 0 {
		var data sdk.TxMsgData
		if err := proto.Unmarshal(res.Data, &data); err != nil {
			return nil, "malformed"
		}
		out.responses = data.MsgResponses
	}
	return out, "ok"
}

func (n *rcNode) payment(hash string, want rcPaymentWant) (*rcPayment, string) {
	tx, code := n.tx(hash)
	if code != "ok" {
		return nil, code
	}
	if tx.Code != 0 {
		return nil, "tx_failed"
	}
	wantAmount, ok := sdkmath.NewIntFromString(want.Amount)
	require.True(n.t, ok)
	total := sdkmath.ZeroInt()
	from, found := "", false
	for _, m := range tx.msgs {
		s, ok := m.(*banktypes.MsgSend)
		if !ok || s.ToAddress != want.To || (want.From != "" && s.FromAddress != want.From) {
			continue
		}
		if !found {
			from, found = s.FromAddress, true
		}
		total = total.Add(s.Amount.AmountOf(want.Denom))
	}
	switch {
	case !found:
		return nil, "no_payment"
	case want.Memo != "" && tx.Memo != want.Memo:
		return nil, "memo_mismatch"
	case total.LT(wantAmount):
		return nil, "underpaid"
	}
	return &rcPayment{TxHash: tx.Hash, Height: tx.Height, Time: tx.Time, From: from, To: want.To, Amount: total.String(), Denom: want.Denom, Memo: tx.Memo}, "ok"
}

// notarization checks a notary receipt: the path with package notary, the
// anchoring transaction as proven above and then notary.CheckAnchor.
func (n *rcNode) notarization(c rcNotarizationCase) (*rcNotarization, string) {
	var r notary.Receipt
	if err := json.Unmarshal(c.Receipt, &r); err != nil {
		return nil, "malformed"
	}
	out := &rcNotarization{Notary: r.Notary, DataMatches: c.Hash == "" || strings.EqualFold(c.Hash, r.Hash)}
	for _, t := range c.Trusted {
		if t == r.Notary && r.Notary != "" {
			out.TrustedNotary = true
		}
	}
	out.Proof = r.CheckProof() == nil
	if r.ChainID == n.v.ChainID && r.TxHash != "" {
		tx, code := n.tx(strings.ToUpper(r.TxHash))
		switch code {
		case "ok":
			a := notary.Anchor{Height: tx.Height, Code: tx.Code, Memo: tx.Memo}
			for _, m := range tx.msgs {
				if s, ok := m.(*banktypes.MsgSend); ok {
					a.Sends = append(a.Sends, notary.Send{From: s.FromAddress, To: s.ToAddress})
				}
			}
			if r.CheckAnchor(a) == nil {
				out.Anchored, out.Height, out.Time = true, tx.Height, tx.Time
			}
		case "tx_not_found":
		default:
			return nil, code
		}
	}
	out.Valid = out.Proof && out.Anchored && out.TrustedNotary && out.DataMatches
	return out, "ok"
}

func rcCoinsOf(c sdk.Coins) []rcCoin {
	out := []rcCoin{}
	for _, x := range c {
		out = append(out, rcCoin{Denom: x.Denom, Amount: x.Amount.String()})
	}
	return out
}

func rcOnExpiry(o escrow.OnExpiry) string {
	switch o {
	case escrow.ON_EXPIRY_RELEASE:
		return "release"
	case escrow.ON_EXPIRY_REFUND:
		return "refund"
	}
	return strings.ToLower(o.String())
}

func rcEscrowOf(e escrow.Escrow) *rcEscrow {
	return &rcEscrow{ID: fmt.Sprint(e.Id), Payer: e.Payer, Payee: e.Payee, Arbiter: e.Arbiter, Amount: rcCoinsOf(e.Amount),
		ExpiresAt: e.ExpiresAt, OnExpiry: rcOnExpiry(e.OnExpiry), Terms: e.Terms, CreatedHeight: e.CreatedHeight}
}

// escrowState reads x/escrow's own state: the id the next escrow gets,
// then the escrow.
func (n *rcNode) escrowState(id uint64) (*rcEscrowState, string) {
	out := &rcEscrowState{Height: n.v.Latest - 1}
	bz, code := n.state(escrow.KeyNextID)
	if code != "ok" {
		return nil, code
	}
	next := uint64(1)
	if len(bz) > 0 {
		if len(bz) != 8 {
			return nil, "malformed"
		}
		next = binary.BigEndian.Uint64(bz)
	}
	if id == 0 || id >= next {
		return out, "ok"
	}
	out.Existed = true
	bz, code = n.state(rcEscrowKey(id))
	if code != "ok" {
		return nil, code
	}
	if len(bz) == 0 {
		return out, "ok"
	}
	var e escrow.Escrow
	if err := proto.Unmarshal(bz, &e); err != nil {
		return nil, "malformed"
	}
	if e.Id != id {
		return nil, "malformed"
	}
	out.Open, out.Escrow = true, rcEscrowOf(e)
	return out, "ok"
}

// created is the escrows a transaction made, each with the id the chain
// gave it (in the transaction's result).
func (n *rcNode) created(hash string) ([]rcEscrow, *rcTx, string) {
	tx, code := n.tx(hash)
	if code != "ok" {
		return nil, nil, code
	}
	if tx.Code != 0 {
		return nil, nil, "tx_failed"
	}
	var out []rcEscrow
	for i, m := range tx.msgs {
		c, ok := m.(*escrow.MsgCreateEscrow)
		if !ok {
			continue
		}
		if i >= len(tx.responses) || tx.responses[i].TypeUrl != "/aether.escrow.v1.MsgCreateEscrowResponse" {
			return nil, nil, "malformed"
		}
		var resp escrow.MsgCreateEscrowResponse
		if err := proto.Unmarshal(tx.responses[i].Value, &resp); err != nil {
			return nil, nil, "malformed"
		}
		out = append(out, *rcEscrowOf(escrow.Escrow{Id: resp.Id, Payer: c.Payer, Payee: c.Payee, Arbiter: c.Arbiter, Amount: c.Amount,
			ExpiresAt: c.ExpiresAt, OnExpiry: c.OnExpiry, Terms: c.Terms, CreatedHeight: tx.Height}))
	}
	if len(out) == 0 {
		return nil, nil, "no_escrow_created"
	}
	return out, tx, "ok"
}

func (n *rcNode) settlement(hash string, id uint64) (*rcSettlement, *rcTx, string) {
	tx, code := n.tx(hash)
	if code != "ok" {
		return nil, nil, code
	}
	if tx.Code != 0 {
		return nil, nil, "tx_failed"
	}
	for _, m := range tx.msgs {
		switch m := m.(type) {
		case *escrow.MsgReleaseEscrow:
			if m.Id == id {
				return &rcSettlement{ID: fmt.Sprint(id), Outcome: "released", By: m.Sender, TxHash: tx.Hash, Height: tx.Height, Time: tx.Time}, tx, "ok"
			}
		case *escrow.MsgRefundEscrow:
			if m.Id == id {
				return &rcSettlement{ID: fmt.Sprint(id), Outcome: "refunded", By: m.Sender, TxHash: tx.Hash, Height: tx.Height, Time: tx.Time}, tx, "ok"
			}
		}
	}
	return nil, nil, "no_settlement"
}

func (n *rcNode) job(c rcJobCase) (*rcJobOutcome, string) {
	created, hireTx, code := n.created(c.HireTx)
	if code != "ok" {
		return nil, code
	}
	var hire *rcEscrow
	for i := range created {
		id, ok := strings.CutPrefix(created[i].Terms, jobs.TermsPrefix)
		if ok && jobs.ValidID(id) && (c.JobID == "" || c.JobID == id) {
			hire = &created[i]
			break
		}
	}
	if hire == nil {
		return nil, "no_hire"
	}
	out := &rcJobOutcome{JobID: strings.TrimPrefix(hire.Terms, jobs.TermsPrefix), EscrowID: hire.ID, Buyer: hire.Payer, Seller: hire.Payee, Arbiter: hire.Arbiter,
		Amount: hire.Amount, OnExpiry: hire.OnExpiry, HiredHeight: hireTx.Height, HiredTime: hireTx.Time}
	if c.PostTx != "" {
		post, code := n.tx(c.PostTx)
		if code != "ok" {
			return nil, code
		}
		if post.Code != 0 {
			return nil, "tx_failed"
		}
		if jobs.IDOf(post.Hash) != out.JobID {
			return nil, "not_the_job"
		}
		specHash, ok := strings.CutPrefix(post.Memo, jobs.PostPrefix)
		poster := ""
		for _, m := range post.msgs {
			if s, isSend := m.(*banktypes.MsgSend); isSend && s.ToAddress == jobs.Address() && s.Amount.AmountOf("uaeth").GTE(sdkmath.NewInt(jobs.ActionAmount)) && poster == "" {
				poster = s.FromAddress
			}
		}
		if !ok || !jobs.ValidHash(specHash) || poster == "" {
			return nil, "not_a_post"
		}
		if poster != out.Buyer {
			return nil, "not_the_poster"
		}
		if post.Height > hireTx.Height || (post.Height == hireTx.Height && post.Index >= hireTx.Index) {
			return nil, "not_a_post"
		}
		out.Poster, out.SpecHash = poster, specHash
	}
	var id uint64
	fmt.Sscan(hire.ID, &id)
	if c.SettleTx != "" {
		s, tx, code := n.settlement(c.SettleTx, id)
		if code != "ok" {
			return nil, code
		}
		if tx.Height < hireTx.Height || (tx.Height == hireTx.Height && tx.Index <= hireTx.Index) {
			return nil, "settled_before_hire"
		}
		switch {
		case s.Outcome == "released" && s.By == out.Buyer:
			out.Outcome = "released-by-buyer"
		case s.Outcome == "released" && s.By == out.Arbiter && out.Arbiter != "":
			out.Outcome = "released-by-arbiter"
		case s.Outcome == "refunded" && s.By == out.Seller:
			out.Outcome = "refunded-by-seller"
		case s.Outcome == "refunded" && s.By == out.Arbiter && out.Arbiter != "":
			out.Outcome = "refunded-by-arbiter"
		default:
			return nil, "not_a_party"
		}
		out.SettledHeight, out.SettledTime, out.SettledBy = s.Height, s.Time, s.By
		return out, "ok"
	}
	st, code := n.escrowState(id)
	if code != "ok" {
		return nil, code
	}
	switch {
	case st.Open:
		out.Outcome = "open"
	case st.Existed:
		out.Outcome = "gone"
	default:
		return nil, "malformed"
	}
	return out, "ok"
}

// bond reads an escrow from the chain's state and asks package jobs
// whether it is its payer's bond.
func (n *rcNode) bond(c rcBondCase) (*rcBond, string) {
	var id uint64
	fmt.Sscan(c.ID, &id)
	st, code := n.escrowState(id)
	if code != "ok" {
		return nil, code
	}
	if !st.Open {
		return nil, "no_bond"
	}
	e := st.Escrow
	var coins []string
	for _, x := range e.Amount {
		coins = append(coins, x.Amount+x.Denom)
	}
	onExpiry := map[string]string{"release": "ON_EXPIRY_RELEASE", "refund": "ON_EXPIRY_REFUND"}[e.OnExpiry]
	created := wallet.EscrowCreated{ID: id, Payer: e.Payer, Payee: e.Payee, Arbiter: e.Arbiter, Amount: strings.Join(coins, ","), ExpiresAt: e.ExpiresAt, OnExpiry: onExpiry, Terms: e.Terms}
	if !jobs.IsBond(created) {
		return nil, "not_a_bond"
	}
	if c.Seller != "" && c.Seller != e.Payer {
		return nil, "not_the_seller"
	}
	uaeth := "0"
	for _, x := range e.Amount {
		if x.Denom == "uaeth" {
			uaeth = x.Amount
		}
	}
	arbiters := jobs.BondArbiters(created)
	if arbiters == nil {
		arbiters = []string{}
	}
	return &rcBond{EscrowID: e.ID, Seller: e.Payer, Uaeth: uaeth, UnlocksAt: e.ExpiresAt, Arbiters: arbiters, CreatedHeight: e.CreatedHeight, Height: st.Height}, "ok"
}

// ---- forging what a node says

func rcEditTx(t *testing.T, raw json.RawMessage, f func(rt *ctypes.ResultTx)) json.RawMessage {
	var rt ctypes.ResultTx
	require.NoError(t, cmtjson.Unmarshal(raw, &rt))
	f(&rt)
	out, err := cmtjson.Marshal(rt)
	require.NoError(t, err)
	return out
}

func rcEditResults(t *testing.T, raw json.RawMessage, f func(br *ctypes.ResultBlockResults)) json.RawMessage {
	var br ctypes.ResultBlockResults
	require.NoError(t, cmtjson.Unmarshal(raw, &br))
	f(&br)
	out, err := cmtjson.Marshal(br)
	require.NoError(t, err)
	return out
}

func buildReceipts(t *testing.T) rcVectors {
	v := rcVectors{
		Note: "Verified receipts vectors (docs/VERIFIED-RECEIPTS.md). 'node' is what an honest node serves: /tx?prove=true answers by hash, /block_results by height, abci_query proofs by store/key/height; 'blocks' are /commit and /validators. " +
			"A case's 'serve' replaces part of that with a forgery. A client trusts the block at 'trust' (hash 'trustHash') at time 'now' and the node's newest block is 'latest'. " +
			"Every 'expect' and 'result' is what the chain's own Go code answers: CometBFT's TxProof.Validate and ABCIResults.Hash, the SDK's decoders and store proof runtime, x/escrow's keeper, packages notary and jobs. " +
			"Events are in no hash a header carries, so nothing here depends on them. Regenerate: go test ./clients/vectors -update-vectors.",
		ChainID: rcChainID, Board: jobs.Address(), TrustingPeriodSeconds: int64(rcPeriod / time.Second), Trust: 1, Latest: rcLast,
		Node: rcServe{Txs: map[string]json.RawMessage{}, BlockResults: map[string]json.RawMessage{}, Proofs: map[string]json.RawMessage{}},
	}
	syn := &lcSyn{t: t, keys: map[int]ed25519.PrivKey{}, base: time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC), blocks: map[int64]*types.LightBlock{}, chainID: rcChainID,
		schedule: func(int64) map[int]int64 { return map[int]int64{1: 50, 2: 30, 3: 20} }}
	v.Now = syn.base.Add(rcLast*6*time.Second + time.Minute).Unix()

	key := storetypes.NewKVStoreKey(escrow.StoreKey)
	ms := rootmulti.NewStore(cosmosdb.NewMemDB(), log.NewNopLogger(), metrics.NewNoOpMetrics())
	ms.MountStoreWithDB(key, storetypes.StoreTypeIAVL, nil)
	require.NoError(t, ms.LoadLatestVersion())
	board := sdk.MustAccAddressFromBech32(jobs.Address())
	keeper := escrow.NewKeeper(codec.NewProtoCodec(codectypes.NewInterfaceRegistry()), key, rcNoBank{}, log.NewNopLogger()).
		WithBondRule(board, func(sdk.Context) bool { return true })
	b := &rcBuilt{t: t, syn: syn, ms: ms, key: key, keeper: keeper, srv: escrow.NewMsgServerImpl(keeper),
		hash: map[string]string{}, height: map[string]int64{}, txs: map[int64]types.Txs{}, res: map[int64][]*abci.ExecTxResult{}, blocks: map[int64]*types.LightBlock{}, commits: map[int64][]byte{}, v: &v}

	customer, merchant, other := rcAddr("customer"), rcAddr("merchant"), rcAddr("other")
	buyer, seller, cheat, arbiter, stranger := rcAddr("buyer"), rcAddr("seller"), rcAddr("cheat"), rcAddr("arbiter"), rcAddr("stranger")
	notaryAcct, rogue := rcAddr("notary"), rcAddr("rogue notary")
	sum := func(s string) [32]byte { return sha256.Sum256([]byte(s)) }
	invoice := func(s string) string { x := sum("invoice " + s); return hex.EncodeToString(x[:]) }

	// The notary's tree: five leaves, two naming an agent.
	agents := []string{"", "8453:1237117", "", seller, ""}
	var leaves []notary.Hash
	for i := range agents {
		leaves = append(leaves, notary.Leaf(sum(fmt.Sprintf("document %d", i)), agents[i]))
	}
	root, err := notary.Root(leaves)
	require.NoError(t, err)

	far := syn.base.Add(30 * 24 * time.Hour).Unix()
	specHash := func(i int) string { x := sum(fmt.Sprintf("job spec %d", i)); return hex.EncodeToString(x[:]) }
	hire := func(payee, arb string, uaeth int64, expires int64, on escrow.OnExpiry, terms string) sdk.Msg {
		return &escrow.MsgCreateEscrow{Payer: buyer, Payee: payee, Arbiter: arb, Amount: rcCoins(uaeth), ExpiresAt: expires, OnExpiry: on, Terms: terms}
	}

	b.block(1, nil)
	b.block(2, []rcTxSpec{{name: "pay1", memo: invoice("1"), msgs: []sdk.Msg{rcSend(customer, merchant, 500000)}}})
	b.block(3, []rcTxSpec{
		{name: "filler0", msgs: []sdk.Msg{rcSend(other, customer, 11)}},
		// Two sends to the merchant and one elsewhere, in one transaction.
		{name: "pay2", memo: invoice("2"), msgs: []sdk.Msg{rcSend(customer, merchant, 300000), rcSend(customer, other, 999999), rcSend(customer, merchant, 200000)}},
		{name: "filler2", msgs: []sdk.Msg{rcSend(other, customer, 13)}},
		{name: "anchor", memo: notary.Memo(root, len(leaves)), msgs: []sdk.Msg{rcSend(notaryAcct, notaryAcct, 1)}},
		// A payment that failed: in the block, fee paid, nothing moved.
		{name: "payFailed", memo: invoice("3"), msgs: []sdk.Msg{rcSend(customer, merchant, 700000)}, fail: errorsmod.Register("sdk-receipts-vectors", 5, "insufficient funds")},
	})
	var posts []rcTxSpec
	for i := 1; i <= 7; i++ {
		posts = append(posts, rcTxSpec{name: fmt.Sprintf("post%d", i), memo: jobs.PostMemo(specHash(i)), msgs: []sdk.Msg{rcSend(buyer, jobs.Address(), jobs.ActionAmount)}})
	}
	// A post by someone else, and a transaction that anchors another
	// notary's tree with the same root.
	posts = append(posts, rcTxSpec{name: "postOther", memo: jobs.PostMemo(specHash(8)), msgs: []sdk.Msg{rcSend(stranger, jobs.Address(), jobs.ActionAmount)}},
		rcTxSpec{name: "anchorRogue", memo: notary.Memo(root, len(leaves)), msgs: []sdk.Msg{rcSend(rogue, rogue, 1)}})
	b.block(4, posts)
	jobID := func(i int) string { return jobs.IDOf(b.hash[fmt.Sprintf("post%d", i)]) }
	soon := b.time(5).Add(escrow.MinDuration).Unix() // expires in block 15
	b.block(5, []rcTxSpec{
		{name: "hire1", msgs: []sdk.Msg{hire(seller, arbiter, 2_000_000, far, escrow.ON_EXPIRY_RELEASE, jobs.Terms(jobID(1)))}},                                                                                                      // id 1
		{name: "bondSeller", msgs: []sdk.Msg{&escrow.MsgCreateEscrow{Payer: seller, Payee: jobs.Address(), Amount: rcCoins(10_000_000), ExpiresAt: far, OnExpiry: escrow.ON_EXPIRY_REFUND, Terms: jobs.BondTerms(seller, arbiter)}}}, // 2
		{name: "hire2", msgs: []sdk.Msg{hire(cheat, arbiter, 2_000_000, far, escrow.ON_EXPIRY_RELEASE, jobs.Terms(jobID(2)))}},                                                                                                       // 3
		{name: "hire3", msgs: []sdk.Msg{hire(seller, "", 1_500_000, soon, escrow.ON_EXPIRY_RELEASE, jobs.Terms(jobID(3)))}},                                                                                                          // 4
		{name: "bondCheat", msgs: []sdk.Msg{&escrow.MsgCreateEscrow{Payer: cheat, Payee: jobs.Address(), Amount: rcCoins(5_000_000), ExpiresAt: far, OnExpiry: escrow.ON_EXPIRY_REFUND, Terms: jobs.BondTerms(cheat, arbiter)}}},     // 5
		{name: "bondNoArbiter", msgs: []sdk.Msg{&escrow.MsgCreateEscrow{Payer: cheat, Payee: jobs.Address(), Amount: rcCoins(1_000_000), ExpiresAt: far, OnExpiry: escrow.ON_EXPIRY_REFUND, Terms: jobs.BondTerms(cheat)}}},          // 6
		// Two escrows in one transaction: an invoice, then a hire.
		{name: "hire4", memo: "two escrows", msgs: []sdk.Msg{hire(merchant, "", 123, far, escrow.ON_EXPIRY_REFUND, "invoice 7"), hire(seller, arbiter, 3_000_000, far, escrow.ON_EXPIRY_REFUND, jobs.Terms(jobID(4)))}}, // 7, 8
		{name: "hire5", msgs: []sdk.Msg{hire(seller, arbiter, 1_000_000, far, escrow.ON_EXPIRY_RELEASE, jobs.Terms(jobID(5)))}},                                                                                         // 9
		{name: "hire6", msgs: []sdk.Msg{hire(seller, arbiter, 1_000_000, far, escrow.ON_EXPIRY_RELEASE, jobs.Terms(jobID(6)))}},                                                                                         // 10
		// Shaped like a bond, but not one: the payee is an account with a key.
		{name: "bondFake", msgs: []sdk.Msg{&escrow.MsgCreateEscrow{Payer: cheat, Payee: stranger, Amount: rcCoins(9_000_000), ExpiresAt: far, OnExpiry: escrow.ON_EXPIRY_REFUND, Terms: jobs.BondTerms(cheat, arbiter)}}}, // 11
		// The last escrow the chain made, settled below: nothing open
		// after it.
		{name: "hire7", msgs: []sdk.Msg{hire(seller, arbiter, 1_000_000, far, escrow.ON_EXPIRY_RELEASE, jobs.Terms(jobID(7)))}}, // 12
	})
	b.block(6, []rcTxSpec{{name: "deliver1", memo: jobs.DeliverMemo(jobID(1), specHash(99)), msgs: []sdk.Msg{rcSend(seller, jobs.Address(), jobs.ActionAmount)}}})
	b.block(7, []rcTxSpec{
		{name: "release1", msgs: []sdk.Msg{&escrow.MsgReleaseEscrow{Sender: buyer, Id: 1}}},
		// The arbiter rules against the cheat: the hire goes back to the
		// buyer and the same amount comes out of the cheat's bond.
		{name: "refund3", msgs: []sdk.Msg{&escrow.MsgRefundEscrow{Sender: arbiter, Id: 3}}},
		// A stranger tries to release a hire: refused by x/escrow.
		{name: "releaseRefused", msgs: []sdk.Msg{&escrow.MsgReleaseEscrow{Sender: stranger, Id: 8}}},
	})
	b.block(8, []rcTxSpec{
		{name: "release9", msgs: []sdk.Msg{&escrow.MsgReleaseEscrow{Sender: arbiter, Id: 9}}},
		{name: "refund10", msgs: []sdk.Msg{&escrow.MsgRefundEscrow{Sender: seller, Id: 10}}},
		{name: "refund12", msgs: []sdk.Msg{&escrow.MsgRefundEscrow{Sender: seller, Id: 12}}},
	})
	for h := int64(9); h <= rcLast-1; h++ {
		b.block(h, nil)
	}
	// The newest block has a transaction too: its result is in no header yet.
	b.block(rcLast, []rcTxSpec{{name: "payAtTip", memo: invoice("4"), msgs: []sdk.Msg{rcSend(customer, merchant, 500000)}}})

	for h := int64(1); h <= rcLast; h++ {
		v.Blocks = append(v.Blocks, lcEncode(t, b.blocks[h]))
	}
	v.TrustHash = strings.ToUpper(hex.EncodeToString(b.blocks[1].Hash()))
	// State proofs one block below the tip, for the next id and every
	// escrow id up to two past it.
	at := int64(rcLast - 1)
	keys := [][]byte{escrow.KeyNextID}
	for id := uint64(1); id <= 15; id++ {
		keys = append(keys, rcEscrowKey(id))
	}
	for _, k := range keys {
		v.Node.Proofs[rcProofKey(escrow.StoreKey, k, at)] = lcResponseJSON(t, b.prove(k, at))
	}

	base := map[int64]*types.LightBlock{}
	for h, lb := range b.blocks {
		base[h] = lb
	}
	node := func(over *rcServe) *rcNode {
		return &rcNode{t: t, v: &v, over: over, base: base, verifiedBefore: map[int64]bool{}}
	}
	H := b.hash

	// ---- the Merkle tree and the result encoding, for unit checks
	for _, n := range []int{0, 1, 2, 3, 5, 8, 13} {
		var items [][]byte
		m := rcMerkle{Leaves: []string{}}
		for i := 0; i < n; i++ {
			x := sum(fmt.Sprintf("leaf %d of %d", i, n))
			items = append(items, x[:i%32+1])
			m.Leaves = append(m.Leaves, hex.EncodeToString(x[:i%32+1]))
		}
		m.Root = hex.EncodeToString(merkle.HashFromByteSlices(items))
		v.Merkle = append(v.Merkle, m)
	}
	for _, r := range []*abci.ExecTxResult{
		{},
		{Code: 5, Codespace: "sdk", Log: "insufficient funds", GasWanted: 400000, GasUsed: 51234},
		{Data: []byte{1, 2, 3}, GasWanted: 1, GasUsed: 1 << 40, Info: "info", Events: []abci.Event{{Type: "transfer"}}},
		{Code: 1 << 31, Data: bytes.Repeat([]byte{0xff}, 200), GasWanted: -1, GasUsed: -5},
		b.res[5][6],
	} {
		raw, err := cmtjson.Marshal(r)
		require.NoError(t, err)
		enc, err := types.NewResults([]*abci.ExecTxResult{r})[0].Marshal()
		require.NoError(t, err)
		v.Results = append(v.Results, rcResultEncoding{Result: raw, Encoded: hex.EncodeToString(enc)})
	}

	// ---- a transaction in a block, and its result
	tx := func(name string) json.RawMessage { return v.Node.Txs[H[name]] }
	results := func(h int64) json.RawMessage { return v.Node.BlockResults[fmt.Sprint(h)] }
	inc := func(name, txName string, over *rcServe, expect string) {
		c := rcInclusionCase{Name: name, Hash: H[txName], Serve: over, Expect: expect}
		got, code := node(over).tx(c.Hash)
		if code == "refused" {
			// A forged block: the vectors name the client's reason, the
			// Go verifier must refuse.
			require.NotEqual(t, "ok", expect, name)
		} else {
			require.Equal(t, expect, code, name)
		}
		if code == "ok" {
			c.Result = &got.rcTxResult
		}
		v.Inclusion = append(v.Inclusion, c)
	}
	oneTx := func(name string, raw json.RawMessage) *rcServe {
		return &rcServe{Txs: map[string]json.RawMessage{H[name]: raw}}
	}
	oneResults := func(h int64, raw json.RawMessage) *rcServe {
		return &rcServe{BlockResults: map[string]json.RawMessage{fmt.Sprint(h): raw}}
	}
	for _, name := range []string{"pay1", "filler0", "pay2", "filler2", "anchor", "payFailed", "post1", "hire1", "hire4", "release1", "refund3", "releaseRefused", "release9", "refund10"} {
		inc("honest: "+name, name, nil, "ok")
	}
	inc("the newest block's transaction: its result is in no header yet", "payAtTip", nil, "result_not_final")
	inc("the node says it has no such transaction", "pay1", oneTx("pay1", json.RawMessage("null")), "tx_not_found")
	inc("the proof is for another transaction (the node answers with a different one)", "payFailed", oneTx("payFailed", tx("pay2")), "tx_hash_mismatch")
	inc("another transaction's proof around this transaction's bytes", "payFailed", oneTx("payFailed", rcEditTx(t, tx("pay2"), func(rt *ctypes.ResultTx) {
		rt.Proof.Data = b.txs[3][4]
		rt.Tx = b.txs[3][4]
	})), "invalid_tx_proof")
	inc("the proof names a root that isn't the header's data hash", "pay2", oneTx("pay2", rcEditTx(t, tx("pay2"), func(rt *ctypes.ResultTx) {
		rt.Proof.RootHash = append([]byte{}, rt.Proof.RootHash...)
		rt.Proof.RootHash[0] ^= 1
	})), "data_hash_mismatch")
	inc("the proof is of a transaction list made up by the node (its own root, consistent)", "pay2", oneTx("pay2", rcEditTx(t, tx("pay2"), func(rt *ctypes.ResultTx) {
		fake := types.Txs{b.txs[3][1], b.txs[3][0]}
		rt.Proof = fake.Proof(0)
	})), "data_hash_mismatch")
	inc("a step of the proof changed", "pay2", oneTx("pay2", rcEditTx(t, tx("pay2"), func(rt *ctypes.ResultTx) {
		rt.Proof.Proof.Aunts[1] = append([]byte{}, rt.Proof.Proof.Aunts[1]...)
		rt.Proof.Proof.Aunts[1][5] ^= 0x10
	})), "invalid_tx_proof")
	inc("a step of the proof left out", "pay2", oneTx("pay2", rcEditTx(t, tx("pay2"), func(rt *ctypes.ResultTx) {
		rt.Proof.Proof.Aunts = rt.Proof.Proof.Aunts[:len(rt.Proof.Proof.Aunts)-1]
	})), "invalid_tx_proof")
	inc("a step added to the proof of a block's only transaction", "pay1", oneTx("pay1", rcEditTx(t, tx("pay1"), func(rt *ctypes.ResultTx) {
		rt.Proof.Proof.Aunts = [][]byte{rt.Proof.Proof.LeafHash}
	})), "invalid_tx_proof")
	inc("the proof's leaf hash changed", "pay2", oneTx("pay2", rcEditTx(t, tx("pay2"), func(rt *ctypes.ResultTx) {
		rt.Proof.Proof.LeafHash = append([]byte{}, rt.Proof.Proof.LeafHash...)
		rt.Proof.Proof.LeafHash[31] ^= 1
	})), "invalid_tx_proof")
	inc("the proof's index moved to its neighbour", "pay2", oneTx("pay2", rcEditTx(t, tx("pay2"), func(rt *ctypes.ResultTx) { rt.Proof.Proof.Index = 0 })), "invalid_tx_proof")
	inc("a negative index", "pay2", oneTx("pay2", rcEditTx(t, tx("pay2"), func(rt *ctypes.ResultTx) { rt.Proof.Proof.Index = -1 })), "invalid_tx_proof")
	inc("a total of zero", "pay1", oneTx("pay1", rcEditTx(t, tx("pay1"), func(rt *ctypes.ResultTx) { rt.Proof.Proof.Total = 0 })), "invalid_tx_proof")
	// The fifth of five transactions has a one-step proof, and so does the
	// second of two: CometBFT's TxProof.Validate accepts the failed
	// payment as "1 of 2". Its result would then be read from the second
	// result of the block, a transaction that succeeded.
	asSecondOfTwo := rcEditTx(t, tx("payFailed"), func(rt *ctypes.ResultTx) {
		rt.Proof.Proof.Index, rt.Proof.Proof.Total = 1, 2
		rt.Index = 1
	})
	{
		var rt ctypes.ResultTx
		require.NoError(t, cmtjson.Unmarshal(asSecondOfTwo, &rt))
		require.NoError(t, rt.Proof.Validate(b.blocks[3].DataHash), "the fifth of five must pass CometBFT's check as the second of two")
	}
	inc("the last of five transactions presented as the second of two (the proof alone passes), to borrow another transaction's result", "payFailed", oneTx("payFailed", asSecondOfTwo), "results_count_mismatch")
	inc("the same, with the block's results cut to two to match", "payFailed", &rcServe{
		Txs:          map[string]json.RawMessage{H["payFailed"]: asSecondOfTwo},
		BlockResults: map[string]json.RawMessage{"3": rcEditResults(t, results(3), func(br *ctypes.ResultBlockResults) { br.TxsResults = br.TxsResults[:2] })},
	}, "results_hash_mismatch")
	inc("the node's own tx_result says the failed payment succeeded: not what is read", "payFailed", oneTx("payFailed", rcEditTx(t, tx("payFailed"), func(rt *ctypes.ResultTx) {
		rt.TxResult = *b.res[3][1]
	})), "ok")
	inc("a failed transaction passed off as a success in the block's results", "payFailed", oneResults(3, rcEditResults(t, results(3), func(br *ctypes.ResultBlockResults) {
		r := *br.TxsResults[4]
		r.Code, r.Codespace, r.Log = 0, "", ""
		br.TxsResults[4] = &r
	})), "results_hash_mismatch")
	inc("a failed transaction given a successful one's whole result", "payFailed", oneResults(3, rcEditResults(t, results(3), func(br *ctypes.ResultBlockResults) {
		br.TxsResults[4] = br.TxsResults[1]
	})), "results_hash_mismatch")
	inc("two results of the block swapped", "payFailed", oneResults(3, rcEditResults(t, results(3), func(br *ctypes.ResultBlockResults) {
		br.TxsResults[4], br.TxsResults[1] = br.TxsResults[1], br.TxsResults[4]
	})), "results_hash_mismatch")
	inc("the result's data changed (another escrow id)", "hire1", oneResults(5, rcEditResults(t, results(5), func(br *ctypes.ResultBlockResults) {
		r := *br.TxsResults[0]
		r.Data = b.res[5][1].Data
		br.TxsResults[0] = &r
	})), "results_hash_mismatch")
	inc("the gas used changed", "pay1", oneResults(2, rcEditResults(t, results(2), func(br *ctypes.ResultBlockResults) {
		r := *br.TxsResults[0]
		r.GasUsed++
		br.TxsResults[0] = &r
	})), "results_hash_mismatch")
	inc("a result of another transaction in the block changed", "pay2", oneResults(3, rcEditResults(t, results(3), func(br *ctypes.ResultBlockResults) {
		r := *br.TxsResults[0]
		r.GasWanted++
		br.TxsResults[0] = &r
	})), "results_hash_mismatch")
	inc("a result left out", "pay2", oneResults(3, rcEditResults(t, results(3), func(br *ctypes.ResultBlockResults) { br.TxsResults = br.TxsResults[:4] })), "results_count_mismatch")
	inc("a result added", "pay1", oneResults(2, rcEditResults(t, results(2), func(br *ctypes.ResultBlockResults) { br.TxsResults = append(br.TxsResults, b.res[3][0]) })), "results_count_mismatch")
	inc("the events, log, info and codespace changed: no header covers them, and they are never returned", "pay2", oneResults(3, rcEditResults(t, results(3), func(br *ctypes.ResultBlockResults) {
		r := *br.TxsResults[1]
		r.Events = []abci.Event{{Type: "transfer", Attributes: []abci.EventAttribute{{Key: "recipient", Value: stranger}, {Key: "amount", Value: "1000000000uaeth"}}}}
		r.Log, r.Info, r.Codespace = "forged", "forged", "forged"
		br.TxsResults[1] = &r
		br.FinalizeBlockEvents = r.Events
	})), "ok")
	inc("the results of another block, under this block's height", "pay1", oneResults(2, rcEditResults(t, results(7), func(br *ctypes.ResultBlockResults) {
		br.Height = 2
		br.TxsResults = br.TxsResults[:1]
	})), "results_hash_mismatch")
	inc("the results of another block, as they are", "pay1", oneResults(2, results(7)), "wrong_height")
	inc("the transaction said to be in another block", "pay1", oneTx("pay1", rcEditTx(t, tx("pay1"), func(rt *ctypes.ResultTx) { rt.Height = 6 })), "data_hash_mismatch")
	inc("the transaction said to be in the newest block", "pay1", oneTx("pay1", rcEditTx(t, tx("pay1"), func(rt *ctypes.ResultTx) { rt.Height = rcLast })), "result_not_final")
	// Forged headers: the commit no longer signs them.
	forgedHeader := func(h int64, f func(*types.Header)) *rcServe {
		lb := lcCopy(t, b.blocks[h])
		f(lb.Header)
		return &rcServe{Blocks: map[string]lcBlock{fmt.Sprint(h): lcEncode(t, lb)}}
	}
	withTx := func(s *rcServe, name string, raw json.RawMessage) *rcServe {
		s.Txs = map[string]json.RawMessage{H[name]: raw}
		return s
	}
	inc("a header whose data hash was changed to fit a made-up transaction list", "pay2", withTx(forgedHeader(3, func(h *types.Header) {
		h.DataHash = types.Txs{b.txs[3][1], b.txs[3][0]}.Hash()
	}), "pay2", rcEditTx(t, tx("pay2"), func(rt *ctypes.ResultTx) { rt.Proof = types.Txs{b.txs[3][1], b.txs[3][0]}.Proof(0) })), "header_hash_mismatch")
	{
		s := forgedHeader(4, func(h *types.Header) {
			r := *b.res[3][4]
			r.Code = 0
			h.LastResultsHash = types.NewResults([]*abci.ExecTxResult{b.res[3][0], b.res[3][1], b.res[3][2], b.res[3][3], &r}).Hash()
		})
		s.BlockResults = oneResults(3, rcEditResults(t, results(3), func(br *ctypes.ResultBlockResults) {
			r := *br.TxsResults[4]
			r.Code, r.Codespace, r.Log = 0, "", ""
			br.TxsResults[4] = &r
		})).BlockResults
		inc("the next header's results hash changed to fit a forged result", "payFailed", s, "header_hash_mismatch")
	}

	// ---- payments
	pay := func(name, txName string, want rcPaymentWant, over *rcServe, expect string) {
		c := rcPaymentCase{Name: name, Hash: H[txName], Want: want, Serve: over, Expect: expect}
		got, code := node(over).payment(c.Hash, want)
		require.Equal(t, expect, code, name)
		c.Result = got
		v.Payments = append(v.Payments, c)
	}
	want1 := rcPaymentWant{To: merchant, Amount: "500000", Denom: "uaeth", Memo: invoice("1")}
	pay("a payment with its memo", "pay1", want1, nil, "ok")
	pay("no memo asked for", "pay1", rcPaymentWant{To: merchant, Amount: "500000", Denom: "uaeth"}, nil, "ok")
	pay("more paid than asked", "pay1", rcPaymentWant{To: merchant, Amount: "499999", Denom: "uaeth", Memo: invoice("1")}, nil, "ok")
	pay("from the payer named", "pay1", rcPaymentWant{To: merchant, Amount: "500000", Denom: "uaeth", From: customer}, nil, "ok")
	pay("from someone else than the payer named", "pay1", rcPaymentWant{To: merchant, Amount: "500000", Denom: "uaeth", From: other}, nil, "no_payment")
	pay("one uaeth short", "pay1", rcPaymentWant{To: merchant, Amount: "500001", Denom: "uaeth", Memo: invoice("1")}, nil, "underpaid")
	pay("another memo", "pay1", rcPaymentWant{To: merchant, Amount: "500000", Denom: "uaeth", Memo: invoice("2")}, nil, "memo_mismatch")
	pay("another recipient", "pay1", rcPaymentWant{To: other, Amount: "500000", Denom: "uaeth", Memo: invoice("1")}, nil, "no_payment")
	pay("another denom", "pay1", rcPaymentWant{To: merchant, Amount: "500000", Denom: "ibc/064D82A6", Memo: invoice("1")}, nil, "underpaid")
	pay("two sends to the payee in one transaction add up", "pay2", rcPaymentWant{To: merchant, Amount: "500000", Denom: "uaeth", Memo: invoice("2")}, nil, "ok")
	pay("the send to someone else in it doesn't count", "pay2", rcPaymentWant{To: merchant, Amount: "500001", Denom: "uaeth", Memo: invoice("2")}, nil, "underpaid")
	pay("a payment that failed", "payFailed", rcPaymentWant{To: merchant, Amount: "700000", Denom: "uaeth", Memo: invoice("3")}, nil, "tx_failed")
	pay("a payment that failed, with the node's tx_result saying it succeeded", "payFailed", rcPaymentWant{To: merchant, Amount: "700000", Denom: "uaeth", Memo: invoice("3")},
		oneTx("payFailed", rcEditTx(t, tx("payFailed"), func(rt *ctypes.ResultTx) { rt.TxResult = *b.res[3][1] })), "tx_failed")
	pay("a payment that failed, passed off as a success in the block's results", "payFailed", rcPaymentWant{To: merchant, Amount: "700000", Denom: "uaeth", Memo: invoice("3")},
		oneResults(3, rcEditResults(t, results(3), func(br *ctypes.ResultBlockResults) {
			r := *br.TxsResults[4]
			r.Code, r.Codespace, r.Log = 0, "", ""
			br.TxsResults[4] = &r
		})), "results_hash_mismatch")
	pay("a payment that failed, presented as the second of two transactions", "payFailed", rcPaymentWant{To: merchant, Amount: "700000", Denom: "uaeth", Memo: invoice("3")},
		oneTx("payFailed", asSecondOfTwo), "results_count_mismatch")
	pay("a payment whose events were rewritten to a larger amount: the transaction's own bytes are read", "pay2", rcPaymentWant{To: merchant, Amount: "1000000", Denom: "uaeth"},
		oneResults(3, rcEditResults(t, results(3), func(br *ctypes.ResultBlockResults) {
			r := *br.TxsResults[1]
			r.Events = []abci.Event{{Type: "transfer", Attributes: []abci.EventAttribute{{Key: "recipient", Value: merchant}, {Key: "amount", Value: "1000000uaeth"}}}}
			br.TxsResults[1] = &r
		})), "underpaid")
	pay("an escrow isn't a payment", "hire1", rcPaymentWant{To: seller, Amount: "1", Denom: "uaeth"}, nil, "no_payment")
	pay("a payment in the newest block: not final yet", "payAtTip", rcPaymentWant{To: merchant, Amount: "500000", Denom: "uaeth"}, nil, "result_not_final")
	pay("a transaction the node doesn't have", "pay1", want1, oneTx("pay1", json.RawMessage("null")), "tx_not_found")

	// ---- notarizations
	receipt := func(i int, f func(r *notary.Receipt)) json.RawMessage {
		r, err := notary.NewReceipt(sum(fmt.Sprintf("document %d", i)), agents[i], leaves, i)
		require.NoError(t, err)
		r.ChainID, r.TxHash, r.Height, r.Notary = rcChainID, H["anchor"], b.height["anchor"], notaryAcct
		r.Time = b.time(b.height["anchor"]).UTC().Format(time.RFC3339)
		if f != nil {
			f(&r)
		}
		bz, err := json.Marshal(r)
		require.NoError(t, err)
		return bz
	}
	docHash := func(i int) string { x := sum(fmt.Sprintf("document %d", i)); return hex.EncodeToString(x[:]) }
	trusted := []string{notaryAcct}
	not := func(name string, raw json.RawMessage, hash string, trust []string, over *rcServe, expect string) {
		c := rcNotarizationCase{Name: name, Receipt: raw, Hash: hash, Trusted: trust, Serve: over, Expect: expect}
		got, code := node(over).notarization(c)
		require.Equal(t, expect, code, name)
		c.Result = got
		v.Notarizations = append(v.Notarizations, c)
	}
	for i := range agents {
		not(fmt.Sprintf("leaf %d of five", i), receipt(i, nil), "", trusted, nil, "ok")
	}
	not("with the data's hash", receipt(1, nil), docHash(1), trusted, nil, "ok")
	not("with the data's hash in upper case", receipt(1, nil), strings.ToUpper(docHash(1)), trusted, nil, "ok")
	not("for other data than the caller holds", receipt(1, nil), docHash(2), trusted, nil, "ok")
	not("from a notary the caller doesn't trust", receipt(0, nil), "", []string{rogue}, nil, "ok")
	not("nobody trusted", receipt(0, nil), "", []string{}, nil, "ok")
	not("the agent changed", receipt(1, func(r *notary.Receipt) { r.Agent = "8453:1" }), "", trusted, nil, "ok")
	not("the agent removed", receipt(1, func(r *notary.Receipt) { r.Agent = "" }), "", trusted, nil, "ok")
	not("the hash changed, the leaf kept", receipt(0, func(r *notary.Receipt) { r.Hash = docHash(1) }), "", trusted, nil, "ok")
	not("the hash and the leaf changed", receipt(0, func(r *notary.Receipt) {
		r.Hash = docHash(1)
		l := notary.Leaf(sum("document 1"), "")
		r.Leaf = hex.EncodeToString(l[:])
	}), "", trusted, nil, "ok")
	not("a step of the path changed", receipt(3, func(r *notary.Receipt) { r.Path[0] = docHash(4) }), "", trusted, nil, "ok")
	not("a step of the path left out", receipt(3, func(r *notary.Receipt) { r.Path = r.Path[:len(r.Path)-1] }), "", trusted, nil, "ok")
	not("a step added to the path", receipt(4, func(r *notary.Receipt) { r.Path = append(r.Path, docHash(0)) }), "", trusted, nil, "ok")
	not("another leaf's index", receipt(2, func(r *notary.Receipt) { r.Index = 3 }), "", trusted, nil, "ok")
	not("an index outside the tree", receipt(2, func(r *notary.Receipt) { r.Index = 5 }), "", trusted, nil, "ok")
	not("a tree size the memo doesn't name", receipt(4, func(r *notary.Receipt) { r.TreeSize = 6 }), "", trusted, nil, "ok")
	not("the root in upper case", receipt(0, func(r *notary.Receipt) { r.Root = strings.ToUpper(r.Root) }), "", trusted, nil, "ok")
	not("another root", receipt(0, func(r *notary.Receipt) { r.Root = docHash(0) }), "", trusted, nil, "ok")
	not("another version", receipt(0, func(r *notary.Receipt) { r.Version = 2 }), "", trusted, nil, "ok")
	not("another height than the transaction's", receipt(0, func(r *notary.Receipt) { r.Height = 4 }), "", trusted, nil, "ok")
	not("another chain", receipt(0, func(r *notary.Receipt) { r.ChainID = "aether-1" }), "", trusted, nil, "ok")
	not("no transaction named", receipt(0, func(r *notary.Receipt) { r.TxHash = "" }), "", trusted, nil, "ok")
	not("the transaction hash in lower case", receipt(0, func(r *notary.Receipt) { r.TxHash = strings.ToLower(r.TxHash) }), "", trusted, nil, "ok")
	not("a transaction that isn't an anchor", receipt(0, func(r *notary.Receipt) { r.TxHash, r.Height = H["pay1"], 2 }), "", trusted, nil, "ok")
	not("the trusted notary named, but the root anchored by another account", receipt(0, func(r *notary.Receipt) { r.TxHash, r.Height = H["anchorRogue"], 4 }), "", trusted, nil, "ok")
	not("the rogue notary's own receipt, trusted by a caller who chose to", receipt(0, func(r *notary.Receipt) { r.TxHash, r.Height, r.Notary = H["anchorRogue"], 4, rogue }), "", []string{rogue}, nil, "ok")
	not("a transaction the node doesn't have", receipt(0, nil), "", trusted, oneTx("anchor", json.RawMessage("null")), "ok")
	not("the anchoring transaction's proof forged", receipt(0, nil), "", trusted, oneTx("anchor", rcEditTx(t, tx("anchor"), func(rt *ctypes.ResultTx) {
		rt.Proof.Proof.Aunts[0] = append([]byte{}, rt.Proof.Proof.Aunts[0]...)
		rt.Proof.Proof.Aunts[0][0] ^= 1
	})), "invalid_tx_proof")
	not("the anchoring transaction failed, the node's results say it didn't", receipt(0, func(r *notary.Receipt) { r.TxHash = H["payFailed"] }), "", trusted,
		oneResults(3, rcEditResults(t, results(3), func(br *ctypes.ResultBlockResults) {
			r := *br.TxsResults[4]
			r.Code = 0
			br.TxsResults[4] = &r
		})), "results_hash_mismatch")

	// ---- escrows, from the chain's state
	forgedProof := func(key []byte, f func(r *abci.ResponseQuery)) *rcServe {
		k := rcProofKey(escrow.StoreKey, key, at)
		r := lcResponse(t, v.Node.Proofs[k])
		f(&r)
		return &rcServe{Proofs: map[string]json.RawMessage{k: lcResponseJSON(t, r)}}
	}
	esc := func(name string, id uint64, over *rcServe, expect string) {
		c := rcEscrowCase{Name: name, ID: fmt.Sprint(id), Serve: over, Expect: expect}
		got, code := node(over).escrowState(id)
		require.Equal(t, expect, code, name)
		c.Result = got
		v.Escrows = append(v.Escrows, c)
	}
	for id := uint64(0); id <= 15; id++ {
		_, code := node(nil).escrowState(id)
		esc(fmt.Sprintf("escrow %d as the chain holds it", id), id, nil, code)
	}
	otherEscrow := func(r *abci.ResponseQuery) {
		// Another escrow's proof, under this one's key.
		o := lcResponse(t, v.Node.Proofs[rcProofKey(escrow.StoreKey, rcEscrowKey(8), at)])
		r.Value, r.ProofOps = o.Value, o.ProofOps
	}
	esc("another escrow's value and proof under this key", 2, forgedProof(rcEscrowKey(2), otherEscrow), "invalid_proof")
	esc("the amount changed in the value", 2, forgedProof(rcEscrowKey(2), func(r *abci.ResponseQuery) {
		var e escrow.Escrow
		require.NoError(t, proto.Unmarshal(r.Value, &e))
		e.Amount = rcCoins(999_000_000)
		r.Value, _ = proto.Marshal(&e)
	}), "invalid_proof")
	esc("a settled escrow said to be open (a made-up value, another escrow's proof)", 1, forgedProof(rcEscrowKey(1), func(r *abci.ResponseQuery) {
		o := lcResponse(t, v.Node.Proofs[rcProofKey(escrow.StoreKey, rcEscrowKey(2), at)])
		var e escrow.Escrow
		require.NoError(t, proto.Unmarshal(o.Value, &e))
		e.Id = 1
		r.Value, _ = proto.Marshal(&e)
		r.ProofOps = o.ProofOps
	}), "invalid_proof")
	esc("an open escrow said to be gone (no value, another key's proof of absence)", 2, forgedProof(rcEscrowKey(2), func(r *abci.ResponseQuery) {
		o := lcResponse(t, v.Node.Proofs[rcProofKey(escrow.StoreKey, rcEscrowKey(1), at)])
		r.Value, r.ProofOps = nil, o.ProofOps
	}), "invalid_proof")
	esc("the next id lowered so the escrow never existed", 8, forgedProof(escrow.KeyNextID, func(r *abci.ResponseQuery) {
		r.Value = binary.BigEndian.AppendUint64(nil, 3)
	}), "invalid_proof")
	esc("a proof from another height", 2, forgedProof(rcEscrowKey(2), func(r *abci.ResponseQuery) {
		o := b.prove(rcEscrowKey(2), 9)
		*r = o
	}), "wrong_height")

	// ---- escrows a transaction made
	cre := func(name, txName string, over *rcServe, expect string) {
		c := rcCreatedCase{Name: name, Hash: H[txName], Serve: over, Expect: expect}
		got, _, code := node(over).created(c.Hash)
		require.Equal(t, expect, code, name)
		c.Result = got
		v.Created = append(v.Created, c)
	}
	for _, name := range []string{"hire1", "bondSeller", "hire3", "hire4", "bondFake"} {
		cre("the escrow made by "+name, name, nil, "ok")
	}
	cre("a payment makes no escrow", "pay1", nil, "no_escrow_created")
	cre("a transaction that failed", "releaseRefused", nil, "tx_failed")
	cre("the id in the result changed", "hire1", oneResults(5, rcEditResults(t, results(5), func(br *ctypes.ResultBlockResults) {
		r := *br.TxsResults[0]
		r.Data = b.res[5][1].Data
		br.TxsResults[0] = &r
	})), "results_hash_mismatch")

	// ---- settlements
	set := func(name, txName string, id uint64, over *rcServe, expect string) {
		c := rcSettlementCase{Name: name, Hash: H[txName], ID: fmt.Sprint(id), Serve: over, Expect: expect}
		got, _, code := node(over).settlement(c.Hash, id)
		require.Equal(t, expect, code, name)
		c.Result = got
		v.Settlements = append(v.Settlements, c)
	}
	set("released by the payer", "release1", 1, nil, "ok")
	set("refunded by the arbiter", "refund3", 3, nil, "ok")
	set("released by the arbiter", "release9", 9, nil, "ok")
	set("refunded by the payee", "refund10", 10, nil, "ok")
	set("a release of another escrow", "release1", 3, nil, "no_settlement")
	set("a release x/escrow refused", "releaseRefused", 8, nil, "tx_failed")
	set("a release x/escrow refused, passed off as a success", "releaseRefused", 8, oneResults(7, rcEditResults(t, results(7), func(br *ctypes.ResultBlockResults) {
		br.TxsResults[2] = br.TxsResults[0]
	})), "results_hash_mismatch")
	set("not a settlement at all", "hire1", 1, nil, "no_settlement")

	// ---- a job's outcome
	job := func(name string, c rcJobCase, expect string) {
		c.Name, c.Expect = name, expect
		got, code := node(c.Serve).job(c)
		require.Equal(t, expect, code, name)
		c.Result = got
		v.Jobs = append(v.Jobs, c)
	}
	job("released by the buyer", rcJobCase{HireTx: H["hire1"], SettleTx: H["release1"]}, "ok")
	job("released by the buyer, with the job's post", rcJobCase{HireTx: H["hire1"], SettleTx: H["release1"], PostTx: H["post1"], JobID: jobID(1)}, "ok")
	job("refunded by the arbiter", rcJobCase{HireTx: H["hire2"], SettleTx: H["refund3"], PostTx: H["post2"]}, "ok")
	job("released by the arbiter", rcJobCase{HireTx: H["hire5"], SettleTx: H["release9"]}, "ok")
	job("refunded by the seller", rcJobCase{HireTx: H["hire6"], SettleTx: H["refund10"]}, "ok")
	job("still open", rcJobCase{HireTx: H["hire4"]}, "ok")
	job("still open: the hire is the second escrow of its transaction", rcJobCase{HireTx: H["hire4"], JobID: jobID(4), PostTx: H["post4"]}, "ok")
	job("gone at its deadline: the chain's state shows it is settled, not how", rcJobCase{HireTx: H["hire3"]}, "ok")
	job("settled by hand, no settling transaction given, and no later escrow open to prove it gone against", rcJobCase{HireTx: H["hire7"]}, "unprovable_absence")
	job("settled by hand, no settling transaction given", rcJobCase{HireTx: H["hire1"]}, "ok")
	job("another job's id asked for", rcJobCase{HireTx: H["hire1"], JobID: jobID(2)}, "no_hire")
	job("a bond isn't a hire", rcJobCase{HireTx: H["bondSeller"]}, "no_hire")
	job("a payment isn't a hire", rcJobCase{HireTx: H["pay1"]}, "no_escrow_created")
	job("another job's post", rcJobCase{HireTx: H["hire1"], PostTx: H["post2"]}, "not_the_job")
	job("a post that is some other transaction", rcJobCase{HireTx: H["hire1"], PostTx: H["pay1"]}, "not_the_job")
	job("the settling transaction settles another hire", rcJobCase{HireTx: H["hire1"], SettleTx: H["refund3"]}, "no_settlement")
	job("the settling transaction was refused by the chain", rcJobCase{HireTx: H["hire4"], SettleTx: H["releaseRefused"]}, "tx_failed")
	job("a refused release passed off as the buyer's own", rcJobCase{HireTx: H["hire4"], SettleTx: H["releaseRefused"], Serve: oneResults(7, rcEditResults(t, results(7), func(br *ctypes.ResultBlockResults) {
		br.TxsResults[2] = br.TxsResults[0]
	}))}, "results_hash_mismatch")
	job("a refund presented where the hire was released (the result's proof for another transaction)", rcJobCase{HireTx: H["hire1"], SettleTx: H["release1"],
		Serve: oneTx("release1", tx("refund3"))}, "tx_hash_mismatch")

	// ---- bonds
	bond := func(name string, id uint64, sellerWanted string, over *rcServe, expect string) {
		c := rcBondCase{Name: name, ID: fmt.Sprint(id), Seller: sellerWanted, Serve: over, Expect: expect}
		got, code := node(over).bond(c)
		require.Equal(t, expect, code, name)
		c.Result = got
		v.Bonds = append(v.Bonds, c)
	}
	bond("a bond naming an arbiter", 2, "", nil, "ok")
	bond("a bond naming an arbiter, of the seller asked about", 2, seller, nil, "ok")
	bond("a bond an arbiter took from: what it holds now", 5, cheat, nil, "ok")
	bond("a bond naming no arbiter", 6, "", nil, "ok")
	bond("another seller's bond", 2, cheat, nil, "not_the_seller")
	bond("a hire isn't a bond", 8, "", nil, "not_a_bond")
	bond("bond terms on an escrow whose payee has a key: not a bond", 11, "", nil, "not_a_bond")
	bond("a settled escrow", 1, "", nil, "no_bond")
	bond("an id the chain never gave out", 14, "", nil, "no_bond")
	bond("the amount raised in the value", 5, "", forgedProof(rcEscrowKey(5), func(r *abci.ResponseQuery) {
		var e escrow.Escrow
		require.NoError(t, proto.Unmarshal(r.Value, &e))
		e.Amount = rcCoins(500_000_000)
		r.Value, _ = proto.Marshal(&e)
	}), "invalid_proof")
	bond("another seller's bond under this id", 6, "", forgedProof(rcEscrowKey(6), func(r *abci.ResponseQuery) {
		o := lcResponse(t, v.Node.Proofs[rcProofKey(escrow.StoreKey, rcEscrowKey(2), at)])
		r.Value, r.ProofOps = o.Value, o.ProofOps
	}), "invalid_proof")

	// What the chain did, checked here so the cases mean what they say.
	st := func(id uint64) *rcEscrowState {
		s, code := node(nil).escrowState(id)
		require.Equal(t, "ok", code, id)
		return s
	}
	require.True(t, st(2).Open)
	require.False(t, st(1).Open)
	require.False(t, st(4).Open, "the hire with the near deadline is settled by block 15's end block")
	require.Equal(t, "3000000", st(5).Escrow.Amount[0].Amount, "the arbiter's refund took the hire's 2 AETH from the cheat's 5 AETH bond")
	require.Equal(t, "10000000", st(2).Escrow.Amount[0].Amount)
	require.NotEqual(t, uint32(0), b.res[7][2].Code)
	// The honest chain, block by block, by CometBFT's light verifier.
	c := lcCase{Now: v.Now, TrustingPeriodSeconds: v.TrustingPeriodSeconds, MaxClockDriftSeconds: int64(lcDrift / time.Second)}
	for h := int64(2); h <= rcLast; h++ {
		require.NoError(t, lcVerify(b.blocks[h-1], b.blocks[h], c), h)
		require.NoError(t, lcVerify(b.blocks[1], b.blocks[h], c), h)
	}
	return v
}

func TestReceiptVectors(t *testing.T) {
	path := filepath.Join("..", "testdata", "receipts.json")
	v := buildReceipts(t)
	got, err := json.Marshal(v)
	require.NoError(t, err)
	got = append(got, '\n')
	if *update {
		require.NoError(t, os.WriteFile(path, got, 0o644))
		return
	}
	old, err := os.ReadFile(path)
	require.NoError(t, err, "run: go test ./clients/vectors -update-vectors")
	require.True(t, bytes.Equal(old, got), "clients/testdata/receipts.json is stale: go test ./clients/vectors -update-vectors")
}
