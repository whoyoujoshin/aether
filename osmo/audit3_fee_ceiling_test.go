package osmo

import (
	"context"
	"errors"
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// audit3 WAL-2: the ceilings are named, are mainnet's defaults, and can
// be set per Config.
func TestAudit3_Fee_CeilingsAreNamedAndConfigurable(t *testing.T) {
	if DefaultMaxFeeUosmo != 2_000_000 || DefaultMaxFeeUSDC != 1_000_000 {
		t.Fatalf("defaults changed: %d uosmo, %d USDC: update desktop/README.md too", DefaultMaxFeeUosmo, DefaultMaxFeeUSDC)
	}
	cfg := Mainnet()
	if cfg.MaxFeeUosmo != DefaultMaxFeeUosmo || cfg.MaxFeeUSDC != DefaultMaxFeeUSDC {
		t.Fatal("mainnet doesn't carry the default ceilings")
	}
	node, c, kr := audit3FeeSetup(t, sdk.NewInt64Coin(cfg.USDC, 3_000_000), sdk.NewInt64Coin("uosmo", 50_000_000))
	node.baseFee = `{"base_fee":"140"}`
	_, _, err := c.Swap(context.Background(), kr, sdkmath.NewInt(100_000), sdkmath.NewInt(1))
	if !errors.Is(err, ErrFeeAboveCeiling) {
		t.Fatalf("want ErrFeeAboveCeiling, got %v", err)
	}
	// A Config with a higher ceiling signs the same fee; a zero ceiling
	// means the default, never "no ceiling".
	c.Cfg.MaxFeeUosmo = 50_000_000
	c.Swap(context.Background(), kr, sdkmath.NewInt(100_000), sdkmath.NewInt(1))
	if got := node.signed(); len(got) != 1 || got[0].Amount.String() != "48300000uosmo" {
		t.Fatalf("with a 50 OSMO ceiling: signed %v", got)
	}
	c.Cfg.MaxFeeUosmo = 0
	if _, _, err := c.Swap(context.Background(), kr, sdkmath.NewInt(100_000), sdkmath.NewInt(1)); !errors.Is(err, ErrFeeAboveCeiling) {
		t.Fatalf("a zero ceiling: %v", err)
	}
	node.baseFee = `{"base_fee":"abc"}`
	if _, _, err := c.Swap(context.Background(), kr, sdkmath.NewInt(100_000), sdkmath.NewInt(1)); !errors.Is(err, ErrNodeAnswer) {
		t.Fatalf("an unreadable base fee: %v", err)
	}
	if len(node.signed()) != 1 {
		t.Fatal("signed again")
	}

	// checkFee itself: the only denoms, and never nothing.
	if err := c.checkFee(230_000, sdk.NewInt64Coin("uatom", 5)); !errors.Is(err, ErrFeeAboveCeiling) {
		t.Fatalf("a fee in another token: %v", err)
	}
	if err := c.checkFee(230_000, sdk.Coin{Denom: "uosmo", Amount: sdkmath.ZeroInt()}); err == nil {
		t.Fatal("a zero fee")
	}
	if err := c.checkFee(230_000, sdk.Coin{Denom: "uosmo"}); err == nil {
		t.Fatal("a nil fee")
	}
	if err := c.checkFee(MaxGas+1, sdk.NewInt64Coin("uosmo", 5)); err == nil {
		t.Fatal("gas over MaxGas")
	}
	if err := c.checkFee(0, sdk.NewInt64Coin("uosmo", 5)); err == nil {
		t.Fatal("no gas")
	}
}
