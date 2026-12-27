package osmo

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	sdkmath "cosmossdk.io/math"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	"google.golang.org/protobuf/encoding/protowire"
)

// swapTypeURL is Osmosis's poolmanager swap (osmosis/poolmanager/v1beta1/tx.proto).
const swapTypeURL = "/osmosis.poolmanager.v1beta1.MsgSwapExactAmountIn"

// swapMsg encodes MsgSwapExactAmountIn by hand, field by field as
// Osmosis's proto has it:
//
//	message MsgSwapExactAmountIn {
//	  string sender = 1;
//	  repeated SwapAmountInRoute routes = 2;  // {uint64 pool_id = 1; string token_out_denom = 2;}
//	  cosmos.base.v1beta1.Coin token_in = 3;  // {string denom = 1; string amount = 2;}
//	  string token_out_min_amount = 4;
//	}
func swapMsg(sender string, pool uint64, outDenom string, in sdk.Coin, minOut sdkmath.Int) *codectypes.Any {
	var route []byte
	route = protowire.AppendTag(route, 1, protowire.VarintType)
	route = protowire.AppendVarint(route, pool)
	route = protowire.AppendTag(route, 2, protowire.BytesType)
	route = protowire.AppendString(route, outDenom)

	var coin []byte
	coin = protowire.AppendTag(coin, 1, protowire.BytesType)
	coin = protowire.AppendString(coin, in.Denom)
	coin = protowire.AppendTag(coin, 2, protowire.BytesType)
	coin = protowire.AppendString(coin, in.Amount.String())

	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendString(b, sender)
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	b = protowire.AppendBytes(b, route)
	b = protowire.AppendTag(b, 3, protowire.BytesType)
	b = protowire.AppendBytes(b, coin)
	b = protowire.AppendTag(b, 4, protowire.BytesType)
	b = protowire.AppendString(b, minOut.String())
	return &codectypes.Any{TypeUrl: swapTypeURL, Value: b}
}

func anyOf(m interface {
	Marshal() ([]byte, error)
}, typeURL string) (*codectypes.Any, error) {
	b, err := m.Marshal()
	if err != nil {
		return nil, err
	}
	return &codectypes.Any{TypeUrl: typeURL, Value: b}, nil
}

// ErrNoAccount is an Osmosis account that has never received anything:
// it can't sign until it has (and holds something for the fee).
var ErrNoAccount = errors.New("the Osmosis account has no funds yet: send USDC (and a little OSMO for fees) to its address first")

