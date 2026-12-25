package refunds

import (
	"fmt"
	"strings"
	"unicode"

	"cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// ParseReceiptAmount reads a receipt's amount: a bare number of uaeth,
// or that number followed by another denom (paywall.ReceiptAmount).
func ParseReceiptAmount(s string) (math.Int, string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return math.Int{}, "", fmt.Errorf("receipt amount is empty")
	}
	i := 0
	for i < len(s) && unicode.IsDigit(rune(s[i])) {
		i++
	}
	if i == 0 {
		return math.Int{}, "", fmt.Errorf("receipt amount %q is not a number", s)
	}
	amt, err := wallet.ParseUaeth(s[:i])
	if err != nil {
		return math.Int{}, "", err
	}
	denom := s[i:]
	if denom == "" {
		denom = paywall.Asset
	}
	return amt, denom, nil
}

func paymentKey(scheme, payment string) string {
	payment = strings.TrimSpace(payment)
	switch scheme {
	case paywall.Scheme, "exact":
		return "tx:" + strings.ToUpper(payment)
	default:
		return scheme + ":" + payment
	}
}
