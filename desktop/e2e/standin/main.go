// A stand-in for an Osmosis REST (LCD) node, for running Aether Pay's Buy
// and Sell against something that can lie. It answers exactly the calls
// package osmo makes, keeps balances and sequences, records every
// transaction broadcast to it with what was actually signed (the swap's
// token_out_min_amount, the fee and gas), and takes instructions on
// /_ctl: the estimate to give, the base fee, the simulated gas, the spot
// price. It listens on localhost only and talks to nothing.
//
//	go run ./desktop/e2e/standin --listen 127.0.0.1:37317 --record broadcasts.jsonl
package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	"google.golang.org/protobuf/encoding/protowire"
)

// knobs are what /_ctl sets. A Raw field, when not empty, is sent as the
// whole response body of its endpoint, so it can be missing fields, zero,
// or not a number at all.
type knobs struct {
	// BuyNum/BuyDen: uaeth paid per millionth of a USDC. SellNum/SellDen:
	// millionths of a USDC paid per uaeth.
	BuyNum, BuyDen   int64
	SellNum, SellDen int64
	EstimateRaw      string // body of the estimate endpoint
	EstimateStatus   int    // its HTTP status, 0 for 200
	BaseFeeRaw       string // body of cur_eip_base_fee
	SpotRaw          string // body of spot_price_by_denom
	GasUsed          string // gas_info.gas_used of simulate
	Note             string // copied into each record: which check this is
}

// record is one broadcast transaction as it was signed.
type record struct {
	Time     string `json:"time"`
	Note     string `json:"note,omitempty"`
	Hash     string `json:"hash"`
	Messages []any  `json:"messages"`
	FeeCoins string `json:"fee"`
	GasLimit uint64 `json:"gas_limit"`
	Sequence uint64 `json:"sequence"`
	Memo     string `json:"memo,omitempty"`
	Code     uint32 `json:"result_code"`
	Log      string `json:"result_log,omitempty"`
	TxBytes  string `json:"tx_bytes_base64"`
}

type swap struct {
	Type      string `json:"type"`
	Sender    string `json:"sender"`
	Pool      uint64 `json:"pool_id"`
	OutDenom  string `json:"token_out_denom"`
	TokenIn   string `json:"token_in"`
	MinOut    string `json:"token_out_min_amount"`
	FilledOut string `json:"filled_out,omitempty"`
}

type txResult struct {
	Height string           `json:"height"`
	Hash   string           `json:"txhash"`
	Code   uint32           `json:"code"`
	RawLog string           `json:"raw_log"`
	Events []map[string]any `json:"events"`
}

var (
	mu        sync.Mutex
	k         = knobs{BuyNum: 199, BuyDen: 1, SellNum: 1, SellDen: 201, GasUsed: "250000"}
	balances  = map[string]map[string]*big.Int{}
	sequences = map[string]uint64{}
	txs       = map[string]txResult{}
	records   []record
	requests  []string
	packetSeq uint64 = 40
	height    int64  = 1000
	recordTo  string
	usdcDenom string
	aethDenom string
	pool      uint64
)

func bal(addr, denom string) *big.Int {
	if balances[addr] == nil {
		balances[addr] = map[string]*big.Int{}
	}
	if balances[addr][denom] == nil {
		balances[addr][denom] = new(big.Int)
	}
	return balances[addr][denom]
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func raw(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// estimate is what the pool pays for in, at the rate set now.
func estimate(in sdk.Coin) *big.Int {
	out := new(big.Int).Set(in.Amount.BigInt())
	if in.Denom == usdcDenom {
		out.Mul(out, big.NewInt(k.BuyNum)).Quo(out, big.NewInt(k.BuyDen))
	} else {
		out.Mul(out, big.NewInt(k.SellNum)).Quo(out, big.NewInt(k.SellDen))
	}
	return out
}

// decodeSwap reads MsgSwapExactAmountIn field by field (osmo/tx.go swapMsg
// writes it the same way; osmo/testdata has Osmosis's descriptors).
func decodeSwap(b []byte) (swap, error) {
	s := swap{Type: "MsgSwapExactAmountIn"}
	var denom, amount string
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return s, protowire.ParseError(n)
		}
		b = b[n:]
		if typ != protowire.BytesType {
			return s, fmt.Errorf("swap field %d: unexpected wire type %d", num, typ)
		}
		v, n := protowire.ConsumeBytes(b)
		if n < 0 {
			return s, protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			s.Sender = string(v)
		case 2:
			for r := v; len(r) > 0; {
				rn, rt, m := protowire.ConsumeTag(r)
				if m < 0 {
					return s, protowire.ParseError(m)
				}
				r = r[m:]
				switch {
				case rn == 1 && rt == protowire.VarintType:
					p, m := protowire.ConsumeVarint(r)
					s.Pool, r = p, r[m:]
				case rn == 2 && rt == protowire.BytesType:
					d, m := protowire.ConsumeBytes(r)
					s.OutDenom, r = string(d), r[m:]
				default:
					return s, fmt.Errorf("route field %d", rn)
				}
			}
		case 3:
			for c := v; len(c) > 0; {
				cn, _, m := protowire.ConsumeTag(c)
				c = c[m:]
				d, m := protowire.ConsumeBytes(c)
				c = c[m:]
				if cn == 1 {
					denom = string(d)
				} else {
					amount = string(d)
				}
			}
			s.TokenIn = amount + denom
		case 4:
			s.MinOut = string(v)
		}
	}
	return s, nil
}

