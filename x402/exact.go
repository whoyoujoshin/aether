package x402

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"cosmossdk.io/math"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	signingtypes "github.com/cosmos/cosmos-sdk/types/tx/signing"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/wallet"
)

// maxTxBytes bounds the transaction a payload may carry: a one-message
// ML-DSA-44 send is about 4 KB (most of it the 1312-byte key and the
// 2420-byte signature).
const maxTxBytes = 16 << 10

// Chain is what the exact scheme needs from a node.
type Chain interface {
	// Account is the account's number and next sequence; an error if it
	// doesn't exist.
	Account(ctx context.Context, address string) (number, sequence uint64, err error)
	// LatestHeight is the newest block's height.
	LatestHeight(ctx context.Context) (int64, error)
	// Simulate runs the transaction without committing it and returns the
	// gas it used.
	Simulate(ctx context.Context, txBytes []byte) (gasUsed uint64, err error)
	// Broadcast submits it (sync: checked, not yet in a block).
	Broadcast(ctx context.Context, txBytes []byte) (hash string, code uint32, log string, err error)
	// TxResult is the result of a transaction in a block; found is false
	// until it's in one.
	TxResult(ctx context.Context, hash string) (found bool, code uint32, log string, err error)
}

// AccountKeyChain is a Chain that reads the key stored on an account
// (nil if the account has signed nothing yet). With it the facilitator
// applies the chain's own rule (docs/PQ-KEY-ROTATION.md): the key that
// signs for an account is the one stored on it, and only an account with
// no stored key is signed for by the key its address hashes from. After
// a rotation that accepts the new key, whose address isn't the payer's,
// and refuses the retired one, whose address still is. A Chain without it
// accepts only a key whose address is the payer's.
type AccountKeyChain interface {
	AccountPubKey(ctx context.Context, address string) ([]byte, error)
}

// signsFor reports whether pub signs for account (wallet.SignsFor).
func (f *Facilitator) signsFor(ctx context.Context, account string, pub cryptotypes.PubKey) (bool, error) {
	var keys wallet.AccountKeys
	if kc, ok := f.Chain.(AccountKeyChain); ok {
		keys = kc
	}
	return wallet.SignsFor(ctx, keys, account, pub.Bytes())
}

// Facilitator verifies and settles exact payments on one Aether chain.
// It holds no key.
type Facilitator struct {
	ChainID string
	Chain   Chain
	// Claims is the settlement claim store (claims.go), shared by every
	// instance that settles payments to the same payTo. NewFacilitator
	// starts with an in-memory one, which is neither shared nor durable:
	// a deployment sets a FileClaims (or another shared store).
	Claims ClaimStore
	// PollInterval and SettleTimeout bound the wait for a settled
	// transaction to land in a block (defaults 2s and 90s; a requirement's
	// maxTimeoutSeconds, when larger, wins).
	PollInterval  time.Duration
	SettleTimeout time.Duration
	// RebroadcastEvery is how often a claimed transaction that isn't in a
	// block yet, and still can be, is broadcast again (default 10s).
	RebroadcastEvery time.Duration
	// Sponsor, when Granter is set, pays exact-scheme fees through
	// x/feegrant. Off by default: the payer pays, and a granter is refused.
	Sponsor FeeSponsorship
	// RequireTimeout refuses a payment that could be held and broadcast
	// long after the request: one with no timeout_height, or one whose
	// timeout_height is further ahead than the payment's window allows
	// (RequireTimeoutWindow). Off by default, because buyers built before
	// v1.0.24 sign none; Aether's clients have set one since.
	RequireTimeout bool

	sponsorOnce sync.Once
	sponsorLim  *sponsorLimiter
}

// NewFacilitator is a Facilitator for chainID, with an in-memory claim
// store.
func NewFacilitator(chainID string, chain Chain) *Facilitator {
	return &Facilitator{ChainID: chainID, Chain: chain, Claims: NewMemoryClaims()}
}

// Supported is the facilitator's GET /supported answer.
func (f *Facilitator) Supported() SupportedResponse {
	extra := map[string]any{"feeDenom": "uaeth", "feePayer": "payer"}
	if f.Sponsor.enabled() {
		extra = f.Sponsor.ApplyExtra(extra)
	}
	return SupportedResponse{
		Kinds: []SupportedKind{{
			X402Version: Version, Scheme: SchemeExact, Network: Network(f.ChainID),
			Extra: extra,
		}},
		Extensions: []string{},
		Signers:    map[string][]string{},
	}
}

// checked is a payment that passed every check but the chain's.
type checked struct {
	payer   string
	txBytes []byte
	hash    string
}

