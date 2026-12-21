package arena

import (
	"fmt"
	"strconv"
	"strings"
)

const uaethPerAETH = 1_000_000

// ParseUaeth reads "20000uaeth", "0.02 AETH" or "0.02AETH".
func ParseUaeth(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	lower := strings.ToLower(s)
	if strings.HasSuffix(lower, "uaeth") {
		n, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(lower, "uaeth")), 10, 64)
		return n, err == nil && n >= 0
	}
	unit := "aeth"
	num := lower
	if i := strings.IndexFunc(lower, func(r rune) bool { return r >= 'a' && r <= 'z' }); i >= 0 {
		num = strings.TrimSpace(lower[:i])
		unit = strings.TrimSpace(lower[i:])
	}
	if unit != "aeth" {
		return 0, false
	}
	f, err := strconv.ParseFloat(num, 64)
	if err != nil || f < 0 {
		return 0, false
	}
	return int64(f*uaethPerAETH + 0.5), true
}

// FormatAETH is uaeth as a short AETH string.
func FormatAETH(uaeth int64) string {
	if uaeth%uaethPerAETH == 0 {
		return fmt.Sprintf("%d AETH", uaeth/uaethPerAETH)
	}
	s := fmt.Sprintf("%.6f", float64(uaeth)/float64(uaethPerAETH))
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return s + " AETH"
}

func amountUaeth(amount, budget string) int64 {
	if n, ok := ParseUaeth(amount); ok {
		return n
	}
	if n, ok := ParseUaeth(budget); ok {
		return n
	}
	return 0
}