// apply runs a decoded transaction against the balances and answers its
// result: a swap fills at the rate set now, and fails (as Osmosis would)
// if that is under its minimum.
func apply(hash string, txBytes []byte) (record, txResult) {
	rec := record{Time: time.Now().UTC().Format(time.RFC3339Nano), Note: k.Note, Hash: hash, TxBytes: base64.StdEncoding.EncodeToString(txBytes)}
	res := txResult{Hash: hash}
	fail := func(code uint32, msg string) (record, txResult) {
		rec.Code, rec.Log, res.Code, res.RawLog = code, msg, code, msg
		return rec, res
	}
	var txRaw txtypes.TxRaw
	if err := txRaw.Unmarshal(txBytes); err != nil {
		return fail(2, "tx parse error: "+err.Error())
	}
	var body txtypes.TxBody
	var auth txtypes.AuthInfo
	if err := body.Unmarshal(txRaw.BodyBytes); err != nil {
		return fail(2, "body: "+err.Error())
	}
	if err := auth.Unmarshal(txRaw.AuthInfoBytes); err != nil {
		return fail(2, "auth info: "+err.Error())
	}
	rec.Memo = body.Memo
	if auth.Fee != nil {
		rec.FeeCoins, rec.GasLimit = auth.Fee.Amount.String(), auth.Fee.GasLimit
	}
	if len(auth.SignerInfos) == 1 {
		rec.Sequence = auth.SignerInfos[0].Sequence
	}
	height++
	res.Height = fmt.Sprint(height)
	var sender string
	for _, m := range body.Messages {
		switch m.TypeUrl {
		case "/osmosis.poolmanager.v1beta1.MsgSwapExactAmountIn":
			s, err := decodeSwap(m.Value)
			if err != nil {
				return fail(2, err.Error())
			}
			sender = s.Sender
			in, err := sdk.ParseCoinNormalized(s.TokenIn)
			if err != nil {
				return fail(2, err.Error())
			}
			min, ok := new(big.Int).SetString(s.MinOut, 10)
			if !ok {
				return fail(2, "token_out_min_amount "+s.MinOut)
			}
			out := estimate(in)
			s.FilledOut = out.String()
			rec.Messages = append(rec.Messages, s)
			if bal(sender, in.Denom).Cmp(in.Amount.BigInt()) < 0 {
				return fail(5, "insufficient funds")
			}
			if out.Cmp(min) < 0 {
				return fail(7, fmt.Sprintf("%s token is lesser than min amount %s", s.OutDenom, s.MinOut))
			}
			bal(sender, in.Denom).Sub(bal(sender, in.Denom), in.Amount.BigInt())
			bal(sender, s.OutDenom).Add(bal(sender, s.OutDenom), out)
			res.Events = append(res.Events, map[string]any{"type": "token_swapped", "attributes": []map[string]string{
				{"key": "tokens_in", "value": s.TokenIn}, {"key": "tokens_out", "value": out.String() + s.OutDenom}}})
		case "/ibc.applications.transfer.v1.MsgTransfer":
			var t transfertypes.MsgTransfer
			if err := t.Unmarshal(m.Value); err != nil {
				return fail(2, err.Error())
			}
			sender = t.Sender
			rec.Messages = append(rec.Messages, map[string]any{"type": "MsgTransfer", "sender": t.Sender, "receiver": t.Receiver, "token": t.Token.String(), "source_channel": t.SourceChannel})
			if bal(sender, t.Token.Denom).Cmp(t.Token.Amount.BigInt()) < 0 {
				return fail(5, "insufficient funds")
			}
			bal(sender, t.Token.Denom).Sub(bal(sender, t.Token.Denom), t.Token.Amount.BigInt())
			packetSeq++
			res.Events = append(res.Events, map[string]any{"type": "send_packet", "attributes": []map[string]string{{"key": "packet_sequence", "value": fmt.Sprint(packetSeq)}}})
		case "/cosmos.bank.v1beta1.MsgSend":
			var s banktypes.MsgSend
			if err := s.Unmarshal(m.Value); err != nil {
				return fail(2, err.Error())
			}
			sender = s.FromAddress
			rec.Messages = append(rec.Messages, map[string]any{"type": "MsgSend", "from": s.FromAddress, "to": s.ToAddress, "amount": s.Amount.String()})
			for _, c := range s.Amount {
				bal(sender, c.Denom).Sub(bal(sender, c.Denom), c.Amount.BigInt())
				bal(s.ToAddress, c.Denom).Add(bal(s.ToAddress, c.Denom), c.Amount.BigInt())
			}
		default:
			rec.Messages = append(rec.Messages, map[string]any{"type": m.TypeUrl})
		}
	}
	if auth.Fee != nil && sender != "" {
		for _, c := range auth.Fee.Amount {
			bal(sender, c.Denom).Sub(bal(sender, c.Denom), c.Amount.BigInt())
		}
	}
	sequences[sender]++
	return rec, res
}

