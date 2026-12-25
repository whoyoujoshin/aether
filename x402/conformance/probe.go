package conformance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

var prefixOnce sync.Once

func setPrefixes() {
	prefixOnce.Do(app.SetAddressPrefixes)
}

func init() { setPrefixes() }

// ProbeOptions control a 402 probe.
type ProbeOptions struct {
	Network string // expected CAIP-2 network; default cosmos:aether-1
	Live    bool
	Timeout time.Duration
	Client  *http.Client
	Now     time.Time
}

func (o ProbeOptions) network() string {
	if o.Network != "" {
		return o.Network
	}
	return x402.Network("aether-1")
}

func (o ProbeOptions) client() *http.Client {
	if o.Client != nil {
		return o.Client
	}
	return Client(o.Timeout)
}

func (o ProbeOptions) now() time.Time {
	if o.Now.IsZero() {
		return time.Now()
	}
	return o.Now
}

// Probe GETs url and checks the x402 v2 payment-required response.
func Probe(rawURL string, opt ProbeOptions) Report {
	rep := Report{Command: "probe", Target: rawURL}
	if err := AllowTarget(rawURL, opt.Live); err != nil {
		rep.fail("target", err.Error())
		rep.Finish()
		return rep
	}
	resp, body, err := get(opt.client(), rawURL, nil)
	if err != nil {
		rep.fail("http", err.Error())
		rep.Finish()
		return rep
	}
	rep.check("http status", resp.StatusCode == http.StatusPaymentRequired,
		"402 Payment Required",
		fmt.Sprintf("got HTTP %d, want 402", resp.StatusCode))

	hdr := resp.Header.Get(paywall.HeaderPaymentRequired)
	rep.check("PAYMENT-REQUIRED header", hdr != "",
		"present",
		"missing: x402 v2 sellers put PaymentRequired in PAYMENT-REQUIRED")
	if hdr == "" {
		// A JSON body alone is not enough for v2, but report what arrived.
		if len(body) > 0 && body[0] == '{' {
			rep.fail("PAYMENT-REQUIRED decoding", "no header to decode")
		}
		rep.Finish()
		return rep
	}
	if len(hdr) > maxHeader {
		rep.fail("PAYMENT-REQUIRED decoding", "header is too large")
		rep.Finish()
		return rep
	}

	var pr x402.PaymentRequired
	if err := paywall.DecodeHeader(hdr, &pr); err != nil {
		rep.fail("PAYMENT-REQUIRED decoding", err.Error())
		rep.Finish()
		return rep
	}
	rep.pass("PAYMENT-REQUIRED decoding", "base64 JSON PaymentRequired")
	checkPaymentRequired(&rep, pr, opt)
	rep.Finish()
	return rep
}

func checkPaymentRequired(rep *Report, pr x402.PaymentRequired, opt ProbeOptions) {
	rep.check("x402Version", pr.X402Version == x402.Version,
		"2",
		fmt.Sprintf("x402Version is %d, want 2", pr.X402Version))
	rep.check("accepts", len(pr.Accepts) > 0, fmt.Sprintf("%d offer(s)", len(pr.Accepts)), "accepts is empty")

	wantNet := opt.network()
	var exact *x402.PaymentRequirements
	for i := range pr.Accepts {
		a := pr.Accepts[i]
		if a.Scheme == x402.SchemeExact && a.Network == wantNet {
			exact = &pr.Accepts[i]
			break
		}
	}
	if exact == nil {
		rep.fail("exact scheme", fmt.Sprintf("no exact offer on %s", wantNet))
	} else {
		rep.pass("exact scheme", "exact on "+wantNet)
		checkExactRequirement(rep, *exact, wantNet)
		checkFeeSponsorship(rep, *exact)
	}

	if pr.Resource != nil && pr.Resource.URL != "" {
		rep.pass("resource.url", pr.Resource.URL)
	} else {
		rep.fail("resource.url", "resource.url is missing")
	}

	checkOfferExtension(rep, pr, opt.now())
}

