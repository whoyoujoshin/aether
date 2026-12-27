package osmo

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// Client reads Osmosis and sends transactions to it over REST.
type Client struct {
	Cfg  Config
	HTTP *http.Client
	// Broadcast, if set, is told each transaction's hash as soon as
	// Osmosis takes it, before the wait for its block: a caller that
	// records it can follow up that transaction rather than send again.
	Broadcast func(hash string)
}

// NewClient is a Client for cfg.
func NewClient(cfg Config) *Client {
	return &Client{Cfg: cfg, HTTP: &http.Client{Timeout: 20 * time.Second}}
}

// ErrNotFound is Osmosis answering that the thing asked for isn't there
// (an account that has never received anything, a settled packet).
var ErrNotFound = errors.New("not found on Osmosis")

// restError is a REST endpoint's own refusal, as opposed to its not
// answering: the next endpoint won't say otherwise.
type restError struct {
	Status  int
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *restError) Error() string {
	return fmt.Sprintf("Osmosis refused: %s (HTTP %d, code %d)", e.Message, e.Status, e.Code)
}

// do sends one request to each endpoint in turn until one answers.
func (c *Client) do(ctx context.Context, method, path string, body []byte, out any) error {
	var last error
	for _, base := range c.Cfg.REST {
		err := c.doOne(ctx, strings.TrimRight(base, "/"), method, path, body, out)
		if err == nil {
			return nil
		}
		var re *restError
		if errors.Is(err, ErrNotFound) || errors.As(err, &re) {
			return err
		}
		last = err
	}
	if last == nil {
		last = errors.New("no Osmosis REST endpoint configured")
	}
	return last
}

func (c *Client) doOne(ctx context.Context, base, method, path string, body []byte, out any) error {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		return json.Unmarshal(b, out)
	case resp.StatusCode == http.StatusNotFound:
		return ErrNotFound
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 || resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%s: HTTP %d", base, resp.StatusCode) // try the next endpoint
	}
	re := &restError{Status: resp.StatusCode}
	if json.Unmarshal(b, re) != nil || re.Message == "" {
		re.Message = strings.TrimSpace(string(b))
	}
	// gRPC NotFound (code 5) comes back as 400 or 404 depending on the node.
	if re.Code == 5 || strings.Contains(re.Message, "not found") {
		return ErrNotFound
	}
	return re
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

// Balances is addr's balances on Osmosis (none for an account that has
// never received anything).
func (c *Client) Balances(ctx context.Context, addr string) (sdk.Coins, error) {
	var out struct {
		Balances []struct {
			Denom  string `json:"denom"`
			Amount string `json:"amount"`
		} `json:"balances"`
	}
	if err := c.get(ctx, "/cosmos/bank/v1beta1/balances/"+addr+"?pagination.limit=200", &out); err != nil {
		if errors.Is(err, ErrNotFound) {
			return sdk.Coins{}, nil
		}
		return nil, err
	}
	var coins sdk.Coins
	for _, b := range out.Balances {
		n, ok := sdkmath.NewIntFromString(b.Amount)
		if ok && n.IsPositive() {
			coins = append(coins, sdk.Coin{Denom: b.Denom, Amount: n})
		}
	}
	return coins.Sort(), nil
}

// account is addr's account number and sequence; ErrNotFound until the
// account has received something.
func (c *Client) account(ctx context.Context, addr string) (num, seq uint64, err error) {
	var out struct {
		Info struct {
			AccountNumber string `json:"account_number"`
			Sequence      string `json:"sequence"`
		} `json:"info"`
	}
	if err := c.get(ctx, "/cosmos/auth/v1beta1/account_info/"+addr, &out); err != nil {
		return 0, 0, err
	}
	if num, err = strconv.ParseUint(out.Info.AccountNumber, 10, 64); err != nil {
		return 0, 0, fmt.Errorf("account %s: unreadable account number", addr)
	}
	seq, _ = strconv.ParseUint(out.Info.Sequence, 10, 64)
	return num, seq, nil
}

