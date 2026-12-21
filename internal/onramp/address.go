package onramp

import (
	"fmt"
	"strings"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/bech32"

	"github.com/whoyoujoshin/aether/app"
)

func init() { app.SetAddressPrefixes() }

// ValidAetherAddress reports whether s is a lowercase aether1 bech32
// account address. ML-DSA-44 accounts are 32 bytes (ADR-028); 20-byte
// addresses are accepted too so a future key type isn't locked out.
func ValidAetherAddress(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || s != strings.ToLower(s) || !strings.HasPrefix(s, "aether1") {
		return false
	}
	hrp, bz, err := bech32.DecodeAndConvert(s)
	if err != nil || hrp != "aether" {
		return false
	}
	if n := len(bz); n != 20 && n != 32 {
		return false
	}
	_, err = sdk.AccAddressFromBech32(s)
	return err == nil
}

// CheckAddress returns a typed error when s isn't an aether1 address.
func CheckAddress(s string) error {
	if !ValidAetherAddress(s) {
		return fmt.Errorf("%w: want a lowercase aether1... address", ErrInvalidAddress)
	}
	return nil
}