// send signs msgs with the Osmosis key and sends them, waiting for the
// block. spend is what the messages take from the account, so a fee in
// the same token leaves room for it.
func (c *Client) send(ctx context.Context, kr keyring.Keyring, msgs []*codectypes.Any, spend sdk.Coins, memo string) (TxResult, error) {
	addr, err := Address(kr, c.Cfg.Prefix)
	if err != nil {
		return TxResult{}, err
	}
	rec, err := kr.Key(KeyName)
	if err != nil {
		return TxResult{}, err
	}
	pub, err := rec.GetPubKey()
	if err != nil {
		return TxResult{}, err
	}
	pubAny, err := codectypes.NewAnyWithValue(pub)
	if err != nil {
		return TxResult{}, err
	}
	num, seq, err := c.account(ctx, addr)
	if errors.Is(err, ErrNotFound) {
		return TxResult{}, ErrNoAccount
	}
	if err != nil {
		return TxResult{}, err
	}
	held, err := c.Balances(ctx, addr)
	if err != nil {
		return TxResult{}, err
	}
	for _, s := range spend {
		if held.AmountOf(s.Denom).LT(s.Amount) {
			return TxResult{}, fmt.Errorf("the Osmosis account holds %s %s, less than %s", held.AmountOf(s.Denom), s.Denom, s.Amount)
		}
	}
	left, _ := held.SafeSub(spend...)

	body := txtypes.TxBody{Messages: msgs, Memo: memo}
	bodyBytes, err := body.Marshal()
	if err != nil {
		return TxResult{}, err
	}
	authInfo := func(gas uint64, fee sdk.Coins) ([]byte, error) {
		ai := txtypes.AuthInfo{
			SignerInfos: []*txtypes.SignerInfo{{
				PublicKey: pubAny,
				ModeInfo:  &txtypes.ModeInfo{Sum: &txtypes.ModeInfo_Single_{Single: &txtypes.ModeInfo_Single{Mode: signing.SignMode_SIGN_MODE_DIRECT}}},
				Sequence:  seq,
			}},
			Fee: &txtypes.Fee{Amount: fee, GasLimit: gas},
		}
		return ai.Marshal()
	}
	// Simulate with no fee and an empty signature for the gas.
	simAuth, err := authInfo(0, nil)
	if err != nil {
		return TxResult{}, err
	}
	simRaw := txtypes.TxRaw{BodyBytes: bodyBytes, AuthInfoBytes: simAuth, Signatures: [][]byte{{}}}
	simBytes, err := simRaw.Marshal()
	if err != nil {
		return TxResult{}, err
	}
	used, err := c.simulate(ctx, simBytes)
	if err != nil {
		return TxResult{}, fmt.Errorf("Osmosis wouldn't run it: %w", err)
	}
	gas := used*14/10 + 20_000 // used is at most MaxGas (simulate), so this can't wrap
	fee, err := c.feeIn(ctx, gas, left)
	if err != nil {
		return TxResult{}, err
	}
	// The one place every transaction passes before it is signed.
	if err := c.checkFee(gas, fee); err != nil {
		return TxResult{}, err
	}
	authBytes, err := authInfo(gas, sdk.NewCoins(fee))
	if err != nil {
		return TxResult{}, err
	}
	doc := txtypes.SignDoc{BodyBytes: bodyBytes, AuthInfoBytes: authBytes, ChainId: c.Cfg.ChainID, AccountNumber: num}
	docBytes, err := doc.Marshal()
	if err != nil {
		return TxResult{}, err
	}
	sig, _, err := kr.Sign(KeyName, docBytes, signing.SignMode_SIGN_MODE_DIRECT)
	if err != nil {
		return TxResult{}, err
	}
	raw := txtypes.TxRaw{BodyBytes: bodyBytes, AuthInfoBytes: authBytes, Signatures: [][]byte{sig}}
	txBytes, err := raw.Marshal()
	if err != nil {
		return TxResult{}, err
	}
	hash, err := c.broadcast(ctx, txBytes)
	if err != nil {
		return TxResult{}, err
	}
	return c.WaitTx(ctx, hash)
}

// Swap spends usdc in the pool for AETH, refusing to fill below minAETH,
// and returns the AETH it got.
func (c *Client) Swap(ctx context.Context, kr keyring.Keyring, usdc, minAETH sdkmath.Int) (TxResult, sdkmath.Int, error) {
	return c.swapIn(ctx, kr, sdk.NewCoin(c.Cfg.USDC, usdc), c.Cfg.AETHDenom(), minAETH)
}

// Sell spends aeth (AETH on Osmosis, in uaeth) in the pool for USDC,
// refusing to fill below minUSDC, and returns the USDC it got.
func (c *Client) Sell(ctx context.Context, kr keyring.Keyring, aeth, minUSDC sdkmath.Int) (TxResult, sdkmath.Int, error) {
	return c.swapIn(ctx, kr, sdk.NewCoin(c.Cfg.AETHDenom(), aeth), c.Cfg.USDC, minUSDC)
}

