package paywall

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"time"
)

// A paid request's body is read whole before its payment is taken.
//
// The memo, exact and EVM schemes hand the request to the upstream as it
// arrives, and a response of 500 or more (on Base, 400 or more) reads as
// "not served": the payment is released, or never settled. A proxy in
// front of the upstream answers 502 when it can't finish copying the
// buyer's body, and that the buyer decides: it promises a longer body
// than it sends and closes the connection. An upstream that starts its
// work before the body ends (one that reads a bounded prefix, as
// cmd/notary and the arbiter do, or decodes the first JSON value) has by
// then done it, so one payment, or on Base none, bought any amount of
// work whose result is the product (a notarized hash, a ruling).
//
// With the body in memory first, nothing the buyer does after its payment
// is taken changes what the upstream is sent, and a body that doesn't
// arrive whole is refused before any payment is looked at. The signed
// schemes (prepaid, pull, upto) already read the body to check its
// signature.

const (
	// DefaultMaxRequestBody is the largest request body the memo, exact
	// and EVM schemes take when Config.MaxRequestBody is unset.
	DefaultMaxRequestBody = 1 << 20
	// bodyReadTimeout is how long a buyer has to send the body once its
	// payment header has been read.
	bodyReadTimeout = 30 * time.Second
)

// holdBody reads r's body into memory and replaces it, reporting false,
// with the response written, if it didn't arrive whole or is larger than
// the paywall takes. Nothing has been charged at that point.
func (p *Paywall) holdBody(w http.ResponseWriter, r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	max := p.cfg.MaxRequestBody
	if max <= 0 {
		max = DefaultMaxRequestBody
	}
	if r.ContentLength > max {
		p.bodyTooLarge(w, max)
		return false
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(bodyReadTimeout)) // best effort: not every writer has one
	body, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	_ = rc.SetReadDeadline(time.Time{})
	if err != nil {
		http.Error(w, "the request body did not arrive whole; nothing was charged, send the request again", http.StatusBadRequest)
		return false
	}
	if int64(len(body)) > max {
		p.bodyTooLarge(w, max)
		return false
	}
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
	r.Header.Del("Transfer-Encoding")
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	return true
}

func (p *Paywall) bodyTooLarge(w http.ResponseWriter, max int64) {
	w.Header().Set("Connection", "close")
	http.Error(w, fmt.Sprintf("paid requests' bodies are limited to %d bytes; nothing was charged", max), http.StatusRequestEntityTooLarge)
}
