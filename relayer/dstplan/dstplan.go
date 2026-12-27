// Package dstplan plans a relay batch with the destination chain's
// address prefix in force.
//
// guarded.PlanBatch checks every message it builds, the client update
// included, against the message's own ValidateBasic, and IBC's
// ValidateBasic reads the signer through the SDK's process-wide bech32
// prefix. A relayer process talks to two chains with two prefixes and
// sets the destination's only when it signs (guarded.Send), so a plan
// made before that, on the first cycle or after a failed one, checked
// an osmo1/inj1/aether1 signer against "cosmos" and refused the whole
// cycle. Plan sets the prefix first.
//
// It lives in its own package, which aetherd doesn't import: aetherd
// links relayer/guarded (Helicase), and its prefix is sealed as "aether",
// the destination Helicase plans for.
package dstplan

import (
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/relayer"
	"github.com/whoyoujoshin/aether/relayer/guarded"
)

// UsePrefix makes c's prefix the process's account prefix.
func UsePrefix(c *relayer.Chain) {
	if c == nil || c.Bech32Prefix == "" {
		return
	}
	cfg := sdk.GetConfig()
	if cfg.GetBech32AccountAddrPrefix() == c.Bech32Prefix {
		return
	}
	cfg.SetBech32PrefixForAccount(c.Bech32Prefix, c.Bech32Prefix+"pub")
}

// Plan is guarded.PlanBatch with dst's prefix in force.
func Plan(src, dst *relayer.Chain, clientID, signer string, opts guarded.PlanOptions) (*guarded.Batch, error) {
	UsePrefix(dst)
	return guarded.PlanBatch(src, dst, clientID, signer, opts)
}

// For is a guarded.Runner PlanFunc for r: Plan from r.Src to r.Dst,
// signed by r.Dst's relayer key.
func For(r *guarded.Runner) func(guarded.PlanOptions) (*guarded.Batch, error) {
	return func(opts guarded.PlanOptions) (*guarded.Batch, error) {
		return Plan(r.Src, r.Dst, r.ClientID, r.Dst.FromAddrStr, opts)
	}
}

// LogSends has r tell logf, for every transaction that lands, how many
// messages it carried, the gas limit it was signed with and the fee:
// what --max-gas and --fee-reserve-updates are judged against
// (docs/RELAYER-GAS.md). The gas limit is the node's simulation times
// the gas adjustment, so gas used is a little under limit / adjustment.
// It keeps r's own SendFunc if one is set.
func LogSends(r *guarded.Runner, logf func(format string, args ...any)) {
	inner := r.SendFunc
	r.SendFunc = func(maxGas uint64, msgs ...sdk.Msg) (*guarded.Sent, error) {
		var sent *guarded.Sent
		var err error
		if inner != nil {
			sent, err = inner(maxGas, msgs...)
		} else {
			sent, err = guarded.Send(r.Dst, maxGas, msgs...)
		}
		if err == nil && sent != nil && logf != nil {
			logf("landed: %d message(s), gas limit %d, fee %s", len(msgs), sent.Gas, sent.Fee)
		}
		return sent, err
	}
}
