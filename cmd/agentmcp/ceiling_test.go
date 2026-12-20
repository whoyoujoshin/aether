package main

import (
	"fmt"
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/wallet"
)

// A node asking more than the wallet's ceiling surfaces as its own code,
// so an agent knows to change node rather than retry.
func TestClassify_GasPriceAboveCeiling(t *testing.T) {
	_, err := wallet.AutoFeeFor(sdk.NewDecCoins(sdk.NewDecCoin("uaeth", sdkmath.NewInt(1000))), "uaeth", 400_000, 1)
	if err == nil {
		t.Fatal("a 1000uaeth automatic price was accepted")
	}
	if got := classify(fmt.Errorf("fee: %w", err)).Code; got != codeGasPriceAboveCeiling {
		t.Fatalf("code %s, want %s", got, codeGasPriceAboveCeiling)
	}
}