func (c *Client) swapIn(ctx context.Context, kr keyring.Keyring, in sdk.Coin, outDenom string, minOut sdkmath.Int) (TxResult, sdkmath.Int, error) {
	// A swap with no minimum fills at any price: never sign one.
	if minOut.IsNil() || !minOut.IsPositive() {
		return TxResult{}, sdkmath.Int{}, errors.New("a swap needs a minimum to accept: nothing was signed")
	}
	addr, err := Address(kr, c.Cfg.Prefix)
	if err != nil {
		return TxResult{}, sdkmath.Int{}, err
	}
	msg := swapMsg(addr, c.Cfg.Pool, outDenom, in, minOut)
	r, err := c.send(ctx, kr, []*codectypes.Any{msg}, sdk.NewCoins(in), "")
	if err != nil {
		return r, sdkmath.Int{}, err
	}
	out, err := swappedOut(r, outDenom)
	return r, out, err
}

// swappedOut reads what the swap paid from its token_swapped event.
func swappedOut(r TxResult, denom string) (sdkmath.Int, error) {
	for _, e := range r.Events {
		if e.Type != "token_swapped" {
			continue
		}
		coins, err := sdk.ParseCoinsNormalized(e.Attributes["tokens_out"])
		if err != nil {
			continue
		}
		if n := coins.AmountOf(denom); n.IsPositive() {
			return n, nil
		}
	}
	return sdkmath.Int{}, fmt.Errorf("swap %s landed but its result can't be read: look the transaction up on an Osmosis explorer", r.Hash)
}

// SendHome sends amount uaeth-on-Osmosis to aetherAddr over the channel,
// with a 30-minute timeout, and returns the packet's sequence.
func (c *Client) SendHome(ctx context.Context, kr keyring.Keyring, amount sdkmath.Int, aetherAddr string) (TxResult, uint64, error) {
	addr, err := Address(kr, c.Cfg.Prefix)
	if err != nil {
		return TxResult{}, 0, err
	}
	coin := sdk.NewCoin(c.Cfg.AETHDenom(), amount)
	m := &transfertypes.MsgTransfer{
		SourcePort: "transfer", SourceChannel: c.Cfg.Channel, Token: coin, Sender: addr, Receiver: aetherAddr,
		TimeoutTimestamp: uint64(time.Now().Add(30 * time.Minute).UnixNano()),
	}
	msg, err := anyOf(m, "/ibc.applications.transfer.v1.MsgTransfer")
	if err != nil {
		return TxResult{}, 0, err
	}
	r, err := c.send(ctx, kr, []*codectypes.Any{msg}, sdk.NewCoins(coin), "")
	if err != nil {
		return r, 0, err
	}
	seq, err := strconv.ParseUint(r.Attr("send_packet", "packet_sequence"), 10, 64)
	if err != nil {
		return r, 0, fmt.Errorf("transfer %s landed but its packet can't be read", r.Hash)
	}
	return r, seq, nil
}

// SendTo sends coin to another Osmosis address (taking USDC or OSMO back
// out of this account).
func (c *Client) SendTo(ctx context.Context, kr keyring.Keyring, to string, coin sdk.Coin) (TxResult, error) {
	addr, err := Address(kr, c.Cfg.Prefix)
	if err != nil {
		return TxResult{}, err
	}
	if !strings.HasPrefix(to, c.Cfg.Prefix+"1") {
		return TxResult{}, fmt.Errorf("%q isn't an %s1… address", to, c.Cfg.Prefix)
	}
	m := &banktypes.MsgSend{FromAddress: addr, ToAddress: to, Amount: sdk.NewCoins(coin)}
	msg, err := anyOf(m, "/cosmos.bank.v1beta1.MsgSend")
	if err != nil {
		return TxResult{}, err
	}
	return c.send(ctx, kr, []*codectypes.Any{msg}, sdk.NewCoins(coin), "")
}

// SwappedOut is what a swap transaction paid in denom, read from its
// token_swapped event: for a swap found again by its hash.
func SwappedOut(r TxResult, denom string) (sdkmath.Int, error) { return swappedOut(r, denom) }

// PacketSequence is the sequence of the packet a transfer transaction sent.
func PacketSequence(r TxResult) (uint64, error) {
	seq, err := strconv.ParseUint(r.Attr("send_packet", "packet_sequence"), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("transfer %s's packet can't be read", r.Hash)
	}
	return seq, nil
}
