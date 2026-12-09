package main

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

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/wallet"
)

// An account exists on chain only once it first receives funds, and a
// miner's account must exist before its first find can be signed and
// sent. On aether-1 nothing hands out free AETH, so the account opener
// (cmd/faucet --opener, docs/MAINNET.md "Opening a new miner's account")
// sends a new address 0.001 AETH once, only while the chain has no
// account for it. Like the explorer's Mine page, walletapi solves the
// opener's small proof of work first (cmd/faucet/pow.go), which marks the
// request as a person's.

// openerURL is the opener's /request URL: the network's unless --opener
// gives one; "" where none runs.
var openerURL string

// accountExists reports whether the chain has an account at address.
func accountExists(client *wallet.Client, address string) (bool, error) {
	_, _, err := client.GetAccountInfo(address)
	if err == nil {
		return true, nil
	}
	if isNotFound(err) {
		return false, nil
	}
	return false, nodeError(err)
}

// isNotFound reports whether a node's answer means it has no account at
// the address, as opposed to the node not answering.
func isNotFound(err error) bool {
	return status.Code(err) == codes.NotFound || strings.Contains(err.Error(), "not found")
}

// GET  /api/accounts/open?name= -> {"exists": bool, "opener": bool}
// POST /api/accounts/open {"name"} -> asks the opener to open it:
// {"opened": true, "tx_hash"} once sent, or {"exists": true} if it
// already has an account.
func handleOpenAccount(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if r.Method == http.MethodPost {
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
			return
		}
		name = req.Name
	} else if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("use GET or POST"))
		return
	}
	if name == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("missing account name"))
		return
	}
	wal, err := newWallet()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	acct, err := wal.GetAccount(name)
	if err != nil {
		writeError(w, http.StatusNotFound, fmt.Errorf("account %q not found: %w", name, err))
		return
	}
	client, err := wallet.NewClient(grpcEndpoint)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	defer client.Close()
	exists, err := accountExists(client, acct.Address)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	if r.Method == http.MethodGet || exists {
		writeJSON(w, http.StatusOK, map[string]any{"exists": exists, "opener": openerURL != ""})
		return
	}
	if openerURL == "" {
		writeError(w, http.StatusConflict, fmt.Errorf("this network has no account opener: the account opens when someone sends it AETH"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	reply, err := askOpener(ctx, http.DefaultClient, openerURL, acct.Address)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"opened": true, "tx_hash": reply.TxHash, "pending": reply.Code == "pending"})
}

// openerReply is cmd/faucet's answer to /request.
type openerReply struct {
	Success           bool   `json:"success"`
	Code              string `json:"code"`
	Message           string `json:"message"`
	TxHash            string `json:"tx_hash"`
	RetryAfterSeconds int    `json:"retry_after_seconds"`
}

// askOpener fetches a challenge for address from the opener at
// requestURL (its /request), solves it and asks for the opening.
func askOpener(ctx context.Context, hc *http.Client, requestURL, address string) (openerReply, error) {
	base, ok := strings.CutSuffix(requestURL, "/request")
	if !ok {
		return openerReply{}, fmt.Errorf("the opener's URL %q doesn't end in /request", requestURL)
	}
	var ch struct {
		Challenge string `json:"challenge"`
		Bits      int    `json:"bits"`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/challenge?address="+address, nil)
	if err != nil {
		return openerReply{}, err
	}
	if err := doJSON(hc, req, &ch); err != nil {
		return openerReply{}, fmt.Errorf("the account opener didn't give a challenge: %w", err)
	}
	if ch.Challenge == "" || ch.Bits < 0 || ch.Bits > 32 {
		return openerReply{}, fmt.Errorf("the account opener gave an unusable challenge (%d bits)", ch.Bits)
	}
	nonce, err := solveOpenerChallenge(ctx, ch.Challenge, ch.Bits)
	if err != nil {
		return openerReply{}, err
	}
	body, _ := json.Marshal(map[string]any{"address": address, "pow": map[string]string{"challenge": ch.Challenge, "nonce": nonce}})
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(body))
	if err != nil {
		return openerReply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	var reply openerReply
	err = doJSON(hc, req, &reply)
	var se statusError
	switch {
	case err == nil && (reply.Success || reply.Code == "pending"):
		return reply, nil
	case err != nil && !errors.As(err, &se):
		return openerReply{}, fmt.Errorf("couldn't reach the account opener: %w", err)
	}
	if reply.Code == "account_exists" {
		return openerReply{Success: true, Code: reply.Code}, nil
	}
	msg := reply.Message
	if msg == "" {
		msg = "it refused"
	}
	if reply.RetryAfterSeconds > 0 {
		msg += fmt.Sprintf(" (try again in %s)", (time.Duration(reply.RetryAfterSeconds) * time.Second).String())
	}
	return reply, fmt.Errorf("the account opener didn't open it: %s", msg)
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

// solveOpenerChallenge finds a decimal nonce where
// sha256(challenge ":" nonce) starts with bits zero bits (18 by default:
// a fraction of a second natively).
func solveOpenerChallenge(ctx context.Context, challenge string, want int) (string, error) {
	prefix := []byte(challenge + ":")
	buf := make([]byte, 0, len(prefix)+20)
	for n := uint64(0); ; n++ {
		if n%65536 == 0 && ctx.Err() != nil {
			return "", fmt.Errorf("gave up on the account opener's challenge: %w", ctx.Err())
		}
		buf = strconv.AppendUint(append(buf[:0], prefix...), n, 10)
		sum := sha256.Sum256(buf)
		if zeroBits(sum[:]) >= want {
			return strconv.FormatUint(n, 10), nil
		}
	}
}

func zeroBits(b []byte) int {
	n := 0
	for _, x := range b {
		if x != 0 {
			return n + bits.LeadingZeros8(x)
		}
		n += 8
	}
	return n
}
