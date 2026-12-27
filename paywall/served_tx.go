package paywall

import (
	"strings"
	"time"
)

// One on-chain transaction buys one response.
//
// Each scheme keeps its own record of what it served: the memo scheme
// its invoice, the exact scheme "exact:<service>:<hash>". Neither says
// anything to the other, so a send that satisfies two of them (an exact
// payment carrying an invoice's memo; one signed payment shown to two
// paywalls with one payee and price) was honoured once by each. Every
// path that serves a response for a transaction a buyer names therefore
// also claims one record keyed by the transaction's hash alone, shared by
// every scheme of a paywall and by every paywall using the same store
// (all endpoints of one gateway; cmd/paywall processes sharing
// --settlement-claims). It is released, with the scheme's own record,
// only when the response was not served.
//
// The record lives in Config.ServedTx if set, else in the store that never
// forgets (Exact.Redeemed, else the configured Store, else an in-process
// permanent one): a transaction stays on chain for ever, so the record of
// it must too.
//
// A prepaid deposit claims the same record before it is credited
// (creditDeposit). Its memo ("prepaid:<service>:<address>") can be neither
// an invoice's memo nor an exact payment's empty one, so today no send is
// both a deposit and a per-request payment; the claim makes that hold
// whatever the memo rules become, and it stops two paywalls that were
// given one service name, one payee and separate ledgers from each
// crediting the same deposit. A deposit's claim names the ledger that
// made it (ownedRedeemer), so that ledger, and no other, may finish a
// credit a crash interrupted.
//
// The other schemes need none: pull and upto payments are collected by
// the seller, not named by the buyer; an EVM authorization is on another
// chain and is redeemed by payer and nonce.

// servedTxForever is the until a served-tx record is stored with, for a
// store that honours until: far enough that it is never pruned.
var servedTxForever = time.Unix(1<<62, 0)

// ServedTxKey is the redeemed-store key of the record that a transaction
// bought a response. A hash is hex and a node answers for it in either
// case, so the key is of its upper-case form: a buyer can't present the
// same transaction again by rewriting its hash.
func ServedTxKey(txHash string) string {
	return "served-tx:" + strings.ToUpper(strings.TrimSpace(txHash))
}

// claimTx records that txHash bought a response, reporting false if it
// already had: here or at another paywall sharing the store, under any
// scheme.
func (p *Paywall) claimTx(txHash string) bool {
	return p.txs.Redeem(ServedTxKey(txHash), servedTxForever)
}

// releaseTx forgets a claim this request made, after a response that was
// not served.
func (p *Paywall) releaseTx(txHash string) {
	p.txs.Release(ServedTxKey(txHash))
}

// ownedRedeemer is a RedeemedStore whose records can say who made them.
// RedeemAs marks key used by owner, reporting true if it wasn't used, or
// was used by this same owner: a claim its owner can make again, and
// nobody else. A key redeemed with Redeem has no owner. The stores in
// this package implement it; with one that doesn't, a deposit's claim is
// a plain one.
type ownedRedeemer interface {
	RedeemAs(key, owner string, until time.Time) bool
}

// claimTxFor is claimTx for owner: true if the transaction was unclaimed,
// or was claimed by owner before.
func (p *Paywall) claimTxFor(txHash, owner string) bool {
	if o, ok := p.txs.(ownedRedeemer); ok && owner != "" {
		return o.RedeemAs(ServedTxKey(txHash), owner, servedTxForever)
	}
	return p.claimTx(txHash)
}
