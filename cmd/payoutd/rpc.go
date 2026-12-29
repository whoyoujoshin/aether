package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"cosmossdk.io/math"
)

// The JSON-RPC side: the subset of Bitcoin Core's wallet RPC that pool
// software calls to pay miners, answered for one Aether payout account.
// Requests are JSON-RPC 1.0 or 2.0 objects (or a batch of them), with
// positional params, over HTTP POST with Basic auth, as bitcoind takes
// them. Amounts are AETH.

const (
	maxBody  = 1 << 20
	maxBatch = 50
)

type rpcServer struct {
	payer   *payer
	chainID string
	user    string
	pass    string
	timeout time.Duration
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	Result  any             `json:"result"`
	Error   *rpcError       `json:"error"`
	ID      json.RawMessage `json:"id"`
}

func (s *rpcServer) authorized(r *http.Request) bool {
	u, p, ok := r.BasicAuth()
	if !ok {
		return false
	}
	uo := subtle.ConstantTimeCompare([]byte(u), []byte(s.user))
	po := subtle.ConstantTimeCompare([]byte(p), []byte(s.pass))
	return uo&po == 1
}

// fromBrowser reports a request a browser made for a web page: pool
// software sends neither header. A page open on the pool's machine can
// reach 127.0.0.1, and the browser adds Basic credentials it has cached
// for this address, so such a request is never served.
func fromBrowser(r *http.Request) bool {
	if r.Header.Get("Origin") != "" {
		return true
	}
	site := r.Header.Get("Sec-Fetch-Site")
	return site != "" && site != "none"
}