// Quote is Osmosis's own estimate of what tokenIn buys of outDenom in the
// pool, after the pool's swap fee and Osmosis's taker fee.
func (c *Client) Quote(ctx context.Context, tokenIn sdk.Coin, outDenom string) (sdkmath.Int, error) {
	var out struct {
		TokenOutAmount string `json:"token_out_amount"`
	}
	path := fmt.Sprintf("/osmosis/poolmanager/v1beta1/%d/estimate/single_pool_swap_exact_amount_in?pool_id=%d&token_in=%s&token_out_denom=%s",
		c.Cfg.Pool, c.Cfg.Pool, url.QueryEscape(tokenIn.String()), url.QueryEscape(outDenom))
	if err := c.get(ctx, path, &out); err != nil {
		return sdkmath.Int{}, err
	}
	n, ok := sdkmath.NewIntFromString(out.TokenOutAmount)
	if !ok || !n.IsPositive() {
		return sdkmath.Int{}, fmt.Errorf("Osmosis estimates nothing for %s", tokenIn)
	}
	return n, nil
}

// Pool is the pool's two reserves and swap fee.
type Pool struct {
	AETH, USDC sdkmath.Int
	SwapFee    string
}

// ReadPool reads the pool's reserves.
func (c *Client) ReadPool(ctx context.Context) (Pool, error) {
	var out struct {
		Pool struct {
			PoolParams struct {
				SwapFee string `json:"swap_fee"`
			} `json:"pool_params"`
			PoolAssets []struct {
				Token struct {
					Denom  string `json:"denom"`
					Amount string `json:"amount"`
				} `json:"token"`
			} `json:"pool_assets"`
		} `json:"pool"`
	}
	if err := c.get(ctx, fmt.Sprintf("/osmosis/poolmanager/v1beta1/pools/%d", c.Cfg.Pool), &out); err != nil {
		return Pool{}, err
	}
	p := Pool{SwapFee: out.Pool.PoolParams.SwapFee}
	aeth := c.Cfg.AETHDenom()
	for _, a := range out.Pool.PoolAssets {
		n, ok := sdkmath.NewIntFromString(a.Token.Amount)
		if !ok {
			continue
		}
		switch a.Token.Denom {
		case aeth:
			p.AETH = n
		case c.Cfg.USDC:
			p.USDC = n
		}
	}
	if p.AETH.IsNil() || p.USDC.IsNil() {
		return Pool{}, fmt.Errorf("pool %d doesn't hold AETH and USDC", c.Cfg.Pool)
	}
	return p, nil
}

// ErrFeeAboveCeiling is a fee the node's answers work out to that is over
// this wallet's ceiling (DefaultMaxFeeUosmo, DefaultMaxFeeUSDC): nothing
// is signed.
var ErrFeeAboveCeiling = errors.New("fee above this wallet's ceiling")

// ErrNodeAnswer is an Osmosis node's answer about fees or gas that isn't
// a usable number (missing, zero, negative, not a number, absurdly
// large): nothing is signed on it.
var ErrNodeAnswer = errors.New("Osmosis's node gave an unusable answer")

// nodeDecimal reads a positive decimal number a node sent ("0.0025",
// "5"), strictly: digits with an optional fraction, no sign, exponent,
// "Inf" or "NaN", and short enough to be a price.
func nodeDecimal(s, what string) (*big.Rat, error) {
	if s == "" {
		return nil, fmt.Errorf("%w: no %s", ErrNodeAnswer, what)
	}
	if len(s) > 60 {
		return nil, fmt.Errorf("%w: %s is %d characters long", ErrNodeAnswer, what, len(s))
	}
	dot := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
		case c == '.' && !dot && i > 0 && i < len(s)-1:
			dot = true
		default:
			return nil, fmt.Errorf("%w: %s %q isn't a number", ErrNodeAnswer, what, s)
		}
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, fmt.Errorf("%w: %s %q isn't a number", ErrNodeAnswer, what, s)
	}
	if r.Sign() <= 0 {
		return nil, fmt.Errorf("%w: %s %q isn't more than zero", ErrNodeAnswer, what, s)
	}
	return r, nil
}

// fallbackGasPrice is what Tokyo's relayer pays, used when no endpoint
// answers the base-fee question at all.
var fallbackGasPrice = big.NewRat(5, 100)

