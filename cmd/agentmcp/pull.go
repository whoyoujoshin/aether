package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// fetch_paid's pull path (aether-pull, package paywall): grant the
// seller a capped, expiring allowance on chain, payable only to it, then
// pay per request by signing it -- no block wait, and nothing deposited:
// the seller collects what the agent owes from its own account later.
// Opt-in per call with pullAllowance. Needs the agent's own funds, so
// not in grant mode.

const (
	// pullGrantDays is how long an allowance this agent grants lasts.
	pullGrantDays = 7
	// pullGrantRenewWithin: an allowance expiring sooner is renewed.
	pullGrantRenewWithin = 24 * time.Hour
	sendKindPullGrant    = "pull-grant"
)

func pullGrantKey(grantee string) string { return "pull-grant/" + grantee }

// The daily limit and allowances (audit3 WAL-6).
//
// An allowance is an on-chain grant the seller can draw in full, whenever
// it likes, without this agent signing anything more. So it is counted
// against the rolling 24 h limit when it is granted, all of it, like a
// prepaid deposit: before, only each request's price was counted, and an
// agent steered to N pull services could commit N times the
// per-transaction limit in a day.
//
// Requests paid under an allowance counted this way are not counted
// again: pullAllowance.Left is what remains of the counted amount, and a
// request's price comes off it. A request this state has no counted
// allowance for (one granted by an agentmcp from before this, or with
// another state file), or one whose price is more than what's left, is
// counted by itself as before.
//
// What the code can't know, it counts on the safe side:
//   - a new allowance to the same grantee replaces the old one on chain;
//     it is counted in full, and the old one's count stays in the window
//     until it is 24 h old (the seller may have collected all of it);
//   - an allowance the owner revokes, or one the seller never draws,
//     stays counted until it is 24 h old: agentmcp doesn't watch for
//     either;
//   - an allowance whose transaction was refused or failed in its block
//     is not counted (its count is released).
type pullAllowance struct {
	PayTo  string `json:"payTo"`           // the only account it pays
	Denom  string `json:"denom,omitempty"` // "" for AETH
	Left   int64  `json:"left"`            // of the counted amount, not yet used by requests
	TxHash string `json:"txHash"`          // the grant; also its spend event's tag
	// Expires is when the grant ends on chain.
	Expires time.Time `json:"expires"`
}

// countedAllowance is the allowance to grantee that was counted against
// the daily limit and still covers price to payTo, or nil.
func (st *agentState) countedAllowance(grantee, payTo string, asset wallet.Asset, price math.Int, now time.Time) *pullAllowance {
	pa := st.PullAllowances[grantee]
	if pa == nil || pa.PayTo != payTo || pa.Denom != recordDenom(asset) || !pa.Expires.After(now) || !price.IsInt64() || pa.Left < price.Int64() {
		return nil
	}
	return pa
}

// dropAllowance forgets a counted allowance whose grant didn't happen
// (refused, or failed in its block) and releases its count.
func (st *agentState) dropAllowance(grantee, txHash string) {
	if pa := st.PullAllowances[grantee]; pa != nil && pa.TxHash == txHash {
		delete(st.PullAllowances, grantee)
	}
	st.releaseSpend(txHash)
}

// pullGrantMemo describes an allowance in the owner's approval request.
func pullGrantMemo(payTo string) string { return "aether-pull allowance, payable only to " + payTo }