func txBytesOf(r *http.Request) ([]byte, error) {
	var req struct {
		TxBytes string `json:"tx_bytes"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(req.TxBytes)
}

func handle(w http.ResponseWriter, r *http.Request) {
	mu.Lock()
	defer mu.Unlock()
	p := r.URL.Path
	line := fmt.Sprintf("%s %s %s", time.Now().UTC().Format("15:04:05.000"), r.Method, r.URL.RequestURI())
	requests = append(requests, line)
	log.Print(r.Method, " ", r.URL.RequestURI())
	switch {
	case p == "/_ctl" && r.Method == http.MethodPost:
		var req struct {
			*knobs
			Balances map[string]map[string]string `json:"balances"`
		}
		req.knobs = &k
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		for addr, m := range req.Balances {
			for denom, amt := range m {
				n, ok := new(big.Int).SetString(amt, 10)
				if !ok {
					writeJSON(w, 400, map[string]string{"error": "amount " + amt})
					return
				}
				bal(addr, denom).Set(n)
			}
		}
		writeJSON(w, 200, k)
	case p == "/_state":
		writeJSON(w, 200, map[string]any{"knobs": k, "balances": balances, "sequences": sequences, "broadcasts": len(records)})
	case p == "/_broadcasts":
		writeJSON(w, 200, records)
	case p == "/_requests":
		writeJSON(w, 200, requests)
	case strings.HasPrefix(p, "/cosmos/bank/v1beta1/balances/"):
		addr := strings.TrimPrefix(p, "/cosmos/bank/v1beta1/balances/")
		out := []map[string]string{}
		for denom, n := range balances[addr] {
			if n.Sign() > 0 {
				out = append(out, map[string]string{"denom": denom, "amount": n.String()})
			}
		}
		writeJSON(w, 200, map[string]any{"balances": out})
	case strings.HasPrefix(p, "/cosmos/auth/v1beta1/account_info/"):
		addr := strings.TrimPrefix(p, "/cosmos/auth/v1beta1/account_info/")
		if balances[addr] == nil {
			writeJSON(w, 404, map[string]any{"code": 5, "message": "account " + addr + " not found"})
			return
		}
		writeJSON(w, 200, map[string]any{"info": map[string]string{"address": addr, "account_number": "7", "sequence": fmt.Sprint(sequences[addr])}})
	case strings.HasSuffix(p, "/estimate/single_pool_swap_exact_amount_in"):
		if k.EstimateRaw != "" || k.EstimateStatus != 0 {
			status := k.EstimateStatus
			if status == 0 {
				status = 200
			}
			raw(w, status, k.EstimateRaw)
			return
		}
		in, err := sdk.ParseCoinNormalized(r.URL.Query().Get("token_in"))
		if err != nil {
			writeJSON(w, 400, map[string]any{"code": 3, "message": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"token_out_amount": estimate(in).String()})
	case p == fmt.Sprintf("/osmosis/poolmanager/v1beta1/pools/%d", pool):
		writeJSON(w, 200, map[string]any{"pool": map[string]any{
			"pool_params": map[string]string{"swap_fee": "0.003000000000000000"},
			"pool_assets": []map[string]any{
				{"token": map[string]string{"denom": aethDenom, "amount": "2000000000"}},
				{"token": map[string]string{"denom": usdcDenom, "amount": "10000000"}},
			}}})
	case p == "/osmosis/txfees/v1beta1/cur_eip_base_fee":
		if k.BaseFeeRaw != "" {
			raw(w, 200, k.BaseFeeRaw)
			return
		}
		writeJSON(w, 200, map[string]string{"base_fee": "0.010000000000000000"})
	case p == "/osmosis/txfees/v1beta1/spot_price_by_denom":
		if k.SpotRaw != "" {
			raw(w, 200, k.SpotRaw)
			return
		}
		// uosmo per millionth of a USDC: 1 USDC = 5 OSMO.
		writeJSON(w, 200, map[string]string{"spot_price": "5.000000000000000000"})
	case p == "/cosmos/tx/v1beta1/simulate" && r.Method == http.MethodPost:
		if _, err := txBytesOf(r); err != nil {
			writeJSON(w, 400, map[string]any{"code": 3, "message": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"gas_info": map[string]string{"gas_wanted": "0", "gas_used": k.GasUsed}})
	case p == "/cosmos/tx/v1beta1/txs" && r.Method == http.MethodPost:
		b, err := txBytesOf(r)
		if err != nil {
			writeJSON(w, 400, map[string]any{"code": 3, "message": err.Error()})
			return
		}
		hash := strings.ToUpper(fmt.Sprintf("%x", sha256.Sum256(b)))
		rec, res := apply(hash, b)
		records = append(records, rec)
		txs[hash] = res
		if recordTo != "" {
			if f, err := os.OpenFile(recordTo, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
				_ = json.NewEncoder(f).Encode(rec)
				f.Close()
			}
		}
		// CheckTx passed: the result is the block's, read by hash.
		writeJSON(w, 200, map[string]any{"tx_response": map[string]any{"txhash": hash, "code": 0, "raw_log": ""}})
	case strings.HasPrefix(p, "/cosmos/tx/v1beta1/txs/"):
		res, ok := txs[strings.TrimPrefix(p, "/cosmos/tx/v1beta1/txs/")]
		if !ok {
			writeJSON(w, 404, map[string]any{"code": 5, "message": "tx not found"})
			return
		}
		writeJSON(w, 200, map[string]any{"tx_response": res})
	case strings.Contains(p, "/packet_commitments/"):
		// Every packet has settled: no commitment left.
		writeJSON(w, 404, map[string]any{"code": 5, "message": "packet commitment hash not found"})
	default:
		writeJSON(w, 501, map[string]any{"code": 12, "message": "the stand-in doesn't serve " + p})
	}
}

func main() {
	listen := flag.String("listen", "127.0.0.1:37317", "address to listen on (localhost only)")
	flag.StringVar(&recordTo, "record", "", "append each broadcast transaction, decoded, to this file (JSON lines)")
	flag.StringVar(&usdcDenom, "usdc", "ibc/794C7D7F3B857713878A3A1927251FA6AC1EEE520424C1F6FAFE9BA26D476138", "the pool's USDC denom")
	channel := flag.String("channel", "channel-111112", "this side's transfer channel to Aether")
	flag.Uint64Var(&pool, "pool", 3737, "the pool's id")
	flag.Parse()
	if !strings.HasPrefix(*listen, "127.0.0.1:") && !strings.HasPrefix(*listen, "localhost:") {
		log.Fatal("--listen must be on localhost")
	}
	aethDenom = fmt.Sprintf("ibc/%X", sha256.Sum256([]byte("transfer/"+*channel+"/uaeth")))
	log.Printf("Osmosis stand-in on %s (pool %d, AETH %s)", *listen, pool, aethDenom)
	log.Fatal(http.ListenAndServe(*listen, http.HandlerFunc(handle)))
}
