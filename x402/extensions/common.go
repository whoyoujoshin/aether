package extensions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/cosmos/cosmos-sdk/types/bech32"
)

const (
	// NetworkMainnet is the CAIP-2 id of aether-1.
	NetworkMainnet = "cosmos:aether-1"
	// AssetUAETH is Aether's native bank denom.
	AssetUAETH = "uaeth"
	// AddressPrefix is the account bech32 prefix.
	AddressPrefix = "aether"
	// EscrowModuleAccount holds funds locked by x/escrow.
	EscrowModuleAccount = "aether14pphss726thpwws3yc458hggufynm9x7hnt4kw"
	// JobBoardAddress is the job board's keyless address.
	JobBoardAddress = "aether1aenxfv4jqsdprtg3antm0zmf2ksgmpagnkxvsl"
	// MainnetArbiter is the Aether Arbiter on aether-1.
	MainnetArbiter = "aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c"
	// ActionAmount is the 1 uaeth sent with each job-board memo.
	ActionAmount = "1"

	ExtensionEscrowed = "escrowed-settlement"
	ExtensionSpending = "spending-policy"
	ExtensionWork     = "work-scheme"

	ProviderAetherEscrow = "aether-escrow"
	SpendingVersion      = "0.1"
	SpendingRegistry     = "cosmos:aether-1:accountauth"
)

var (
	amountRe  = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
	posAmtRe  = regexp.MustCompile(`^[1-9][0-9]*$`)
	networkRe = regexp.MustCompile(`^cosmos:[a-z0-9]+(-[a-z0-9]+)*$`)
	denomRe   = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9/:._-]{2,127}$`)
	hashRe    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	jobIDRe   = regexp.MustCompile(`^[0-9a-f]{16}$`)
	nonceRe   = regexp.MustCompile(`^[A-Za-z0-9._:-]{8,128}$`)
	priceRe   = regexp.MustCompile(`^[0-9]+(\.[0-9]+)? ?[A-Za-z][A-Za-z0-9/]{0,15}$`)
)

// Error is a fail-closed refusal with a stable reason code.
type Error struct {
	Reason  string
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return e.Reason
	}
	return e.Reason + ": " + e.Message
}

func refuse(reason, msg string) error {
	return &Error{Reason: reason, Message: msg}
}

func looksLikeEnvelope(data []byte) bool {
	var probe struct {
		Info json.RawMessage `json:"info"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return false
	}
	return len(probe.Info) > 0 && probe.Info[0] == '{'
}

func decodeStrict(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return refuse("invalid_payload", err.Error())
	}
	if dec.More() {
		return refuse("invalid_payload", "trailing data")
	}
	return nil
}

func validNetwork(n string) bool { return networkRe.MatchString(n) }

func validAmount(s string, allowZero bool) bool {
	if allowZero {
		return amountRe.MatchString(s)
	}
	return posAmtRe.MatchString(s)
}

func validDenom(d string) bool { return denomRe.MatchString(d) }

// ValidAddress reports whether s is a lowercase aether1 account address
// of 20 or 32 bytes (module accounts are 20; user accounts are 32).
func ValidAddress(s string) bool {
	if s == "" || s != strings.ToLower(s) {
		return false
	}
	hrp, bz, err := bech32.DecodeAndConvert(s)
	if err != nil || hrp != AddressPrefix {
		return false
	}
	return len(bz) == 20 || len(bz) == 32
}

func requireAddress(field, s string) error {
	if !ValidAddress(s) {
		return refuse("invalid_payload", field+" must be an aether1 address")
	}
	return nil
}

func requireNetwork(n string) error {
	if !validNetwork(n) {
		return refuse("invalid_network", "network must be cosmos:<chain-id>")
	}
	return nil
}

func utf8OK(s string) bool { return utf8.ValidString(s) }

func checkLen(field, s string, max int) error {
	if !utf8OK(s) {
		return refuse("invalid_payload", field+" must be UTF-8")
	}
	if len(s) > max {
		return refuse("invalid_payload", fmt.Sprintf("%s is over %d bytes", field, max))
	}
	return nil
}
