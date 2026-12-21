package onramp

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const webhookMaxAge = 5 * time.Minute

// VerifyStripeSignature checks Stripe-Signature (t=, v1= HMAC-SHA256 of "t.body").
func VerifyStripeSignature(payload []byte, header, secret string, now time.Time) error {
	if secret == "" {
		return fmt.Errorf("%w: stripe webhook secret unset", ErrBadSignature)
	}
	var ts string
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			ts = v
		case "v1":
			sigs = append(sigs, v)
		}
	}
	if ts == "" || len(sigs) == 0 {
		return ErrBadSignature
	}
	unix, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return ErrBadSignature
	}
	if absDuration(now.Sub(time.Unix(unix, 0))) > webhookMaxAge {
		return fmt.Errorf("%w: timestamp outside tolerance", ErrBadSignature)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(ts + "."))
	_, _ = mac.Write(payload)
	want := mac.Sum(nil)
	for _, s := range sigs {
		got, err := hex.DecodeString(s)
		if err != nil {
			continue
		}
		if subtle.ConstantTimeCompare(got, want) == 1 {
			return nil
		}
	}
	return ErrBadSignature
}

// VerifyCoinbaseSignature checks X-Webhook-Signature (v1 if present, else v0).
func VerifyCoinbaseSignature(payload []byte, header string, hdr http.Header, secret string, now time.Time) error {
	if secret == "" {
		return fmt.Errorf("%w: coinbase webhook secret unset", ErrBadSignature)
	}
	parts := map[string]string{}
	for _, seg := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(seg), "=")
		if !ok {
			continue
		}
		parts[k] = v
	}
	if parts["t"] == "" {
		return ErrBadSignature
	}
	unix, err := strconv.ParseInt(parts["t"], 10, 64)
	if err != nil || unix <= 0 {
		return ErrBadSignature
	}
	if absDuration(now.Sub(time.Unix(unix, 0))) > webhookMaxAge {
		return fmt.Errorf("%w: timestamp outside tolerance", ErrBadSignature)
	}
	var prefix, provided string
	if parts["v1"] != "" && parts["h"] != "" {
		names := strings.Fields(parts["h"])
		vals := make([]string, 0, len(names))
		for _, n := range names {
			vals = append(vals, hdr.Get(n))
		}
		prefix = parts["t"] + "." + parts["h"] + "." + strings.Join(vals, ".") + "."
		provided = parts["v1"]
	} else if parts["v0"] != "" {
		prefix = parts["t"] + "."
		provided = parts["v0"]
	} else {
		return ErrBadSignature
	}
	if len(provided) != 64 {
		return ErrBadSignature
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(prefix))
	_, _ = mac.Write(payload)
	want := hex.EncodeToString(mac.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(provided)), []byte(want)) != 1 {
		return ErrBadSignature
	}
	return nil
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// SignStripe is a test helper that builds a Stripe-Signature header.
func SignStripe(payload []byte, secret string, at time.Time) string {
	ts := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(ts + "."))
	_, _ = mac.Write(payload)
	return "t=" + ts + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

// SignCoinbaseV0 is a test helper for the v0 scheme.
func SignCoinbaseV0(payload []byte, secret string, at time.Time) string {
	ts := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(ts + "."))
	_, _ = mac.Write(payload)
	return "t=" + ts + ",v0=" + hex.EncodeToString(mac.Sum(nil))
}