func fetchPull(ctx context.Context, in fetchPaidInput, method string, req paywall.PaymentRequirements, asset wallet.Asset, maxAmount, allowance math.Int) (fetchPaidOutput, error) {
	price, err := wallet.ParseUaeth(req.MaxAmountRequired)
	if err != nil {
		return fetchPaidOutput{}, newError(codePaymentUnsupported, "the server's price is invalid: "+err.Error())
	}
	if price.GT(maxAmount) {
		return fetchPaidOutput{}, newError(codePriceExceedsMax, fmt.Sprintf("the server asks %s (%s%s) per request; your maxAmount is %s. Nothing was paid", asset.Format(price), price, asset.BaseUnit, asset.Format(maxAmount)))
	}
	if _, err := sdk.AccAddressFromBech32(req.Extra.Grantee); err != nil {
		return fetchPaidOutput{}, newError(codePaymentUnsupported, fmt.Sprintf("the server's pull grantee %q is not a valid address", req.Extra.Grantee))
	}
	if _, err := sdk.AccAddressFromBech32(req.PayTo); err != nil {
		return fetchPaidOutput{}, newError(codePaymentUnsupported, fmt.Sprintf("the server's payTo %q is not a valid address", req.PayTo))
	}
	if allowance.LT(price) {
		return fetchPaidOutput{}, newError(codeInvalidArgument, fmt.Sprintf("pullAllowance %s doesn't cover one request (%s)", asset.Format(allowance), asset.Format(price)))
	}
	w, err := newWallet()
	if err != nil {
		return fetchPaidOutput{}, err
	}
	agent, err := getOrCreateAgentAccount(w)
	if err != nil {
		return fetchPaidOutput{}, err
	}
	u, _ := url.Parse(in.URL)
	path := u.Path
	if path == "" {
		path = "/"
	}
	requestID := requestIDFor(in.IdempotencyKey)
	var grantTx string // an allowance granted by this call
	spendTag := "pull:" + req.PayTo + "/" + requestID

	attempt := func() (*httpResult, error) {
		// Each request is money leaving this account once it's
		// collected. Under an allowance that was counted against the
		// daily limit when it was granted, it is already counted;
		// otherwise it counts now.
		stateMu.Lock()
		st, err := loadState()
		if err == nil && !st.hasSpend(spendTag) && st.countedAllowance(req.Extra.Grantee, req.PayTo, asset, price, time.Now()) == nil {
			err = checkLimits(st, asset, price)
		}
		stateMu.Unlock()
		if err != nil {
			return nil, err
		}
		header, err := paywall.EncodePullPayment(agent.Address, paywall.RequestFields{
			Network: chainID, PayTo: req.PayTo, Host: u.Host, Method: method, Path: path, Body: []byte(in.Body),
			MaxPrice: price, Timestamp: time.Now().Unix(), RequestID: requestID,
		}, func(msg []byte) ([]byte, []byte, error) { return w.SignBytes(accountName, msg) })
		if err != nil {
			return nil, err
		}
		return doHTTP(ctx, in, method, header)
	}
	paid := func(res *httpResult) (fetchPaidOutput, error) {
		if res.status < 500 {
			stateMu.Lock()
			st, err := loadState()
			if err == nil && !st.hasSpend(spendTag) {
				now, count := time.Now(), price.Int64()
				if pa := st.countedAllowance(req.Extra.Grantee, req.PayTo, asset, price, now); pa != nil {
					// Part of the allowance already counted: nothing
					// more against the limit. The zero event keeps a
					// retry of this request from coming off it twice.
					pa.Left -= count
					count = 0
				}
				st.Events = append(st.Events, newSpend(now, asset, count, spendTag))
				err = st.save()
			}
			stateMu.Unlock()
			if err != nil {
				return fetchPaidOutput{}, err
			}
		}
		out := res.output("paid")
		out.Payment = &fetchPaymentDTO{Scheme: paywall.SchemePull, Amount: newAssetAmountDTO(asset, price), PayTo: req.PayTo, GrantTxHash: grantTx}
		var s paywall.SettlementResponse
		if paywall.DecodeHeader(res.header.Get(paywall.HeaderPaymentResponse), &s) == nil {
			if owed, ok := math.NewIntFromString(s.Owed); ok {
				o := newAssetAmountDTO(asset, owed)
				out.Payment.Owed = &o
			}
			if left, ok := math.NewIntFromString(s.Allowance); ok {
				a := newAssetAmountDTO(asset, left)
				out.Payment.Allowance = &a
			}
		}
		out.Receipt = recordPurchase(purchase{u: u, method: method, payTo: req.PayTo, scheme: paywall.SchemePull, payer: agent.Address,
			payment: requestID, amount: price, asset: asset, reqBody: []byte(in.Body), res: res})
		return out, nil
	}

	for round := 0; ; round++ {
		res, err := attempt()
		if err != nil {
			return fetchPaidOutput{}, err
		}
		if res.status != http.StatusPaymentRequired {
			return paid(res)
		}
		_, reason, _ := quote(res)
		switch reason {
		case paywall.ErrNoGrant, paywall.ErrGrantTooLow, paywall.ErrPullUnpaid:
		default:
			return fetchPaidOutput{}, refusedAfterPayment(reason, res, "")
		}
		if round > 0 {
			return fetchPaidOutput{}, newError(codePaymentRejected, "the server still refuses after granting an allowance: "+reason)
		}
		// The server says what's owed but not yet collected; the new
		// allowance must cover that and this request.
		if offer, ok := quoteScheme(res, paywall.SchemePull, asset); ok {
			if owed, ok := math.NewIntFromString(offer.Extra.Owed); ok && allowance.LT(owed.Add(price)) {
				return fetchPaidOutput{}, newError(codeInvalidArgument, fmt.Sprintf("you owe this service %s not yet collected; pullAllowance must be at least %s", asset.Format(owed), asset.Format(owed.Add(price))))
			}
		}
		out, hash, done, err := ensurePullGrant(ctx, w, agent.Address, req, asset, allowance, in.TimeoutSeconds)
		if err != nil || done {
			return out, err
		}
		grantTx = hash
	}
}

