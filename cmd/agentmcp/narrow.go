package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/whoyoujoshin/aether/paywall"
)

// The buyer's side of answer promises (docs/ANSWER-PROMISES.md) and of
// pay-once retrieval (docs/PAID-RETRIEVAL.md). Neither adds a tool:
// fetch_paid does both as part of paying.

// promiseRetryWait is how long fetch_paid waits before presenting a
// payment again after the seller's paywall refused to serve an answer
// that broke its promise.
var promiseRetryWait = 2 * time.Second

// presentAgain is the one free retry: res is what the seller answered to
// a payment. If its paywall withheld an answer that broke the seller's
// signed promise (a 502 promise_broken, which uses up nothing), the same
// proof is presented once more, and that answer is returned if it is one.
func presentAgain(ctx context.Context, in fetchPaidInput, method, proof string, res *httpResult) *httpResult {
	if _, broken := paywall.IsPromiseBroken(res.status, res.body); !broken {
		return res
	}
	select {
	case <-ctx.Done():
		return res
	case <-time.After(promiseRetryWait):
	}
	again, err := doHTTP(ctx, in, method, proof)
	if err != nil || again.status == http.StatusPaymentRequired {
		return res
	}
	return again
}

// promiseBrokenMessage says what a promise_broken answer means for the
// buyer, "" if res isn't one.
func promiseBrokenMessage(res *httpResult) string {
	reason, broken := paywall.IsPromiseBroken(res.status, res.body)
	if !broken {
		return ""
	}
	return fmt.Sprintf("the service's answer broke the promise in its signed offer (%s), twice, so its paywall served neither: nothing was delivered and the payment is not used up. Call fetch_paid again later with the same idempotencyKey to present it again without paying again", reason)
}

// retrieveKept reads again, from the seller's kept copy, the response a
// payment already bought: for a refusal that says the payment was
// redeemed (the first reply was lost on the way). The request is signed
// with this agent's key; the seller gives the response to its payer
// only. nil if the seller keeps none, or it can't be read.
func retrieveKept(ctx context.Context, in fetchPaidInput, refusal *httpResult, payTo, scheme, payer, payment string) *httpResult {
	var pr paywall.PaymentRequired
	if json.Unmarshal(refusal.body, &pr) != nil {
		return nil
	}
	var where *paywall.Extra
	for i := range pr.Accepts {
		if a := &pr.Accepts[i]; a.PayTo == payTo && a.Extra.RetrievePath != "" {
			where = &a.Extra
			break
		}
	}
	if where == nil {
		return nil
	}
	id := paywall.PurchaseID(chainID, payTo, scheme, payer, payment)
	target, err := paywall.PaidRecordURL(in.URL, where.RetrieveURL, id)
	if err != nil {
		return nil
	}
	w, err := newWallet()
	if err != nil {
		return nil
	}
	agent, err := getOrCreateAgentAccount(w)
	if err != nil || agent.Address != payer {
		return nil
	}
	got, err := paywall.RetrievePaid(ctx, fetchHTTPClient, target, chainID, payTo, id, payer, time.Now(),
		func(msg []byte) ([]byte, []byte, error) { return w.SignBytes(accountName, msg) }, maxResponseBytes+1)
	if err != nil {
		return nil
	}
	res := &httpResult{status: got.Status, contentType: got.ContentType, body: got.Body, header: http.Header{}}
	if len(res.body) > maxResponseBytes {
		res.body, res.truncated = res.body[:maxResponseBytes], true
	}
	if got.Receipt != "" {
		res.header.Set(paywall.HeaderReceipt, got.Receipt)
	}
	return res
}