// Verify checks a payment without settling it.
func (f *Facilitator) Verify(ctx context.Context, p PaymentPayload, req PaymentRequirements) VerifyResponse {
	c, reason := f.check(ctx, p, req)
	if reason != "" {
		return VerifyResponse{InvalidReason: reason, Payer: c.payer}
	}
	return VerifyResponse{IsValid: true, Payer: c.payer}
}

// SettlementIDKey is the requirements' extra field carrying the settlement
// id: chosen by the resource server for one paid request, reused on every
// retry of it, at most MaxSettlementID bytes.
const (
	SettlementIDKey = "settlementId"
	MaxSettlementID = 64
)

// WithSettlementID is req with extra.settlementId set to id, for a settle
// request (never for a PaymentRequired response).
func WithSettlementID(req PaymentRequirements, id string) PaymentRequirements {
	extra := make(map[string]any, len(req.Extra)+1)
	for k, v := range req.Extra {
		extra[k] = v
	}
	extra[SettlementIDKey] = id
	req.Extra = extra
	return req
}

func settlementID(req PaymentRequirements) (string, bool) {
	id, ok := req.Extra[SettlementIDKey].(string)
	return id, ok && id != "" && len(id) <= MaxSettlementID
}

// payloadTx is the transaction a payload carries and its hash.
func payloadTx(p PaymentPayload) ([]byte, string, bool) {
	var ep ExactPayload
	if err := json.Unmarshal(p.Payload, &ep); err != nil || ep.Transaction == "" {
		return nil, "", false
	}
	bz, err := base64.StdEncoding.DecodeString(ep.Transaction)
	if err != nil || len(bz) == 0 || len(bz) > maxTxBytes {
		return nil, "", false
	}
	return bz, TxHash(bz), true
}

// Settle settles a payment under the claim protocol (the spec's
// Settlement section). The first settlement of a transaction verifies it,
// claims it and broadcasts it; a retry of that same settlement (the same
// settlement id and requirements) reconciles the claim with the chain and
// returns its outcome; any other settlement of the transaction is refused
// with ReasonSettlementClaimed and names no transaction. Success names the
// transaction only to its own settlement.
func (f *Facilitator) Settle(ctx context.Context, p PaymentPayload, req PaymentRequirements) SettleResponse {
	network := Network(f.ChainID)
	fail := func(payer, reason, hash string) SettleResponse {
		return SettleResponse{ErrorReason: reason, Payer: payer, Transaction: hash, Network: network}
	}
	if p.X402Version != Version {
		return fail("", ReasonVersion, "")
	}
	id, ok := settlementID(req)
	if !ok {
		return fail("", ReasonRequirements, "")
	}
	txBytes, hash, ok := payloadTx(p)
	if !ok {
		return fail("", ReasonPayload, "")
	}
	intent, err := Intent(req)
	if err != nil {
		return fail("", ReasonRequirements, "")
	}
	claims := f.Claims
	if claims == nil {
		return fail("", ReasonUnexpectedSettle, "")
	}
	for attempt := 0; attempt < 3; attempt++ {
		c, found, err := claims.Get(ctx, network, hash)
		if err != nil {
			return fail("", ReasonUnexpectedSettle, "")
		}
		if found {
			if c.SettlementID != id || c.Intent != intent {
				return fail(c.Payer, ReasonSettlementClaimed, "")
			}
			// The same settlement again: not verified again (once the
			// transaction is in a block, verification refuses it); the
			// claim's outcome is what counts.
			return f.reconcile(ctx, c, txBytes, req, time.Time{})
		}
		chk, reason := f.check(ctx, p, req)
		if reason != "" {
			// Another instance may have claimed and settled this payment
			// while this one checked it (its transaction landing moves the
			// payer's sequence, so the check refuses it): look again, and
			// let that claim's outcome answer.
			if _, found, gerr := claims.Get(ctx, network, hash); gerr == nil && found {
				continue
			}
			return fail(chk.payer, reason, "")
		}
		created, ok, err := claims.Create(ctx, Claim{
			Network: network, TxHash: hash, SettlementID: id, Intent: intent, State: ClaimPending, Payer: chk.payer,
		})
		if err != nil {
			return fail(chk.payer, ReasonUnexpectedSettle, "")
		}
		if !ok {
			continue // another settlement claimed it first: look again
		}
		_, code, log, err := f.Chain.Broadcast(ctx, txBytes)
		if err == nil && code != 0 && !alreadyKnown(code, log) {
			// Refused at CheckTx: it can't be included as it stands.
			reason := rejectReason(log)
			if serr := claims.SetState(ctx, network, hash, ClaimFailed, reason); serr != nil {
				return fail(chk.payer, ReasonUnexpectedSettle, "")
			}
			return fail(chk.payer, reason, "")
		}
		// Accepted, already known (this claim's own transaction), or no
		// answer: whether it lands is the chain's to say.
		return f.reconcile(ctx, created, txBytes, req, time.Now())
	}
	return fail("", ReasonUnexpectedSettle, "")
}

