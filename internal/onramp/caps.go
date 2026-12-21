package onramp

import (
	"fmt"
	"time"
)

// Caps are treasury safety limits, in uaeth except USD fields.
type Caps struct {
	PerOrderUAETH       int64
	PerAddressHourUAETH int64
	PerAddressDayUAETH  int64
	GlobalDayUAETH      int64
	ReserveUAETH        int64
}

func (c Caps) withDefaults() Caps {
	if c.PerOrderUAETH <= 0 {
		c.PerOrderUAETH = 150_000 * uaethPerAETH
	}
	if c.PerAddressHourUAETH <= 0 {
		c.PerAddressHourUAETH = 200_000 * uaethPerAETH
	}
	if c.PerAddressDayUAETH <= 0 {
		c.PerAddressDayUAETH = 500_000 * uaethPerAETH
	}
	if c.GlobalDayUAETH <= 0 {
		c.GlobalDayUAETH = 2_000_000 * uaethPerAETH
	}
	if c.ReserveUAETH <= 0 {
		c.ReserveUAETH = 10_000 * uaethPerAETH
	}
	return c
}

// CheckCaps refuses a new quote or fulfillment that would break a limit
// or spend into the reserve.
func CheckCaps(c Caps, store *Store, address string, aethUaeth, treasuryUAETH int64, now time.Time) error {
	c = c.withDefaults()
	if aethUaeth > c.PerOrderUAETH {
		return fmt.Errorf("%w: order exceeds the per-order cap", ErrCap)
	}
	if treasuryUAETH-aethUaeth < c.ReserveUAETH {
		return fmt.Errorf("%w: treasury is at the reserve circuit-breaker", ErrPaused)
	}
	hour, err := store.OutflowSince(now.Add(-time.Hour), address)
	if err != nil {
		return err
	}
	if hour+aethUaeth > c.PerAddressHourUAETH {
		return fmt.Errorf("%w: address hourly cap", ErrCap)
	}
	day, err := store.OutflowSince(now.Add(-24*time.Hour), address)
	if err != nil {
		return err
	}
	if day+aethUaeth > c.PerAddressDayUAETH {
		return fmt.Errorf("%w: address daily cap", ErrCap)
	}
	global, err := store.OutflowSince(now.Add(-24*time.Hour), "")
	if err != nil {
		return err
	}
	if global+aethUaeth > c.GlobalDayUAETH {
		return fmt.Errorf("%w: daily outflow cap", ErrCap)
	}
	return nil
}

// RemainingDay is how much AETH (uaeth) the global daily cap still allows.
func RemainingDay(c Caps, store *Store, now time.Time) (int64, error) {
	c = c.withDefaults()
	used, err := store.OutflowSince(now.Add(-24*time.Hour), "")
	if err != nil {
		return 0, err
	}
	left := c.GlobalDayUAETH - used
	if left < 0 {
		return 0, nil
	}
	return left, nil
}
