// Package osmo is an Osmosis account kept beside Aether accounts: it
// holds USDC on Osmosis and buys AETH with it in the AETH/USDC pool
// (pool 3737, docs/OSMOSIS-MAINNET.md), then sends the AETH home to an
// Aether account over the transfer channel. Aether can't hold USDC itself
// yet (its inflow cap lists no token, and the spread lock keeps
// governance from listing one), so the USDC stays on Osmosis.
//
// The key is an ordinary secp256k1 Osmosis key from its own 24 words, at
// Keplr's path for Osmosis (m/44'/118'/0'/0/0), so the same words open the
// same osmo1… account in Keplr or Leap. Transactions are built and signed
// here by hand (SIGN_MODE_DIRECT) and sent through Osmosis's public REST
// endpoints, so this package needs none of Osmosis's Go code.
package osmo

import (
	"crypto/sha256"
	"fmt"
)

// Fee ceilings (audit3 WAL-2). The fee of every transaction this package
// signs is worked out from what an Osmosis REST node says: its base fee,
// its simulated gas and, when the account pays in USDC, its spot price.
// A lying node could otherwise have the wallet sign away the account's
// whole OSMO or USDC as fee. A fee above these is refused before anything
// is signed (ErrFeeAboveCeiling), on every signing path: swap, send home
// and withdraw.
//
// PLACEHOLDERS: 2 OSMO and 1 USDC were chosen during the audit and are
// the owner's to set. A normal swap or transfer costs a few thousandths
// of an OSMO. Config.MaxFeeUosmo and Config.MaxFeeUSDC override them for
// one Config (0: these defaults).
const (
	// DefaultMaxFeeUosmo is the most uosmo one transaction may pay as
	// fee: 2 OSMO.
	DefaultMaxFeeUosmo uint64 = 2_000_000
	// DefaultMaxFeeUSDC is the most of the pool's USDC (in millionths)
	// one transaction may pay as fee when the account holds too little
	// OSMO: 1 USDC.
	DefaultMaxFeeUSDC uint64 = 1_000_000
	// MaxGas is the most gas one transaction may ask for. Nothing this
	// package sends comes near it (a swap or a transfer uses a few
	// hundred thousand); it bounds the node's simulated gas before any
	// arithmetic is done on it.
	MaxGas uint64 = 20_000_000
)

// Config names the Osmosis chain, its endpoints and the pool.
type Config struct {
	ChainID string
	// REST are Osmosis REST (LCD) endpoints, tried in order.
	REST   []string
	Prefix string
	// Channel is Osmosis's end of the Aether transfer channel; AETH's
	// denom on Osmosis is derived from it.
	Channel string
	// AetherChannel is Aether's end of the same channel.
	AetherChannel string
	Pool          uint64
	// USDC is the pool's other token as Osmosis names it.
	USDC string
	// GasPriceFloor is the least uosmo a unit of gas is priced at,
	// whatever Osmosis's current base fee says.
	GasPriceFloor float64
	// MaxFeeUosmo and MaxFeeUSDC are the fee ceilings in uosmo and in
	// millionths of the pool's USDC; 0 means DefaultMaxFeeUosmo and
	// DefaultMaxFeeUSDC.
	MaxFeeUosmo uint64
	MaxFeeUSDC  uint64
}

// Mainnet is osmosis-1 and aether-1's channel and pool there: AETH/USDC
// pool 3737 (created 2026-12-10) pairs AETH with Injective-issued USDC.
func Mainnet() Config {
	return Config{
		ChainID:       "osmosis-1",
		REST:          []string{"https://lcd.osmosis.zone", "https://osmosis-rest.publicnode.com"},
		Prefix:        "osmo",
		Channel:       "channel-111112",
		AetherChannel: "channel-0",
		Pool:          3737,
		USDC:          "ibc/794C7D7F3B857713878A3A1927251FA6AC1EEE520424C1F6FAFE9BA26D476138",
		GasPriceFloor: 0.0025,
		MaxFeeUosmo:   DefaultMaxFeeUosmo,
		MaxFeeUSDC:    DefaultMaxFeeUSDC,
	}
}

// AETHDenom is AETH's denom on Osmosis.
func (c Config) AETHDenom() string {
	return fmt.Sprintf("ibc/%X", sha256.Sum256([]byte("transfer/"+c.Channel+"/uaeth")))
}