// alreadyKnown is CheckTx saying the node already has these bytes, in its
// mempool or its cache: with the claim held, that is this claim's own
// earlier broadcast (or the payer's), not a refusal.
func alreadyKnown(code uint32, log string) bool {
	return code == 19 || strings.Contains(log, "already exists in cache") || strings.Contains(log, "already in mempool")
}

// cannotBeIncludedAfter is how many polls in a row must find the
// transaction neither in a block nor includable before the claim fails:
// a node may index a block's transactions a moment after its account
// state moves.
const cannotBeIncludedAfter = 3

// reconcile follows a claim to its outcome (the spec's step 4) and
// responds (step 5). lastSent is when this call broadcast the transaction
// (zero: not yet, so it may rebroadcast at once).
func (f *Facilitator) reconcile(ctx context.Context, c Claim, txBytes []byte, req PaymentRequirements, lastSent time.Time) SettleResponse {
	network := Network(f.ChainID)
	fail := func(reason, hash string) SettleResponse {
		return SettleResponse{ErrorReason: reason, Payer: c.Payer, Transaction: hash, Network: network}
	}
	success := func() SettleResponse {
		return SettleResponse{Success: true, Payer: c.Payer, Transaction: c.TxHash, Network: network, Amount: req.Amount}
	}
	setFailed := func(reason string) SettleResponse {
		if err := f.Claims.SetState(ctx, network, c.TxHash, ClaimFailed, reason); err != nil {
			return fail(ReasonUnexpectedSettle, c.TxHash)
		}
		return fail(reason, c.TxHash)
	}
	switch c.State {
	case ClaimSettled:
		return success()
	case ClaimFailed:
		reason := c.Reason
		if reason == "" {
			reason = ReasonSettlementRejected
		}
		return fail(reason, c.TxHash)
	}

	timeout := f.SettleTimeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	if t := time.Duration(req.MaxTimeoutSeconds) * time.Second; t > timeout {
		timeout = t
	}
	poll := f.PollInterval
	if poll <= 0 {
		poll = 2 * time.Second
	}
	every := f.RebroadcastEvery
	if every <= 0 {
		every = 10 * time.Second
	}
	payer, seq, timeoutHeight, factsErr := txFacts(txBytes)
	deadline := time.Now().Add(timeout)
	stuck := 0
	for {
		found, code, log, err := f.Chain.TxResult(ctx, c.TxHash)
		switch {
		case err == nil && found && code == 0:
			if err := f.Claims.SetState(ctx, network, c.TxHash, ClaimSettled, ""); err != nil {
				return fail(ReasonUnexpectedSettle, c.TxHash)
			}
			return success()
		case err == nil && found:
			return setFailed(rejectReason(log))
		case err == nil && factsErr == nil:
			// Not in a block. It can still be, while the payer's sequence
			// hasn't passed it and its timeout height isn't reached.
			if reason := f.excluded(ctx, payer, seq, timeoutHeight); reason != "" {
				if stuck++; stuck >= cannotBeIncludedAfter {
					return setFailed(reason)
				}
			} else {
				stuck = 0
				if time.Since(lastSent) >= every {
					_, _, _, _ = f.Chain.Broadcast(ctx, txBytes)
					lastSent = time.Now()
				}
			}
		}
		if time.Now().After(deadline) {
			// The claim stays pending: a retry of this settlement
			// reconciles it again; no other settlement ever can.
			return fail(ReasonTransactionState, c.TxHash)
		}
		select {
		case <-ctx.Done():
			return fail(ReasonUnexpectedSettle, c.TxHash)
		case <-time.After(poll):
		}
	}
}

// excluded is why a transaction not in a block never can be, or "" while
// it still can (or the node can't say).
func (f *Facilitator) excluded(ctx context.Context, payer string, seq, timeoutHeight uint64) string {
	if _, next, err := f.Chain.Account(ctx, payer); err == nil && next > seq {
		return ReasonSequence // the payer's sequence moved past it
	}
	if timeoutHeight != 0 {
		if h, err := f.Chain.LatestHeight(ctx); err == nil && uint64(h) >= timeoutHeight {
			return ReasonExpired
		}
	}
	return ""
}