// gasPrice is the uosmo a unit of gas is priced at: Osmosis's current
// base fee with room to rise, never under the floor. A node that can't be
// asked leaves the fallback price; one that answers something that isn't
// a positive number is an error (the fee ceiling bounds an answer that is
// merely too high).
func (c *Client) gasPrice(ctx context.Context) (*big.Rat, error) {
	var out struct {
		BaseFee *string `json:"base_fee"`
	}
	price := new(big.Rat).Set(fallbackGasPrice)
	if err := c.get(ctx, "/osmosis/txfees/v1beta1/cur_eip_base_fee", &out); err == nil {
		if out.BaseFee == nil {
			return nil, fmt.Errorf("%w: no base fee", ErrNodeAnswer)
		}
		f, err := nodeDecimal(*out.BaseFee, "base fee")
		if err != nil {
			return nil, err
		}
		price = f.Mul(f, big.NewRat(3, 2))
	}
	floor := new(big.Rat)
	floor.SetFloat64(c.Cfg.GasPriceFloor)
	if price.Cmp(floor) < 0 {
		return floor, nil
	}
	return price, nil
}

// ceilRat is r rounded up to a whole number.
func ceilRat(r *big.Rat) *big.Int {
	q, m := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if m.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

// maxFee is the ceiling for a fee paid in denom, and whether fees are
// paid in denom at all.
func (c *Client) maxFee(denom string) (sdkmath.Int, bool) {
	switch denom {
	case "uosmo":
		if c.Cfg.MaxFeeUosmo != 0 {
			return sdkmath.NewIntFromUint64(c.Cfg.MaxFeeUosmo), true
		}
		return sdkmath.NewIntFromUint64(DefaultMaxFeeUosmo), true
	case c.Cfg.USDC:
		if c.Cfg.MaxFeeUSDC != 0 {
			return sdkmath.NewIntFromUint64(c.Cfg.MaxFeeUSDC), true
		}
		return sdkmath.NewIntFromUint64(DefaultMaxFeeUSDC), true
	}
	return sdkmath.Int{}, false
}

// checkFee is the last word before a transaction is signed: its fee is
// one coin, in OSMO or the pool's USDC, more than nothing and no more
// than the ceiling, for no more than MaxGas. Everything the node said
// about gas and prices ends up in these two numbers.
func (c *Client) checkFee(gas uint64, fee sdk.Coin) error {
	if gas == 0 || gas > MaxGas {
		return fmt.Errorf("%w: a gas limit of %d (at most %d): nothing was signed", ErrFeeAboveCeiling, gas, MaxGas)
	}
	max, ok := c.maxFee(fee.Denom)
	if !ok {
		return fmt.Errorf("%w: a fee in %s, which this wallet doesn't pay fees in: nothing was signed", ErrFeeAboveCeiling, fee.Denom)
	}
	if fee.Amount.IsNil() || !fee.Amount.IsPositive() {
		return fmt.Errorf("%w: a fee of nothing: nothing was signed", ErrNodeAnswer)
	}
	if fee.Amount.GT(max) {
		name := "OSMO"
		if fee.Denom != "uosmo" {
			name = "USDC"
		}
		return fmt.Errorf("Osmosis's node asks a fee of %s %s, %w of %s %s: nothing was signed", formatMicro(fee.Amount), name, ErrFeeAboveCeiling, formatMicro(max), name)
	}
	return nil
}

// feeIn is the fee for gas, in uosmo when the account holds enough and
// otherwise in another token it holds that Osmosis takes for fees (USDC),
// converted at Osmosis's own spot price with a margin. The caller checks
// the result against the ceiling (checkFee) before signing.
func (c *Client) feeIn(ctx context.Context, gas uint64, held sdk.Coins) (sdk.Coin, error) {
	if gas == 0 || gas > MaxGas {
		return sdk.Coin{}, fmt.Errorf("%w: a gas limit of %d (at most %d): nothing was signed", ErrFeeAboveCeiling, gas, MaxGas)
	}
	price, err := c.gasPrice(ctx)
	if err != nil {
		return sdk.Coin{}, err
	}
	uosmo := sdkmath.NewIntFromBigInt(ceilRat(new(big.Rat).Mul(new(big.Rat).SetUint64(gas), price)))
	if !uosmo.IsPositive() {
		return sdk.Coin{}, fmt.Errorf("%w: a fee of nothing", ErrNodeAnswer)
	}
	if held.AmountOf("uosmo").GTE(uosmo) {
		return sdk.NewCoin("uosmo", uosmo), nil
	}
	// Say so here when the OSMO fee itself is over the ceiling: the
	// account's balance isn't the problem.
	if max, _ := c.maxFee("uosmo"); uosmo.GT(max) {
		return sdk.Coin{}, c.checkFee(gas, sdk.Coin{Denom: "uosmo", Amount: uosmo})
	}
	var out struct {
		SpotPrice *string `json:"spot_price"`
	}
	if err := c.get(ctx, "/osmosis/txfees/v1beta1/spot_price_by_denom?denom="+url.QueryEscape(c.Cfg.USDC), &out); err != nil {
		return sdk.Coin{}, fmt.Errorf("the Osmosis account needs about %s OSMO for the fee (USDC isn't taken for fees: %v)", formatMicro(uosmo), err)
	}
	// spot_price is uosmo per unit of the fee token.
	if out.SpotPrice == nil {
		return sdk.Coin{}, fmt.Errorf("the Osmosis account needs about %s OSMO for the fee (%w: no spot price for USDC)", formatMicro(uosmo), ErrNodeAnswer)
	}
	spot, err := nodeDecimal(*out.SpotPrice, "spot price")
	if err != nil {
		return sdk.Coin{}, fmt.Errorf("the Osmosis account needs about %s OSMO for the fee (%w)", formatMicro(uosmo), err)
	}
	need := new(big.Rat).Quo(new(big.Rat).SetInt(uosmo.BigInt()), spot)
	need.Mul(need, big.NewRat(5, 4))
	amt := ceilRat(need)
	if amt.Sign() <= 0 {
		amt = big.NewInt(1)
	}
	if amt.BitLen() > 128 {
		return sdk.Coin{}, fmt.Errorf("%w: a USDC fee beyond counting at spot price %s: nothing was signed", ErrFeeAboveCeiling, *out.SpotPrice)
	}
	fee := sdk.Coin{Denom: c.Cfg.USDC, Amount: sdkmath.NewIntFromBigInt(amt)}
	if err := c.checkFee(gas, fee); err != nil {
		return sdk.Coin{}, err
	}
	if held.AmountOf(c.Cfg.USDC).LT(fee.Amount) {
		return sdk.Coin{}, fmt.Errorf("the Osmosis account can't pay the fee: about %s OSMO or %s USDC", formatMicro(uosmo), formatMicro(fee.Amount))
	}
	return fee, nil
}

// simulate is the gas txBytes uses: a whole number above zero and no more
// than MaxGas, or an error.
func (c *Client) simulate(ctx context.Context, txBytes []byte) (uint64, error) {
	body, _ := json.Marshal(map[string]string{"tx_bytes": base64.StdEncoding.EncodeToString(txBytes)})
	var out struct {
		GasInfo struct {
			GasUsed string `json:"gas_used"`
		} `json:"gas_info"`
	}
	if err := c.do(ctx, http.MethodPost, "/cosmos/tx/v1beta1/simulate", body, &out); err != nil {
		return 0, err
	}
	used, err := strconv.ParseUint(out.GasInfo.GasUsed, 10, 64)
	if err != nil || used == 0 {
		return 0, fmt.Errorf("%w: simulated gas %q", ErrNodeAnswer, out.GasInfo.GasUsed)
	}
	if used > MaxGas {
		return 0, fmt.Errorf("%w: the node says it takes %d gas (at most %d): nothing was signed", ErrFeeAboveCeiling, used, MaxGas)
	}
	return used, nil
}

// TxResult is a transaction's outcome on Osmosis.
type TxResult struct {
	Hash   string
	Height int64
	Code   uint32
	Log    string
	Events []Event
}

// Event is one of a transaction's events.
type Event struct {
	Type       string
	Attributes map[string]string
}

// Attr is the first event of type typ's attribute key.
func (r TxResult) Attr(typ, key string) string {
	for _, e := range r.Events {
		if e.Type == typ {
			if v, ok := e.Attributes[key]; ok {
				return v
			}
		}
	}
	return ""
}

// broadcast sends txBytes and returns its hash once the node takes it.
func (c *Client) broadcast(ctx context.Context, txBytes []byte) (string, error) {
	body, _ := json.Marshal(map[string]string{"tx_bytes": base64.StdEncoding.EncodeToString(txBytes), "mode": "BROADCAST_MODE_SYNC"})
	var out struct {
		TxResponse struct {
			TxHash string `json:"txhash"`
			Code   uint32 `json:"code"`
			RawLog string `json:"raw_log"`
		} `json:"tx_response"`
	}
	if err := c.do(ctx, http.MethodPost, "/cosmos/tx/v1beta1/txs", body, &out); err != nil {
		return "", err
	}
	if out.TxResponse.Code != 0 && out.TxResponse.Code != 19 { // 19: already in the mempool
		return out.TxResponse.TxHash, fmt.Errorf("Osmosis refused the transaction: %s (code %d)", out.TxResponse.RawLog, out.TxResponse.Code)
	}
	if c.Broadcast != nil {
		c.Broadcast(out.TxResponse.TxHash)
	}
	return out.TxResponse.TxHash, nil
}

// Tx looks a transaction up; ErrNotFound until it's in a block.
func (c *Client) Tx(ctx context.Context, hash string) (TxResult, error) {
	var out struct {
		TxResponse struct {
			Height string `json:"height"`
			TxHash string `json:"txhash"`
			Code   uint32 `json:"code"`
			RawLog string `json:"raw_log"`
			Events []struct {
				Type       string `json:"type"`
				Attributes []struct {
					Key   string `json:"key"`
					Value string `json:"value"`
				} `json:"attributes"`
			} `json:"events"`
		} `json:"tx_response"`
	}
	if err := c.get(ctx, "/cosmos/tx/v1beta1/txs/"+hash, &out); err != nil {
		return TxResult{}, err
	}
	r := TxResult{Hash: out.TxResponse.TxHash, Code: out.TxResponse.Code, Log: out.TxResponse.RawLog}
	r.Height, _ = strconv.ParseInt(out.TxResponse.Height, 10, 64)
	for _, e := range out.TxResponse.Events {
		ev := Event{Type: e.Type, Attributes: map[string]string{}}
		for _, a := range e.Attributes {
			if _, seen := ev.Attributes[a.Key]; !seen {
				ev.Attributes[a.Key] = a.Value
			}
		}
		r.Events = append(r.Events, ev)
	}
	return r, nil
}

// WaitTx waits for hash to land in a block (up to a minute and a half).
func (c *Client) WaitTx(ctx context.Context, hash string) (TxResult, error) {
	deadline := time.Now().Add(90 * time.Second)
	for {
		r, err := c.Tx(ctx, hash)
		if err == nil {
			if r.Code != 0 {
				return r, fmt.Errorf("transaction %s failed on Osmosis: %s (code %d)", hash, r.Log, r.Code)
			}
			return r, nil
		}
		if !errors.Is(err, ErrNotFound) && time.Now().After(deadline) {
			return TxResult{}, err
		}
		if time.Now().After(deadline) {
			return TxResult{}, fmt.Errorf("transaction %s isn't in a block on Osmosis after 90 s", hash)
		}
		select {
		case <-ctx.Done():
			return TxResult{}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// PacketPending says whether Osmosis still holds the commitment of the
// packet it sent with seq over Channel: true until the packet is
// acknowledged (or timed out and refunded).
func (c *Client) PacketPending(ctx context.Context, seq uint64) (bool, error) {
	var out struct {
		Commitment string `json:"commitment"`
	}
	err := c.get(ctx, fmt.Sprintf("/ibc/core/channel/v1/channels/%s/ports/transfer/packet_commitments/%d", c.Cfg.Channel, seq), &out)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return out.Commitment != "", nil
}

func formatMicro(n sdkmath.Int) string {
	s := n.String()
	for len(s) < 7 {
		s = "0" + s
	}
	whole, frac := s[:len(s)-6], strings.TrimRight(s[len(s)-6:], "0")
	if frac == "" {
		return whole
	}
	return whole + "." + frac
}