func (s *rpcServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if fromBrowser(r) {
		http.Error(w, "requests from web pages aren't served", http.StatusForbidden)
		return
	}
	if !s.authorized(r) {
		w.Header().Set("WWW-Authenticate", `Basic realm="jsonrpc"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "JSON-RPC takes POST", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		writeRPC(w, http.StatusBadRequest, rpcResponse{Error: newRPCError(rpcInvalidRequest, "the body is at most %d bytes", maxBody)})
		return
	}
	trimmed := bytes.TrimSpace(body)
	ctx, cancel := context.WithTimeout(r.Context(), s.timeout)
	defer cancel()
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var reqs []rpcRequest
		if err := json.Unmarshal(trimmed, &reqs); err != nil {
			writeRPC(w, http.StatusOK, rpcResponse{Error: newRPCError(rpcParseError, "Parse error")})
			return
		}
		if len(reqs) == 0 || len(reqs) > maxBatch {
			writeRPC(w, http.StatusOK, rpcResponse{Error: newRPCError(rpcInvalidRequest, "a batch holds 1 to %d requests", maxBatch)})
			return
		}
		out := make([]rpcResponse, len(reqs))
		for i, q := range reqs {
			out[i] = s.call(ctx, q)
		}
		writeRPC(w, http.StatusOK, out)
		return
	}
	var q rpcRequest
	if err := json.Unmarshal(trimmed, &q); err != nil {
		writeRPC(w, http.StatusOK, rpcResponse{Error: newRPCError(rpcParseError, "Parse error")})
		return
	}
	res := s.call(ctx, q)
	// bitcoind answers an error with HTTP 500 (404 for an unknown
	// method), and pool software reads the JSON body either way.
	code := http.StatusOK
	if res.Error != nil {
		code = http.StatusInternalServerError
		if res.Error.Code == rpcMethodNotFound {
			code = http.StatusNotFound
		}
	}
	writeRPC(w, code, res)
}

func writeRPC(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *rpcServer) call(ctx context.Context, q rpcRequest) rpcResponse {
	res := rpcResponse{JSONRPC: q.JSONRPC, ID: q.ID}
	if len(res.ID) == 0 {
		res.ID = json.RawMessage("null")
	}
	params, err := positional(q.Params)
	if err != nil {
		res.Error = err
		return res
	}
	out, err := s.dispatch(ctx, strings.ToLower(q.Method), params)
	if err != nil {
		res.Error = err
		return res
	}
	res.Result = out
	return res
}

// positional reads params as an array of raw values; absent or null is
// no params. Named params (an object) aren't taken.
func positional(raw json.RawMessage) ([]json.RawMessage, *rpcError) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var ps []json.RawMessage
	if err := json.Unmarshal(raw, &ps); err != nil {
		return nil, newRPCError(rpcInvalidRequest, "params must be an array (positional), as bitcoind takes them")
	}
	return ps, nil
}

// coins is an amount for a JSON answer: AETH written as an exact decimal
// number.
type coins string

func (c coins) MarshalJSON() ([]byte, error) { return []byte(c), nil }

func coinsOf(u math.Int) coins { return coins(formatCoins(u)) }

func argString(ps []json.RawMessage, i int, name string) (string, *rpcError) {
	if i >= len(ps) {
		return "", newRPCError(rpcInvalidParameter, "missing %s", name)
	}
	var s string
	if err := json.Unmarshal(ps[i], &s); err != nil {
		return "", newRPCError(rpcTypeError, "%s must be a string", name)
	}
	return s, nil
}

func optString(ps []json.RawMessage, i int) string {
	if i >= len(ps) {
		return ""
	}
	var s string
	_ = json.Unmarshal(ps[i], &s)
	return s
}

// argAmount reads an AETH amount given as a JSON number or a string.
func argAmount(raw json.RawMessage, name string) (math.Int, *rpcError) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return math.Int{}, newRPCError(rpcTypeError, "Invalid amount for %s", name)
	}
	var s string
	switch t := v.(type) {
	case json.Number:
		s = t.String()
	case string:
		s = t
	default:
		return math.Int{}, newRPCError(rpcTypeError, "Invalid amount for %s", name)
	}
	u, err := parseCoins(s)
	if err != nil {
		return math.Int{}, newRPCError(rpcTypeError, "Invalid amount for %s: %v", name, err)
	}
	return u, nil
}

var methods = []string{
	"getbalance", "getblockchaininfo", "getblockcount", "getnewaddress", "gettransaction", "getwalletinfo",
	"help", "sendmany", "sendtoaddress", "validateaddress",
}

func (s *rpcServer) dispatch(ctx context.Context, method string, ps []json.RawMessage) (any, *rpcError) {
	p := s.payer
	switch method {
	case "help":
		return "Aether payout helper (payoutd), amounts in AETH. Methods: " + strings.Join(methods, ", "), nil

	case "getblockcount":
		tip, err := p.chain.Height(ctx)
		if err != nil {
			return nil, newRPCError(rpcMiscError, "reading the chain's height: %v", err)
		}
		return tip, nil

	case "getblockchaininfo":
		tip, err := p.chain.Height(ctx)
		if err != nil {
			return nil, newRPCError(rpcMiscError, "reading the chain's height: %v", err)
		}
		return map[string]any{"chain": s.chainID, "blocks": tip, "headers": tip, "initialblockdownload": false}, nil

	case "getbalance":
		bal, err := p.chain.Balance(ctx)
		if err != nil {
			return nil, newRPCError(rpcMiscError, "reading the balance: %v", err)
		}
		return coinsOf(bal), nil

	case "getwalletinfo":
		bal, err := p.chain.Balance(ctx)
		if err != nil {
			return nil, newRPCError(rpcMiscError, "reading the balance: %v", err)
		}
		return map[string]any{"walletname": "aether-payout", "address": p.chain.Address(), "balance": coinsOf(bal),
			"unconfirmed_balance": coins("0.000000"), "immature_balance": coins("0.000000")}, nil

	case "getnewaddress":
		// One account pays out; it is also where the pool tops it up.
		return p.chain.Address(), nil

	case "validateaddress":
		addr, err := argString(ps, 0, "address")
		if err != nil {
			return nil, err
		}
		out := map[string]any{"isvalid": true, "address": addr, "ismine": addr == p.chain.Address(), "isscript": false, "iswitness": false}
		if e := checkAddress(addr); e != nil {
			out = map[string]any{"isvalid": false, "error": e.Error()}
		}
		return out, nil

	case "sendtoaddress":
		addr, err := argString(ps, 0, "address")
		if err != nil {
			return nil, err
		}
		if len(ps) < 2 {
			return nil, newRPCError(rpcInvalidParameter, "missing amount")
		}
		amt, err := argAmount(ps[1], addr)
		if err != nil {
			return nil, err
		}
		if subtractFee(ps, 4) {
			return nil, newRPCError(rpcInvalidParameter, "subtractfeefromamount isn't supported: the payout account pays the fee")
		}
		return s.send(ctx, []payout{{Address: addr, Amount: amt}}, optString(ps, 2))

	case "sendmany":
		// sendmany "" {"address":amount,...} ( minconf "comment" ["subtractfeefrom"] ... )
		if len(ps) < 2 {
			return nil, newRPCError(rpcInvalidParameter, "sendmany needs \"\" and {\"address\": amount, ...}")
		}
		var amounts map[string]json.RawMessage
		if e := json.Unmarshal(ps[1], &amounts); e != nil {
			return nil, newRPCError(rpcTypeError, "amounts must be an object of address: amount")
		}
		outs := make([]payout, 0, len(amounts))
		for addr, raw := range amounts {
			amt, err := argAmount(raw, addr)
			if err != nil {
				return nil, err
			}
			outs = append(outs, payout{Address: addr, Amount: amt})
		}
		sort.Slice(outs, func(i, j int) bool { return outs[i].Address < outs[j].Address })
		if len(ps) > 4 {
			var from []string
			if json.Unmarshal(ps[4], &from) == nil && len(from) > 0 {
				return nil, newRPCError(rpcInvalidParameter, "subtractfeefrom isn't supported: the payout account pays the fee")
			}
		}
		return s.send(ctx, outs, optString(ps, 3))

	case "gettransaction":
		txid, err := argString(ps, 0, "txid")
		if err != nil {
			return nil, err
		}
		st, lerr := p.lookup(ctx, txid)
		if lerr != nil {
			if re, ok := lerr.(*rpcError); ok {
				return nil, re
			}
			return nil, newRPCError(rpcMiscError, "%v", lerr)
		}
		return transactionJSON(st), nil
	}
	return nil, newRPCError(rpcMethodNotFound, "Method not found: %s (this helper answers %s)", method, strings.Join(methods, ", "))
}

func subtractFee(ps []json.RawMessage, i int) bool {
	if i >= len(ps) {
		return false
	}
	var b bool
	return json.Unmarshal(ps[i], &b) == nil && b
}

func (s *rpcServer) send(ctx context.Context, outs []payout, comment string) (any, *rpcError) {
	txid, err := s.payer.send(ctx, outs, comment)
	if err != nil {
		if re, ok := err.(*rpcError); ok {
			return nil, re
		}
		return nil, newRPCError(rpcWalletError, "%v", err)
	}
	return txid, nil
}

// transactionJSON answers gettransaction as bitcoind does for a send:
// negative amount and fee, confirmations (-1 for a send that failed or
// can no longer land), and one "send" detail per recipient.
func transactionJSON(st *txStatus) map[string]any {
	out := map[string]any{"confirmations": st.Confirmations}
	var txid string
	if st.Detail != nil {
		txid = st.Detail.Hash
		out["blockheight"] = st.Detail.Height
		if t, err := time.Parse(time.RFC3339, st.Detail.Timestamp); err == nil {
			out["time"], out["blocktime"] = t.Unix(), t.Unix()
		}
		if st.Detail.Code != 0 {
			out["aether_error"] = fmt.Sprintf("code %d: %s", st.Detail.Code, st.Detail.RawLog)
		}
	}
	if e := st.Entry; e != nil {
		txid = e.TxID
		out["amount"] = coinsOf(e.total().Neg())
		out["fee"] = coinsOf(e.fee().Neg())
		if _, ok := out["time"]; !ok {
			out["time"] = e.At.Unix()
		}
		out["timereceived"] = e.At.Unix()
		details := make([]map[string]any, 0, len(e.Outs))
		for _, o := range e.Outs {
			a, _ := math.NewIntFromString(o.Amount)
			details = append(details, map[string]any{"address": o.Address, "category": "send", "amount": coinsOf(a.Neg())})
		}
		out["details"] = details
		out["aether_status"] = e.Status
		if e.Comment != "" {
			out["comment"] = e.Comment
		}
		if e.Error != "" && out["aether_error"] == nil {
			out["aether_error"] = e.Error
		}
	} else {
		out["details"] = []any{}
	}
	out["txid"] = txid
	return out
}