// txFacts reads what reconciling needs from a transaction: the payer (the
// send's sender), the signer's sequence and the timeout height.
func txFacts(txBytes []byte) (payer string, seq, timeoutHeight uint64, err error) {
	var raw txtypes.TxRaw
	var body txtypes.TxBody
	var auth txtypes.AuthInfo
	if err = raw.Unmarshal(txBytes); err != nil {
		return
	}
	if err = body.Unmarshal(raw.BodyBytes); err != nil {
		return
	}
	if err = auth.Unmarshal(raw.AuthInfoBytes); err != nil {
		return
	}
	if len(body.Messages) != 1 || len(auth.SignerInfos) != 1 {
		return "", 0, 0, fmt.Errorf("x402: not a one-message, one-signer transaction")
	}
	var msg sdk.Msg
	if err = encoding().InterfaceRegistry.UnpackAny(body.Messages[0], &msg); err != nil {
		return
	}
	send, ok := msg.(*banktypes.MsgSend)
	if !ok {
		return "", 0, 0, fmt.Errorf("x402: not a send")
	}
	return send.FromAddress, auth.SignerInfos[0].Sequence, body.TimeoutHeight, nil
}

func rejectReason(log string) string {
	if strings.Contains(log, "insufficient funds") {
		return ReasonInsufficientFunds
	}
	if strings.Contains(log, "insufficient fee") {
		return ReasonFee // below the node's minimum gas price
	}
	if strings.Contains(log, "out of gas") {
		return ReasonGas
	}
	if strings.Contains(log, "account sequence mismatch") || strings.Contains(log, "incorrect account sequence") {
		return ReasonSequence
	}
	return ReasonSettlementRejected
}