// ensurePullGrant makes sure an allowance of `allowance` to the seller's
// grantee is on chain, granting one if needed. done is true when the
// caller should return out as is (approval or confirmation pending).
func ensurePullGrant(ctx context.Context, w *wallet.Wallet, agent string, req paywall.PaymentRequirements, asset wallet.Asset, allowance math.Int, timeoutSeconds int) (out fetchPaidOutput, hash string, done bool, err error) {
	out, done, err = ensurePullGrantTx(ctx, w, agent, req, asset, allowance, timeoutSeconds, &hash)
	return out, hash, done, err
}

func ensurePullGrantTx(ctx context.Context, w *wallet.Wallet, agent string, req paywall.PaymentRequirements, asset wallet.Asset, allowance math.Int, timeoutSeconds int, hash *string) (out fetchPaidOutput, done bool, err error) {
	grantee, key := req.Extra.Grantee, pullGrantKey(req.Extra.Grantee)
	pending := func(hash, msg string) (fetchPaidOutput, bool, error) {
		return fetchPaidOutput{Status: "payment_pending", Message: msg,
			Payment: &fetchPaymentDTO{Scheme: paywall.SchemePull, Amount: newAssetAmountDTO(asset, allowance), PayTo: req.PayTo, GrantTxHash: hash}}, true, nil
	}
	c, err := dialChain()
	if err != nil {
		return out, false, err
	}
	defer c.close()

	stateMu.Lock()
	st, err := loadState()
	if err != nil {
		stateMu.Unlock()
		return out, false, err
	}
	rec := st.Sends[key]
	if rec != nil {
		// An allowance already signed: follow it up, never sign another
		// while it might still land.
		stat, _, err := chainStatus(c, rec.TxHash)
		if err != nil {
			stateMu.Unlock()
			return out, false, err
		}
		if stat == statusPending {
			bz, _ := base64.StdEncoding.DecodeString(rec.TxBase64)
			if res, err := c.broadcast(wallet.SignedTx{Bytes: bz}); err == nil && (res.Code == 0 || res.Code == codeTxInMempool) {
				rec.Accepted = true
				_ = st.save()
			}
			stateMu.Unlock()
			*hash = rec.TxHash
			return awaitPullGrant(ctx, c, grantee, rec.TxHash, timeoutSeconds, pending)
		}
		// Settled (confirmed, then used up or replaced; or failed):
		// a new allowance may be granted. One that failed in its block
		// granted nothing: its count against the daily limit goes.
		if stat == statusFailed {
			st.dropAllowance(grantee, rec.TxHash)
		}
		delete(st.Sends, key)
	}
	l, err := limitsFor(asset)
	if err != nil {
		stateMu.Unlock()
		return out, false, err
	}
	if !allowance.IsInt64() || allowance.Int64() > l.perTx {
		stateMu.Unlock()
		return out, false, newError(codePerTxLimit, fmt.Sprintf("a %s allowance exceeds the per-transaction limit of %s; ask for a smaller pullAllowance", asset.Format(allowance), asset.Format(math.NewInt(l.perTx))))
	}
	// The seller can draw all of it: it counts against the rolling 24 h
	// limit now, in full (see pullAllowance). Checked before the owner is
	// asked, and again here on the call that signs.
	if now := time.Now(); st.spentInWindow(now, asset.Denom)+allowance.Int64() > l.daily {
		err := dailyLimitError(st, now, asset, allowance.Int64())
		stateMu.Unlock()
		return out, false, err
	}
	// Granting an allowance commits up to its amount: the owner approves
	// it like a payment of that much.
	// The approval is bound to the asset; AETH keeps its original key so
	// approvals made before USDC existed still match.
	gateKey := key + "/" + allowance.String()
	if recordDenom(asset) != "" {
		gateKey += asset.BaseUnit
	}
	gate := sendAethInput{To: grantee, Amount: allowance.String() + asset.BaseUnit, Memo: pullGrantMemo(req.PayTo), IdempotencyKey: gateKey}
	if proceed, p, err := approvalGate(st, agent, gate, asset, allowance); !proceed {
		stateMu.Unlock()
		if err != nil {
			return out, false, err
		}
		return fetchPaidOutput{Status: "approval_pending", ApprovalID: p.ApprovalID, Message: "granting this service a " + asset.Format(allowance) + " allowance needs the owner's approval: " + p.Message,
			Payment: &fetchPaymentDTO{Scheme: paywall.SchemePull, Amount: newAssetAmountDTO(asset, allowance), PayTo: req.PayTo}}, true, nil
	}
	accNum, chainSeq, err := c.accountInfo(agent)
	if status.Code(err) == codes.NotFound {
		stateMu.Unlock()
		return out, false, newError(codeAccountNotFound, fmt.Sprintf("the agent account %s doesn't exist on chain yet: send it some %s first", agent, asset.Symbol))
	}
	if err != nil {
		stateMu.Unlock()
		return out, false, err
	}
	grantExpires := time.Now().Add(pullGrantDays * 24 * time.Hour)
	msg, err := wallet.SendGrantMsg(agent, grantee, sdk.NewCoins(sdk.NewCoin(asset.Denom, allowance)), []string{req.PayTo}, grantExpires)
	if err != nil {
		stateMu.Unlock()
		return out, false, newError(codePaymentUnsupported, err.Error())
	}
	fees, err := c.fee(agentTxGas, asset.Denom)
	if err != nil {
		stateMu.Unlock()
		return out, false, err
	}
	seq := st.nextSequence(agent, chainSeq)
	signed, err := w.BuildAndSignMsgTx(accountName, msg, wallet.TxParams{
		ChainID: chainID, AccountNumber: accNum, Sequence: seq, GasLimit: agentTxGas,
		Fees: fees,
	})
	if err != nil {
		stateMu.Unlock()
		return out, false, fmt.Errorf("failed to sign the allowance: %w", err)
	}
	rec = &sendRecord{Kind: sendKindPullGrant, From: agent, To: grantee, Amount: allowance.String(), Denom: recordDenom(asset), Memo: pullGrantMemo(req.PayTo),
		TxHash: wallet.TxHash(signed), TxBase64: base64.StdEncoding.EncodeToString(signed.Bytes), Sequence: seq, CreatedAt: time.Now()}
	st.Sends[key] = rec
	consumeApproval(st, gate.IdempotencyKey)
	// Counted against the daily limit from the moment it is signed; an
	// earlier allowance to this grantee is replaced on chain, and its own
	// count stays until it is 24 h old.
	st.Events = append(st.Events, newSpend(rec.CreatedAt, asset, allowance.Int64(), rec.TxHash))
	if st.PullAllowances == nil {
		st.PullAllowances = map[string]*pullAllowance{}
	}
	st.PullAllowances[grantee] = &pullAllowance{PayTo: req.PayTo, Denom: recordDenom(asset), Left: allowance.Int64(), TxHash: rec.TxHash, Expires: grantExpires}
	// Recorded before it's broadcast: a retry re-sends these bytes.
	if err := st.save(); err != nil {
		stateMu.Unlock()
		return out, false, fmt.Errorf("failed to record the allowance before sending (nothing was sent): %w", err)
	}
	res, err := c.broadcast(signed)
	if err == nil && res.Code != 0 && res.Code != codeTxInMempool {
		noteSequenceRefusal(rec.From, res.Code, res.RawLog)
		delete(st.Sends, key)
		st.dropAllowance(grantee, rec.TxHash) // refused: nothing was granted
		_ = st.save()
		stateMu.Unlock()
		return out, false, newError(chainErrorCode(res.Codespace, res.Code, res.RawLog, codeTxRejected), "the allowance was rejected: "+res.RawLog)
	}
	if err == nil {
		rec.Accepted = true
		_ = st.save()
	}
	stateMu.Unlock()
	if err != nil {
		e := newError(codeBroadcastUncertain, fmt.Sprintf("broadcasting the allowance failed (%v); call fetch_paid again with the same idempotencyKey -- it re-sends the same one", err))
		e.TxHash = rec.TxHash
		return out, false, e
	}
	notify("pull_allowance_granted", map[string]any{"grantee": grantee, "payTo": req.PayTo, "allowance": newAssetAmountDTO(asset, allowance), "txHash": rec.TxHash})
	*hash = rec.TxHash
	return awaitPullGrant(ctx, c, grantee, rec.TxHash, timeoutSeconds, pending)
}

func awaitPullGrant(ctx context.Context, c chain, grantee, hash string, timeoutSeconds int, pending func(hash, msg string) (fetchPaidOutput, bool, error)) (fetchPaidOutput, bool, error) {
	if timeoutSeconds <= 0 {
		timeoutSeconds = defaultFetchWait
	}
	confirmed, err := awaitTransaction(ctx, c, hash, time.Now().Add(clampWait(timeoutSeconds)))
	if err != nil {
		return fetchPaidOutput{}, false, err
	}
	switch confirmed.Status {
	case statusPending:
		return pending(hash, "granted this service an allowance, not in a block yet. Call fetch_paid again with the same idempotencyKey to continue -- it won't grant again")
	case statusFailed:
		// Nothing was granted: it no longer counts against the limit.
		stateMu.Lock()
		if st, err := loadState(); err == nil {
			st.dropAllowance(grantee, hash)
			_ = st.save()
		}
		stateMu.Unlock()
		e := newError(confirmed.ErrorCode, "the allowance failed on chain: "+confirmed.RawLog)
		e.TxHash = hash
		return fetchPaidOutput{}, false, e
	}
	return fetchPaidOutput{}, false, nil
}
