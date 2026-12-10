// Package locshare is the signed opt-in an account uses to publish an
// approximate place on the explorer's globe. The account signs a short
// message with its ML-DSA-44 key; the explorer checks that signature
// against the key stored on the account. No transaction and no fee.
//
// The message is the same bytes in Go and in clients/ts (the web miner).
// clients/testdata/location.json is the shared vector.
package locshare

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Domain is the first line of every signed message.
const Domain = "aether-explorer-location/v1"

// MaxSkew is how far a request's timestamp may be from the explorer's clock.
const MaxSkew = 5 * time.Minute

const (
	ActionSet   = "set"
	ActionClear = "clear"

	PrecisionCity    = "city"
	PrecisionCountry = "country"
)

// Claim is what the account signed: publish (set) or remove (clear) its pin.
// Country and City are optional overrides; empty means "use this connection".
type Claim struct {
	Address   string
	Action    string
	Precision string
	Country   string
	City      string
	Timestamp int64
	Nonce     string
}

// Signed is the JSON body of POST /api/locations.
type Signed struct {
	Address   string `json:"address"`
	Action    string `json:"action"`
	Precision string `json:"precision"`
	Country   string `json:"country,omitempty"`
	City      string `json:"city,omitempty"`
	Timestamp int64  `json:"timestamp"`
	Nonce     string `json:"nonce"`
	PubKey    string `json:"pubKey"`
	Signature string `json:"signature"`
}

// Claim is the message this body claims to have signed.
func (s Signed) Claim() Claim {
	return Claim{
		Address: s.Address, Action: s.Action, Precision: s.Precision,
		Country: s.Country, City: s.City, Timestamp: s.Timestamp, Nonce: s.Nonce,
	}
}

// SigningBytes is the exact message the account signs. Empty country and
// city are a single "-" so a missing field can't be confused with a blank one.
func (c Claim) SigningBytes() []byte {
	country, city := c.Country, c.City
	if country == "" {
		country = "-"
	}
	if city == "" {
		city = "-"
	}
	return []byte(fmt.Sprintf(
		"%s\naddress:%s\naction:%s\nprecision:%s\ncountry:%s\ncity:%s\ntimestamp:%d\nnonce:%s\n",
		Domain, c.Address, c.Action, c.Precision, country, city, c.Timestamp, c.Nonce,
	))
}

var (
	nonceRe   = regexp.MustCompile(`^[0-9a-f]{32,64}$`)
	countryRe = regexp.MustCompile(`^[A-Z]{2}$`)
	dottedIP  = regexp.MustCompile(`(?:\d{1,3}\.){3}\d{1,3}`)
)

// Validate checks the claim's shape and that timestamp is near now.
// Country and city must already be in the form that was signed: a
// two-letter code, or a city CleanCity would leave unchanged.
func (c Claim) Validate(now time.Time) error {
	switch c.Action {
	case ActionSet, ActionClear:
	default:
		return errors.New(`action is "set" or "clear"`)
	}
	switch c.Precision {
	case PrecisionCity, PrecisionCountry:
	default:
		return errors.New(`precision is "city" or "country"`)
	}
	if c.Country != "" && !countryRe.MatchString(c.Country) {
		return errors.New("country is a two-letter code, or empty")
	}
	if c.City != "" {
		cleaned, err := CleanCity(c.City)
		if err != nil || cleaned != c.City {
			return errors.New("city isn't in the form this request signs")
		}
	}
	if c.Timestamp <= 0 {
		return errors.New("this request has expired; try again")
	}
	age := now.Sub(time.Unix(c.Timestamp, 0))
	if age < -MaxSkew || age > MaxSkew {
		return errors.New("this request has expired; try again")
	}
	if !nonceRe.MatchString(c.Nonce) {
		return errors.New("nonce must be 16 to 32 bytes, hex")
	}
	return nil
}

// CleanCity trims a city override and refuses anything that could carry
// a network address. The result is what gets signed and, for a city pin, stored.
func CleanCity(s string) (string, error) {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return "", nil
	}
	if utf8.RuneCountInString(s) > 48 {
		return "", errors.New("city is too long")
	}
	if dottedIP.MatchString(s) || strings.Contains(s, ":") {
		return "", errors.New("city can't be a network address")
	}
	for _, r := range s {
		if unicode.IsLetter(r) || r == ' ' || r == '-' || r == '\'' || r == '.' || r == ',' {
			continue
		}
		return "", errors.New("city has a character that isn't allowed")
	}
	return s, nil
}