// check runs every check on a payment. It returns the payer whenever the
// transaction got far enough to name one.
func (f *Facilitator) check(ctx context.Context, p PaymentPayload, req PaymentRequirements) (checked, string) {
	var c checked
	network := Network(f.ChainID)
	if p.X402Version != Version {
		return c, ReasonVersion
	}
	if req.Scheme != SchemeExact || p.Accepted.Scheme != SchemeExact {
		return c, ReasonScheme
	}
	if req.Network != network || p.Accepted.Network != network {
		return c, ReasonNetwork
	}
	amount, ok := math.NewIntFromString(req.Amount)
	if !ok || !amount.IsPositive() || sdk.ValidateDenom(req.Asset) != nil {
		return c, ReasonRequirements
	}
	if _, err := sdk.AccAddressFromBech32(req.PayTo); err != nil {
		return c, ReasonRequirements
	}
	// This binding doesn't implement the exact scheme's optional
	// extra.splits extension, so it refuses requirements carrying it rather
	// than settling the whole amount to payTo (the scheme's MUST).
	if hasSplits(req.Extra) || hasSplits(p.Accepted.Extra) {
		return c, ReasonRequirements
	}
	// The client must have paid what this resource asks, not what an
	// earlier or different 402 offered.
	if p.Accepted.Amount != req.Amount || p.Accepted.Asset != req.Asset || p.Accepted.PayTo != req.PayTo {
		return c, ReasonAcceptedMismatch
	}

	var ep ExactPayload
	if err := json.Unmarshal(p.Payload, &ep); err != nil || ep.Transaction == "" {
		return c, ReasonPayload
	}
	txBytes, err := base64.StdEncoding.DecodeString(ep.Transaction)
	if err != nil || len(txBytes) == 0 || len(txBytes) > maxTxBytes {
		return c, ReasonPayload
	}
	c.txBytes = txBytes
	c.hash = TxHash(txBytes)

	enc := encoding()
	// The chain's own decoder: anything it would refuse (unknown fields,
	// bad encoding) is refused here too.
	if _, err := enc.TxConfig.TxDecoder()(txBytes); err != nil {
		return c, ReasonTransaction
	}
	var raw txtypes.TxRaw
	var body txtypes.TxBody
	var auth txtypes.AuthInfo
	if raw.Unmarshal(txBytes) != nil || body.Unmarshal(raw.BodyBytes) != nil || auth.Unmarshal(raw.AuthInfoBytes) != nil {
		return c, ReasonTransaction
	}

	// Exactly one message: a bank send of exactly the amount to payTo.
	if len(body.Messages) != 1 || len(body.ExtensionOptions) != 0 || len(body.NonCriticalExtensionOptions) != 0 {
		return c, ReasonMessage
	}
	var msg sdk.Msg
	if err := enc.InterfaceRegistry.UnpackAny(body.Messages[0], &msg); err != nil {
		return c, ReasonMessage
	}
	send, ok := msg.(*banktypes.MsgSend)
	if !ok {
		return c, ReasonMessage
	}
	c.payer = send.FromAddress
	if send.ToAddress != req.PayTo {
		return c, ReasonRecipientMismatch
	}
	if !send.Amount.Equal(sdk.NewCoins(sdk.NewCoin(req.Asset, amount))) {
		return c, ReasonAmountMismatch
	}
	if _, err := sdk.AccAddressFromBech32(send.FromAddress); err != nil {
		return c, ReasonMessage
	}

	// One signer, the payer's own ML-DSA key, in direct mode.
	if len(auth.SignerInfos) != 1 || len(raw.Signatures) != 1 || auth.SignerInfos[0].PublicKey == nil {
		return c, ReasonSigner
	}
	si := auth.SignerInfos[0]
	if si.ModeInfo == nil || si.ModeInfo.GetSingle() == nil || si.ModeInfo.GetSingle().Mode != signingtypes.SignMode_SIGN_MODE_DIRECT {
		return c, ReasonSigner
	}
	var pub cryptotypes.PubKey
	if err := enc.InterfaceRegistry.UnpackAny(si.PublicKey, &pub); err != nil {
		return c, ReasonSigner
	}
	if _, ok := pub.(*mldsa.PubKey); !ok {
		return c, ReasonSigner
	}
	if ok, err := f.signsFor(ctx, send.FromAddress, pub); err != nil {
		return c, ReasonUnexpectedVerify
	} else if !ok {
		return c, ReasonSigner
	}
	// The payer pays the fee, unless this facilitator sponsors it
	// (x/feegrant) and the offer named that granter.
	if reason := f.checkFee(ctx, auth.Fee, send.FromAddress, req, p.Accepted); reason != "" {
		return c, reason
	}

	if body.TimeoutHeight == 0 && f.RequireTimeout {
		return c, ReasonTimeout
	}
	if body.TimeoutHeight != 0 {
		h, err := f.Chain.LatestHeight(ctx)
		if err != nil {
			return c, ReasonUnexpectedVerify
		}
		if body.TimeoutHeight <= uint64(h) {
			return c, ReasonExpired
		}
		if f.RequireTimeout && body.TimeoutHeight > RequireTimeoutLimit(h, req.MaxTimeoutSeconds) {
			return c, ReasonTimeout
		}
	}

	// The signature, over the same bytes the chain checks, with the
	// account number from the chain; and a sequence not yet used.
	number, sequence, err := f.Chain.Account(ctx, send.FromAddress)
	if err != nil {
		return c, ReasonInsufficientFunds // no account: it has never held anything
	}
	// A sequence below the account's is already used. One above it is
	// fine while the payer's earlier transactions wait in the mempool: the
	// simulation below sees those and refuses a real gap.
	if si.Sequence < sequence {
		return c, ReasonSequence
	}
	doc := txtypes.SignDoc{BodyBytes: raw.BodyBytes, AuthInfoBytes: raw.AuthInfoBytes, ChainId: f.ChainID, AccountNumber: number}
	signBytes, err := doc.Marshal()
	if err != nil {
		return c, ReasonUnexpectedVerify
	}
	if !pub.VerifySignature(signBytes, raw.Signatures[0]) {
		return c, ReasonSignature
	}

	// Last, the chain itself: balance for the amount and the fee. The node
	// simulates without a gas limit, so the limit is checked here; a tx
	// short of gas would land in a block, charge its fee and pay nothing.
	gasUsed, err := f.Chain.Simulate(ctx, txBytes)
	if err != nil {
		return c, rejectReason(err.Error())
	}
	if gasUsed > auth.Fee.GasLimit {
		return c, ReasonGas
	}
	// Count a sponsored payment only after every other check passed, so a
	// refused payload cannot burn the payer's allowance of sponsored fees.
	if auth.Fee.Granter != "" && !f.sponsorAllow(c.payer, c.hash) {
		return c, ReasonFee
	}
	return c, ""
}

// TxHash is a transaction's hash as the chain names it (uppercase hex SHA-256).
func TxHash(txBytes []byte) string {
	return fmt.Sprintf("%X", sha256.Sum256(txBytes))
}

var (
	encOnce sync.Once
	encCfg  app.EncodingConfig
)

func encoding() app.EncodingConfig {
	encOnce.Do(func() { encCfg = app.MakeEncodingConfig() })
	return encCfg
}

// hasSplits reports whether extra asks for the splits extension: a
// non-empty splits array, or a splits value that isn't an array at all.
func hasSplits(extra map[string]any) bool {
	v, ok := extra["splits"]
	if !ok || v == nil {
		return false
	}
	arr, ok := v.([]any)
	return !ok || len(arr) > 0
}
