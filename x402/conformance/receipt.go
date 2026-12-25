package conformance

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/crypto/mldsa65"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// ReceiptOptions control offline receipt verification.
type ReceiptOptions struct {
	Pub           *mldsa65.PublicKey
	Authorization *paywall.OfferReceiptAuthorization
	PayTo         string
	Keys          wallet.AccountKeys
	Now           time.Time
	// MaxAge, if > 0, refuses an x402 receipt whose issuedAt is older.
	MaxAge time.Duration
	// FutureSkew is how far ahead issuedAt / receipt.at may be (default 5m).
	FutureSkew time.Duration
}

func (o ReceiptOptions) now() time.Time {
	if o.Now.IsZero() {
		return time.Now()
	}
	return o.Now
}

func (o ReceiptOptions) skew() time.Duration {
	if o.FutureSkew > 0 {
		return o.FutureSkew
	}
	return 5 * time.Minute
}

// Receipt verifies an Aether ML-DSA-44 receipt or a standard x402
// ML-DSA-65 offer-receipt. input is a file path, "-", a header value, or
// raw JSON / JWS. stdin is used when input is empty or "-".
func Receipt(input string, stdin []byte, opt ReceiptOptions) Report {
	rep := Report{Command: "receipt", Target: input}
	raw, err := readReceiptInput(input, stdin)
	if err != nil {
		rep.fail("input", err.Error())
		rep.Finish()
		return rep
	}
	assess := paywall.AssessAnyBytes(context.Background(), raw, paywall.AssessOptions{
		Keys:          opt.Keys,
		Pub:           opt.Pub,
		Authorization: opt.Authorization,
		PayTo:         opt.PayTo,
		Now:           opt.now().Unix(),
	})
	rep.check("signature", assess.Valid, assess.Format+" "+assess.Alg, assess.Problem)
	if !assess.Valid {
		rep.Finish()
		return rep
	}
	rep.pass("format", fmt.Sprintf("%s %s %s", assess.Format, assess.Alg, assess.Kind))
	checkReceiptInvariants(&rep, raw, assess, opt)
	rep.Finish()
	return rep
}

func checkReceiptInvariants(rep *Report, raw []byte, assess paywall.ArtifactReport, opt ReceiptOptions) {
	now := opt.now()
	switch assess.Format {
	case "aether-mldsa44":
		rep.check("canonical fields", assess.PayTo != "" && assess.Payer != "" && assess.Payment != "" && assess.Network != "",
			"payTo, payer, payment, network",
			"a required Aether receipt field is empty")
		if assess.Status < 100 || assess.Status > 599 {
			rep.fail("status", fmt.Sprintf("HTTP status %d is not a valid response status", assess.Status))
		} else {
			rep.pass("status", fmt.Sprintf("%d", assess.Status))
		}
		if assess.FailedPaidCall {
			rep.pass("failedPaidCall", "signed failed paid call (still a valid receipt)")
		} else {
			rep.pass("failedPaidCall", "false")
		}
		checkTimestamp(rep, "at", assess.At, now, opt)
	case "x402-offer-receipt":
		if assess.Kind == "offer" {
			rep.check("canonical fields", assess.PayTo != "" && assess.Network != "" && assess.Amount != "" && assess.ResourceURL != "",
				assess.ResourceURL,
				"a required offer field is empty")
			_, offer, err := paywall.VerifyOffer(extractJWS(raw, assess), opt.Pub)
			if err != nil {
				rep.fail("offer payload", err.Error())
				return
			}
			if offer.ValidUntil != 0 && now.Unix() > offer.ValidUntil {
				rep.fail("expiry", fmt.Sprintf("offer validUntil %d is in the past", offer.ValidUntil))
			} else if offer.ValidUntil != 0 {
				rep.pass("expiry", fmt.Sprintf("validUntil %d", offer.ValidUntil))
			} else {
				rep.skip("expiry", "offer has no validUntil")
			}
			return
		}
		rep.check("canonical fields", assess.Payer != "" && assess.Network != "" && assess.ResourceURL != "" && assess.IssuedAt != 0,
			assess.ResourceURL,
			"a required x402 receipt field is empty")
		checkTimestamp(rep, "issuedAt", assess.IssuedAt, now, opt)
		if opt.MaxAge > 0 && assess.IssuedAt > 0 && now.Sub(time.Unix(assess.IssuedAt, 0)) > opt.MaxAge {
			rep.fail("expiry", fmt.Sprintf("issuedAt is older than %s", opt.MaxAge))
		} else if opt.MaxAge > 0 {
			rep.pass("expiry", "within --max-age")
		} else {
			rep.skip("expiry", "x402 receipts have no signed expiry; pass --max-age to bound issuedAt")
		}
	default:
		rep.fail("format", "unrecognized receipt format")
	}
}

func checkTimestamp(rep *Report, name string, unix int64, now time.Time, opt ReceiptOptions) {
	if unix <= 0 {
		rep.fail(name, "timestamp is missing")
		return
	}
	at := time.Unix(unix, 0)
	if at.After(now.Add(opt.skew())) {
		rep.fail(name, fmt.Sprintf("%s is more than %s in the future", name, opt.skew()))
		return
	}
	rep.pass(name, at.UTC().Format(time.RFC3339))
}

func extractJWS(raw []byte, assess paywall.ArtifactReport) string {
	s := strings.TrimSpace(string(raw))
	if looksLikeCompactJWS(s) {
		return s
	}
	// AssessAny already verified; re-parse common wrappers for validUntil.
	var art paywall.JWSArtifact
	if jsonUnmarshal(raw, &art) == nil && art.Signature != "" {
		return art.Signature
	}
	return s
}

func looksLikeCompactJWS(s string) bool {
	return strings.Count(s, ".") == 2 && !strings.ContainsAny(s, " \n\t{}")
}

func readReceiptInput(input string, stdin []byte) ([]byte, error) {
	if input == "" || input == "-" {
		if len(stdin) == 0 {
			return nil, fmt.Errorf("empty receipt")
		}
		return stdin, nil
	}
	if bz, err := os.ReadFile(input); err == nil {
		return bz, nil
	}
	return []byte(input), nil
}