func checkExactRequirement(rep *Report, req x402.PaymentRequirements, wantNet string) {
	rep.check("network", req.Network == wantNet && strings.Contains(req.Network, ":"),
		req.Network,
		fmt.Sprintf("network %q, want CAIP-2 %s", req.Network, wantNet))

	amount, err := strconv.ParseUint(req.Amount, 10, 64)
	rep.check("amount", err == nil && amount > 0, req.Amount, fmt.Sprintf("amount %q is not a positive integer", req.Amount))
	rep.check("asset", req.Asset != "", req.Asset, "asset is empty")

	_, addrErr := sdk.AccAddressFromBech32(req.PayTo)
	if strings.HasPrefix(req.Network, "cosmos:") {
		rep.check("payTo", addrErr == nil, req.PayTo, fmt.Sprintf("payTo %q is not a bech32 account", req.PayTo))
	} else {
		rep.check("payTo", req.PayTo != "", req.PayTo, "payTo is empty")
	}
	rep.check("maxTimeoutSeconds", req.MaxTimeoutSeconds > 0,
		strconv.Itoa(req.MaxTimeoutSeconds),
		"maxTimeoutSeconds must be positive")
}

func checkFeeSponsorship(rep *Report, req x402.PaymentRequirements) {
	granter := x402.FeeGranterOf(req)
	if granter == "" {
		rep.skip("extra.feeGranter", "not advertised (payer pays the fee)")
		return
	}
	_, err := sdk.AccAddressFromBech32(granter)
	rep.check("extra.feeGranter", err == nil, granter, fmt.Sprintf("feeGranter %q is not a bech32 account", granter))

	maxFee, feeOK := extraPositive(req.Extra, x402.MaxFeeKey)
	rep.check("extra.maxFee", feeOK, maxFee, "feeGranter is set but extra.maxFee is missing or not a positive integer")
	maxGas, gasOK := extraPositive(req.Extra, x402.MaxGasKey)
	rep.check("extra.maxGas", gasOK, maxGas, "feeGranter is set but extra.maxGas is missing or not a positive integer")
}

func extraPositive(extra map[string]any, key string) (string, bool) {
	if extra == nil {
		return "", false
	}
	switch v := extra[key].(type) {
	case string:
		n, err := strconv.ParseUint(v, 10, 64)
		return v, err == nil && n > 0
	case float64:
		if v > 0 && v == float64(uint64(v)) {
			return strconv.FormatUint(uint64(v), 10), true
		}
	case json.Number:
		n, err := strconv.ParseUint(string(v), 10, 64)
		return string(v), err == nil && n > 0
	}
	return fmt.Sprint(extra[key]), false
}

func checkOfferExtension(rep *Report, pr x402.PaymentRequired, now time.Time) {
	if pr.Extensions == nil {
		rep.skip("offer extension", "not present")
		return
	}
	raw, ok := pr.Extensions[paywall.OfferReceiptExtension]
	if !ok {
		rep.skip("offer extension", "not present")
		return
	}
	bz, err := json.Marshal(raw)
	if err != nil {
		rep.fail("offer extension", err.Error())
		return
	}
	var wrap paywall.OfferReceiptExtensionObject
	if err := json.Unmarshal(bz, &wrap); err != nil {
		var info paywall.OfferReceiptInfo
		if err2 := json.Unmarshal(bz, &info); err2 != nil {
			rep.fail("offer extension", err.Error())
			return
		}
		wrap.Info = info
	}
	if len(wrap.Info.Offers) == 0 {
		rep.fail("offer extension", "offer-receipt is present but info.offers is empty")
		return
	}
	rep.pass("offer extension", fmt.Sprintf("%d signed offer(s)", len(wrap.Info.Offers)))
	for i, art := range wrap.Info.Offers {
		name := fmt.Sprintf("offer[%d]", i)
		if art.Format != "" && art.Format != "jws" {
			rep.fail(name, fmt.Sprintf("format %q is not jws", art.Format))
			continue
		}
		_, offer, err := paywall.VerifyOffer(art.Signature, nil)
		if err != nil {
			rep.fail(name, err.Error())
			continue
		}
		idx := i
		if art.AcceptIndex != nil {
			idx = *art.AcceptIndex
		}
		if idx < 0 || idx >= len(pr.Accepts) {
			rep.fail(name, fmt.Sprintf("acceptIndex %d is out of range", idx))
			continue
		}
		acc := pr.Accepts[idx]
		if offer.Scheme != acc.Scheme || offer.Network != paywall.CAIP2Network(acc.Network) ||
			offer.Asset != acc.Asset || offer.PayTo != acc.PayTo || offer.Amount != acc.Amount {
			rep.fail(name, "signed offer fields do not match accepts[acceptIndex]")
			continue
		}
		if offer.ValidUntil != 0 && now.Unix() > offer.ValidUntil {
			rep.fail(name, fmt.Sprintf("offer expired at %d", offer.ValidUntil))
			continue
		}
		rep.pass(name, "signature, fields, and expiry")
	}
}
