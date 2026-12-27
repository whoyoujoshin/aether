package guarded

import (
	"context"
	"fmt"
	"github.com/whoyoujoshin/aether/relayer"
	"math"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/client/tx"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
)

// DefaultMaxGas is the most gas a relayer signs for in one transaction
// unless told otherwise. The fee is the configured gas price times the
// gas limit, and the gas limit comes from the node's own simulation: a
// node that answers with a huge number would otherwise have the relayer
// sign away its whole balance as the fee of one transaction. A client
// update of a chain with ~150 validators and a full batch of 20 packets
// come to a few million gas.
const DefaultMaxGas uint64 = 10_000_000

// SendError says at which step a send failed, which decides what a
// cycle does next.
type SendError struct {
	// Stage is "simulate" (the node refused the transaction before
	// anything was signed), "gas" (it would need more gas than the
	// ceiling; nothing was signed), "broadcast" (signed, and refused by
	// the node's mempool: no fee paid) or "block" (it failed in its
	// block, or never landed: the fee may be paid).
	Stage string
	Err   error
}

func (e *SendError) Error() string { return e.Err.Error() }
func (e *SendError) Unwrap() error { return e.Err }

// Sent is a transaction that landed.
type Sent struct {
	Events []abci.Event
	// Gas is the gas limit it was signed with, and Fee what that cost.
	Gas uint64
	Fee sdk.Coins
}

// SimulateGas asks c's node how much gas msgs use in one transaction,
// and returns that times the factory's gas adjustment. A node's answer
// without gas information is an error, as is one that overflows.
func SimulateGas(c *relayer.Chain, txf tx.Factory, msgs ...sdk.Msg) (gas uint64, err error) {
	defer recovered(&err, "simulating")
	txBytes, err := txf.BuildSimTx(msgs...)
	if err != nil {
		return 0, err
	}
	res, err := txtypes.NewServiceClient(c.ClientCtx).Simulate(context.Background(), &txtypes.SimulateRequest{TxBytes: txBytes})
	if err != nil {
		return 0, err
	}
	if res == nil || res.GasInfo == nil || res.GasInfo.GasUsed == 0 {
		return 0, fmt.Errorf("the node's simulation answered with no gas used")
	}
	adj := txf.GasAdjustment()
	if !(adj >= 1) { // also NaN
		adj = 1
	}
	f := adj * float64(res.GasInfo.GasUsed)
	if math.IsNaN(f) || math.IsInf(f, 0) || f >= float64(math.MaxInt64) {
		return 0, fmt.Errorf("the node's simulation answered with %d gas used", res.GasInfo.GasUsed)
	}
	return uint64(f), nil
}

// Send is SignAndBroadcast with a ceiling: it builds, signs and
// broadcasts msgs as c's signer and waits for the block, but signs
// nothing whose gas limit, simulated or fixed, is above maxGas (zero
// means DefaultMaxGas). Its errors are *SendError.
func Send(c *relayer.Chain, maxGas uint64, msgs ...sdk.Msg) (sent *Sent, err error) {
	defer func() {
		if r := recover(); r != nil {
			sent, err = nil, &SendError{Stage: "simulate", Err: fmt.Errorf("%s: sending: recovered from a panic: %v", c.Name, r)}
		}
	}()
	if maxGas == 0 {
		maxGas = DefaultMaxGas
	}
	setGlobalPrefix(c)
	txf, err := c.Factory.Prepare(c.ClientCtx)
	if err != nil {
		return nil, &SendError{Stage: "simulate", Err: fmt.Errorf("%s: preparing tx: %w", c.Name, err)}
	}
	if txf.SimulateAndExecute() {
		gas, err := SimulateGas(c, txf, msgs...)
		if err != nil {
			return nil, &SendError{Stage: "simulate", Err: fmt.Errorf("%s: simulating tx: %w", c.Name, err)}
		}
		txf = txf.WithGas(gas)
	}
	if txf.Gas() > maxGas {
		return nil, &SendError{Stage: "gas", Err: fmt.Errorf("%s: the transaction would need a gas limit of %d, above the ceiling of %d; nothing was signed", c.Name, txf.Gas(), maxGas)}
	}
	unsigned, err := txf.BuildUnsignedTx(msgs...)
	if err != nil {
		return nil, &SendError{Stage: "simulate", Err: fmt.Errorf("%s: building tx: %w", c.Name, err)}
	}
	fee := unsigned.GetTx().GetFee()
	if err := tx.Sign(context.Background(), txf, c.ClientCtx.FromName, unsigned, true); err != nil {
		return nil, &SendError{Stage: "simulate", Err: fmt.Errorf("%s: signing tx: %w", c.Name, err)}
	}
	txBytes, err := c.ClientCtx.TxConfig.TxEncoder()(unsigned.GetTx())
	if err != nil {
		return nil, &SendError{Stage: "simulate", Err: err}
	}
	res, err := c.ClientCtx.BroadcastTx(txBytes)
	if err != nil {
		return nil, &SendError{Stage: "block", Err: fmt.Errorf("%s: broadcasting tx: %w", c.Name, err)}
	}
	if res == nil {
		return nil, &SendError{Stage: "block", Err: fmt.Errorf("%s: broadcasting tx: the node gave no answer", c.Name)}
	}
	// Code 19 is the node saying it already has this tx: a retried
	// broadcast whose first try got through after all.
	if res.Code != 0 && res.Code != sdkerrors.ErrTxInMempoolCache.ABCICode() {
		return nil, &SendError{Stage: "broadcast", Err: fmt.Errorf("%s: tx %s rejected: code %d: %s", c.Name, res.TxHash, res.Code, res.RawLog)}
	}
	events, err := waitForTx(c, res.TxHash)
	if err != nil {
		return nil, &SendError{Stage: "block", Err: err}
	}
	return &Sent{Events: events, Gas: txf.Gas(), Fee: fee}, nil
}
