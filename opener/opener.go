// Package opener asks an Aether account opener (cmd/faucet --opener,
// docs/MAINNET.md "Opening a new miner's account") to open an address.
//
// An account exists on chain only once it first receives funds, and a
// miner's account must exist before its first find can be signed and
// sent. On aether-1 nothing hands out free AETH, so the opener sends a new
// address 0.001 AETH once, only while the chain has no account for it,
// after the caller solves a small proof of work (cmd/faucet/pow.go). The
// desktop app's Mine tab and agentmcp's open_account both use this.
package opener

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Reply is cmd/faucet's answer to /request.
type Reply struct {
	Success           bool   `json:"success"`
	Code              string `json:"code"`
	Message           string `json:"message"`
	TxHash            string `json:"tx_hash"`
	RetryAfterSeconds int    `json:"retry_after_seconds"`
}

// Refused is the opener's refusal, with its reply.
type Refused struct{ Reply Reply }

func (e *Refused) Error() string {
	msg := e.Reply.Message
	if msg == "" {
		msg = "it refused"
	}
	if e.Reply.RetryAfterSeconds > 0 {
		msg += fmt.Sprintf(" (try again in %s)", (time.Duration(e.Reply.RetryAfterSeconds) * time.Second).String())
	}
	return "the account opener didn't open it: " + msg
}

// Ask fetches a challenge for address from the opener at requestURL (its
// /request), solves it and asks for the opening. An address that already
// has an account is not an error: the reply's Code is "account_exists".
// A sent opening has Success; one broadcast but not yet in a block has
// Code "pending". A refusal is a *Refused.
func Ask(ctx context.Context, hc *http.Client, requestURL, address string) (Reply, error) {
	base, ok := strings.CutSuffix(requestURL, "/request")
	if !ok {
		return Reply{}, fmt.Errorf("the opener's URL %q doesn't end in /request", requestURL)
	}
	var ch struct {
		Challenge string `json:"challenge"`
		Bits      int    `json:"bits"`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/challenge?address="+address, nil)
	if err != nil {
		return Reply{}, err
	}
	if err := doJSON(hc, req, &ch); err != nil {
		return Reply{}, fmt.Errorf("the account opener didn't give a challenge: %w", err)
	}
	if ch.Challenge == "" || ch.Bits < 0 || ch.Bits > 32 {
		return Reply{}, fmt.Errorf("the account opener gave an unusable challenge (%d bits)", ch.Bits)
	}
	nonce, err := Solve(ctx, ch.Challenge, ch.Bits)
	if err != nil {
		return Reply{}, err
	}
	body, _ := json.Marshal(map[string]any{"address": address, "pow": map[string]string{"challenge": ch.Challenge, "nonce": nonce}})
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(body))
	if err != nil {
		return Reply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	var reply Reply
	err = doJSON(hc, req, &reply)
	var se statusError
	switch {
	case err == nil && (reply.Success || reply.Code == "pending"):
		return reply, nil
	case err != nil && !errors.As(err, &se):
		return Reply{}, fmt.Errorf("couldn't reach the account opener: %w", err)
	}
	if reply.Code == "account_exists" {
		return Reply{Success: true, Code: reply.Code}, nil
	}
	return reply, &Refused{Reply: reply}
}

// statusError is a non-2xx answer whose JSON body was still read.
type statusError int

func (e statusError) Error() string { return "HTTP " + strconv.Itoa(int(e)) }

// doJSON sends req and reads its JSON answer into out, which is filled
// even on an error status (the opener explains a refusal in its body).
func doJSON(hc *http.Client, req *http.Request, out any) error {
	res, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	bz, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return err
	}
	if jerr := json.Unmarshal(bz, out); jerr != nil {
		if res.StatusCode/100 != 2 {
			return statusError(res.StatusCode)
		}
		return fmt.Errorf("unexpected answer: %w", jerr)
	}
	if res.StatusCode/100 != 2 {
		return statusError(res.StatusCode)
	}
	return nil
}

// Solve finds a decimal nonce where sha256(challenge ":" nonce) starts
// with want zero bits (18 by default: a fraction of a second natively).
func Solve(ctx context.Context, challenge string, want int) (string, error) {
	prefix := []byte(challenge + ":")
	buf := make([]byte, 0, len(prefix)+20)
	for n := uint64(0); ; n++ {
		if n%65536 == 0 && ctx.Err() != nil {
			return "", fmt.Errorf("gave up on the account opener's challenge: %w", ctx.Err())
		}
		buf = strconv.AppendUint(append(buf[:0], prefix...), n, 10)
		sum := sha256.Sum256(buf)
		if ZeroBits(sum[:]) >= want {
			return strconv.FormatUint(n, 10), nil
		}
	}
}

// ZeroBits counts b's leading zero bits.
func ZeroBits(b []byte) int {
	n := 0
	for _, x := range b {
		if x != 0 {
			return n + bits.LeadingZeros8(x)
		}
		n += 8
	}
	return n
}
