package conformance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// SuiteOptions control an end-to-end conformance run.
type SuiteOptions struct {
	SelfTest       bool
	URL            string // seller
	Facilitator    string
	Discovery      string
	Network        string
	Live           bool
	Broadcast      bool
	GRPC           string
	ChainID        string
	KeyringDir     string
	KeyringBackend string
	From           string
	Timeout        time.Duration
	Client         *http.Client
}

func (o SuiteOptions) network() string {
	if o.Network != "" {
		return o.Network
	}
	if o.ChainID != "" {
		return x402.Network(o.ChainID)
	}
	return x402.Network("aether-1")
}

func (o SuiteOptions) client() *http.Client {
	if o.Client != nil {
		return o.Client
	}
	return Client(o.Timeout)
}

// Suite runs the conformance suite. The default is --self-test: an
// in-process mock, with no network payment. A remote seller is probed
// read-only unless Broadcast is set.
func Suite(opt SuiteOptions) Report {
	if opt.SelfTest || (opt.URL == "" && opt.Facilitator == "" && opt.Discovery == "") {
		return suiteSelfTest(opt)
	}
	return suiteTarget(opt)
}

func suiteSelfTest(opt SuiteOptions) Report {
	rep := Report{Command: "suite", Target: "self-test"}
	dir, err := os.MkdirTemp("", "x402check-mock-*")
	if err != nil {
		rep.fail("self-test", err.Error())
		rep.Finish()
		return rep
	}
	defer os.RemoveAll(dir)
	mock, err := StartMock(dir)
	if err != nil {
		rep.fail("self-test", err.Error())
		rep.Finish()
		return rep
	}
	defer mock.Close()
	rep.pass("self-test", "in-process seller, facilitator, and discovery; no live payment")

	opt.URL = mock.SellerURL
	opt.Facilitator = mock.FacilitatorURL
	opt.Discovery = mock.DiscoveryURL
	opt.Network = x402.Network(mock.ChainID)
	opt.ChainID = mock.ChainID
	opt.Live = true // loopback anyway
	opt.Broadcast = true
	opt.Client = Client(10 * time.Second)

	mergeReport(&rep, Probe(mock.SellerURL, ProbeOptions{Network: opt.Network, Live: true, Client: opt.Client}))
	mergeReport(&rep, Discovery(mock.DiscoveryURL, DiscoveryOptions{Network: opt.Network, Live: true, Client: opt.Client}))
	runSellerPayments(&rep, opt, mock.Signer())
	runFacilitator(&rep, opt, mock.Signer())
	rep.Finish()
	return rep
}

func suiteTarget(opt SuiteOptions) Report {
	target := opt.URL
	if target == "" {
		target = opt.Facilitator
	}
	if target == "" {
		target = opt.Discovery
	}
	rep := Report{Command: "suite", Target: target}

	if opt.URL != "" {
		if err := AllowTarget(opt.URL, opt.Live); err != nil {
			rep.fail("seller target", err.Error())
		} else {
			mergeReport(&rep, Probe(opt.URL, ProbeOptions{Network: opt.network(), Live: opt.Live, Client: opt.client()}))
		}
	}
	if opt.Discovery != "" {
		if err := AllowTarget(opt.Discovery, opt.Live); err != nil {
			rep.fail("discovery target", err.Error())
		} else {
			mergeReport(&rep, Discovery(opt.Discovery, DiscoveryOptions{Network: opt.network(), Live: opt.Live, Client: opt.client()}))
		}
	}
	if opt.Facilitator != "" {
		if err := AllowTarget(opt.Facilitator, opt.Live); err != nil {
			rep.fail("facilitator target", err.Error())
		} else {
			checkSupported(&rep, opt)
		}
	}

	if !opt.Broadcast {
		rep.skip("settlement", "read-only: pass --broadcast with --grpc, --keyring-dir and --from to pay")
		rep.Finish()
		return rep
	}
	if opt.URL != "" && !IsLoopback(opt.URL) && !opt.Live {
		rep.fail("broadcast", "refusing to pay a remote seller without --live")
		rep.Finish()
		return rep
	}
	signer, closer, err := liveSigner(opt)
	if err != nil {
		rep.fail("payer", err.Error())
		rep.Finish()
		return rep
	}
	if closer != nil {
		defer closer()
	}
	if opt.URL != "" {
		runSellerPayments(&rep, opt, signer)
	}
	if opt.Facilitator != "" {
		runFacilitator(&rep, opt, signer)
	}
	rep.Finish()
	return rep
}

func mergeReport(dst *Report, src Report) {
	for _, c := range src.Checks {
		dst.Checks = append(dst.Checks, c)
	}
}

func liveSigner(opt SuiteOptions) (Signer, func(), error) {
	if opt.GRPC == "" || opt.KeyringDir == "" || opt.From == "" {
		return nil, nil, fmt.Errorf("--broadcast needs --grpc, --keyring-dir and --from")
	}
	chainID := opt.ChainID
	if chainID == "" {
		chainID = chainIDFromNetwork(opt.network())
	}
	backend := opt.KeyringBackend
	if backend == "" {
		backend = "file"
	}
	reg := codectypes.NewInterfaceRegistry()
	mldsa.RegisterInterfaces(reg)
	w, err := wallet.NewWallet("x402check", backend, opt.KeyringDir, codec.NewProtoCodec(reg))
	if err != nil {
		return nil, nil, err
	}
	client, err := wallet.NewClient(opt.GRPC)
	if err != nil {
		return nil, nil, err
	}
	acc, err := w.GetAccount(opt.From)
	if err != nil {
		client.Close()
		return nil, nil, err
	}
	addr := acc.Address
	signer := WalletSigner{
		Wallet: w, KeyName: opt.From, ChainID: chainID,
		AccountFn: func() (Account, error) {
			n, seq, err := client.GetAccountInfo(addr)
			if err != nil {
				return Account{}, err
			}
			h, err := client.GetLatestHeight()
			if err != nil {
				return Account{}, err
			}
			return Account{Address: addr, AccountNumber: n, Sequence: seq, Height: h}, nil
		},
	}
	return signer, func() { client.Close() }, nil
}

func checkSupported(rep *Report, opt SuiteOptions) {
	url := strings.TrimRight(opt.Facilitator, "/") + "/supported"
	resp, body, err := get(opt.client(), url, nil)
	if err != nil {
		rep.fail("facilitator /supported", err.Error())
		return
	}
	if resp.StatusCode != http.StatusOK {
		rep.fail("facilitator /supported", fmt.Sprintf("HTTP %d", resp.StatusCode))
		return
	}
	var sup x402.SupportedResponse
	if err := json.Unmarshal(body, &sup); err != nil {
		rep.fail("facilitator /supported", err.Error())
		return
	}
	want := opt.network()
	found := false
	for _, k := range sup.Kinds {
		if k.Scheme == x402.SchemeExact && k.Network == want && k.X402Version == x402.Version {
			found = true
			if g, _ := k.Extra[x402.FeeGranterKey].(string); g != "" {
				rep.pass("facilitator extra.feeGranter", g)
			}
			break
		}
	}
	rep.check("facilitator /supported", found, "exact on "+want, "no exact kind for "+want)
}

func runSellerPayments(rep *Report, opt SuiteOptions, signer Signer) {
	resp, _, err := get(opt.client(), opt.URL, nil)
	if err != nil {
		rep.fail("seller 402", err.Error())
		return
	}
	var pr x402.PaymentRequired
	if err := paywall.DecodeHeader(resp.Header.Get(paywall.HeaderPaymentRequired), &pr); err != nil {
		rep.fail("seller 402", err.Error())
		return
	}
	req, ok := pickExact(pr, opt.network())
	if !ok {
		rep.fail("seller exact offer", "no exact offer on "+opt.network())
		return
	}
	resource := opt.URL
	if pr.Resource != nil && pr.Resource.URL != "" {
		resource = pr.Resource.URL
	}

	tx, err := signExact(signer, req, req.PayTo, req.Amount, 20, 200000, "", 0)
	if err != nil {
		rep.fail("happy-path sign", err.Error())
		return
	}
	header, err := PaymentHeader(req, resource, tx)
	if err != nil {
		rep.fail("happy-path header", err.Error())
		return
	}
	paid, body, err := get(opt.client(), opt.URL, http.Header{paywall.HeaderPaymentSignature: {header}})
	if err != nil {
		rep.fail("happy-path exact", err.Error())
		return
	}
	rep.check("happy-path exact", paid.StatusCode == http.StatusOK,
		fmt.Sprintf("HTTP 200, %d byte body", len(body)),
		fmt.Sprintf("HTTP %d", paid.StatusCode))

	if paid.StatusCode == http.StatusOK {
		checkPaidReceipts(rep, paid, body)
	}

	replay, _, err := get(opt.client(), opt.URL, http.Header{paywall.HeaderPaymentSignature: {header}})
	if err != nil {
		rep.fail("replay rejected", err.Error())
	} else {
		rep.check("replay rejected", replay.StatusCode == http.StatusPaymentRequired,
			"second presentment refused",
			fmt.Sprintf("replay got HTTP %d, want 402", replay.StatusCode))
	}

	other := sdk.AccAddress([]byte("x402check_wrong_payee")).String()
	rejectPayment(rep, opt, signer, req, resource, "wrong-payee rejected", other, req.Amount, 20, 200000, "", false)
	under := req.Amount
	if n, err := strconv.ParseInt(req.Amount, 10, 64); err == nil && n > 1 {
		under = strconv.FormatInt(n-1, 10)
	} else {
		under = "0"
	}
	rejectPayment(rep, opt, signer, req, resource, "underpayment rejected", req.PayTo, under, 20, 200000, "", false)
	rejectPayment(rep, opt, signer, req, resource, "bad-signature rejected", req.PayTo, req.Amount, 20, 200000, "", true)

	granter := x402.FeeGranterOf(req)
	if granter == "" {
		rep.skip("sponsored-fee cap", "seller does not advertise extra.feeGranter")
		return
	}
	maxFee := int64(x402.DefaultSponsorMaxFeeUaeth)
	if v, ok := extraPositive(req.Extra, x402.MaxFeeKey); ok {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			maxFee = n
		}
	}
	rejectPayment(rep, opt, signer, req, resource, "sponsored-fee cap", req.PayTo, req.Amount, maxFee+1, 200000, granter, false)
}

func rejectPayment(rep *Report, opt SuiteOptions, signer Signer, req x402.PaymentRequirements, resource, name, to, amount string, fee int64, gas uint64, granter string, tamper bool) {
	tx, err := signExact(signer, req, to, amount, fee, gas, granter, 0)
	if err != nil {
		rep.fail(name, err.Error())
		return
	}
	if tamper {
		tx, err = TamperSignature(tx)
		if err != nil {
			rep.fail(name, err.Error())
			return
		}
	}
	header, err := PaymentHeader(req, resource, tx)
	if err != nil {
		rep.fail(name, err.Error())
		return
	}
	resp, _, err := get(opt.client(), opt.URL, http.Header{paywall.HeaderPaymentSignature: {header}})
	if err != nil {
		rep.fail(name, err.Error())
		return
	}
	rep.check(name, resp.StatusCode == http.StatusPaymentRequired,
		"402 fail-closed",
		fmt.Sprintf("got HTTP %d, want 402", resp.StatusCode))
}

func checkPaidReceipts(rep *Report, paid *http.Response, body []byte) {
	if h := paid.Header.Get(paywall.HeaderReceipt); h != "" {
		r := Receipt(h, nil, ReceiptOptions{})
		if r.OK {
			rep.pass("Aether ML-DSA-44 receipt", "X-PAYMENT-RECEIPT verified")
		} else {
			rep.fail("Aether ML-DSA-44 receipt", firstFail(r))
		}
	} else {
		rep.skip("Aether ML-DSA-44 receipt", "seller sent no X-PAYMENT-RECEIPT")
	}

	settleHdr := paid.Header.Get(paywall.HeaderPaymentResponseV2)
	if settleHdr == "" {
		rep.skip("x402 ML-DSA-65 receipt", "no PAYMENT-RESPONSE header")
		return
	}
	var settle x402.SettleResponse
	if err := paywall.DecodeHeader(settleHdr, &settle); err != nil {
		rep.fail("PAYMENT-RESPONSE", err.Error())
		return
	}
	rep.check("PAYMENT-RESPONSE", settle.Success, settle.Transaction, "settlement success is false")
	if settle.Extensions == nil {
		rep.skip("x402 ML-DSA-65 receipt", "settlement has no offer-receipt extension")
		return
	}
	raw, err := json.Marshal(map[string]any{"extensions": settle.Extensions})
	if err != nil {
		rep.fail("x402 ML-DSA-65 receipt", err.Error())
		return
	}
	r := Receipt(string(raw), raw, ReceiptOptions{})
	if r.OK {
		rep.pass("x402 ML-DSA-65 receipt", "offer-receipt verified")
	} else {
		rep.fail("x402 ML-DSA-65 receipt", firstFail(r))
	}
	_ = body
}

func runFacilitator(rep *Report, opt SuiteOptions, signer Signer) {
	checkSupported(rep, opt)
	base := strings.TrimRight(opt.Facilitator, "/")

	// Build a requirement the facilitator will accept: probe seller if we
	// have one, otherwise /supported + a synthetic offer is not enough
	// (payTo and amount must match a real payment). Prefer the seller.
	var req x402.PaymentRequirements
	if opt.URL != "" {
		resp, _, err := get(opt.client(), opt.URL, nil)
		if err != nil {
			rep.fail("facilitator seller 402", err.Error())
			return
		}
		var pr x402.PaymentRequired
		if err := paywall.DecodeHeader(resp.Header.Get(paywall.HeaderPaymentRequired), &pr); err != nil {
			rep.fail("facilitator seller 402", err.Error())
			return
		}
		var ok bool
		req, ok = pickExact(pr, opt.network())
		if !ok {
			rep.fail("facilitator exact offer", "seller has no exact offer")
			return
		}
	} else {
		rep.skip("facilitator payments", "pass --url so the suite knows payTo and amount")
		return
	}

	tx, err := signExact(signer, req, req.PayTo, req.Amount, 20, 200000, "", 0)
	if err != nil {
		rep.fail("facilitator sign", err.Error())
		return
	}
	payload := paymentPayload(req, tx)
	verifyBody, _ := json.Marshal(x402.VerifyRequest{X402Version: x402.Version, PaymentPayload: payload, PaymentRequirements: req})
	_, vbody, err := postJSON(opt.client(), base+"/verify", verifyBody)
	if err != nil {
		rep.fail("facilitator /verify", err.Error())
		return
	}
	var vr x402.VerifyResponse
	_ = json.Unmarshal(vbody, &vr)
	rep.check("facilitator /verify", vr.IsValid, vr.Payer, vr.InvalidReason)

	settleReq := x402.WithSettlementID(req, "x402check-happy")
	settleBody, _ := json.Marshal(x402.VerifyRequest{X402Version: x402.Version, PaymentPayload: payload, PaymentRequirements: settleReq})
	_, sbody, err := postJSON(opt.client(), base+"/settle", settleBody)
	if err != nil {
		rep.fail("facilitator /settle", err.Error())
		return
	}
	var sr x402.SettleResponse
	_ = json.Unmarshal(sbody, &sr)
	rep.check("facilitator /settle", sr.Success, sr.Transaction, sr.ErrorReason)

	// Same payment, different settlement id: fail closed.
	other := x402.WithSettlementID(req, "x402check-replay")
	replayBody, _ := json.Marshal(x402.VerifyRequest{X402Version: x402.Version, PaymentPayload: payload, PaymentRequirements: other})
	_, rbody, err := postJSON(opt.client(), base+"/settle", replayBody)
	if err != nil {
		rep.fail("facilitator double-spend", err.Error())
	} else {
		var rr x402.SettleResponse
		_ = json.Unmarshal(rbody, &rr)
		ok := !rr.Success && rr.Transaction == "" && (rr.ErrorReason == x402.ReasonSettlementClaimed || rr.ErrorReason == x402.ReasonSequence)
		rep.check("facilitator double-spend", ok, rr.ErrorReason, fmt.Sprintf("success=%v reason=%s tx=%s", rr.Success, rr.ErrorReason, rr.Transaction))
	}

	// Retry of the same settlement id must reconcile, not pay twice.
	_, again, err := postJSON(opt.client(), base+"/settle", settleBody)
	if err != nil {
		rep.fail("facilitator settle retry", err.Error())
	} else {
		var ar x402.SettleResponse
		_ = json.Unmarshal(again, &ar)
		rep.check("facilitator settle retry", ar.Success && ar.Transaction == sr.Transaction, ar.Transaction, ar.ErrorReason)
	}

	badCases := []struct {
		name, to, amount string
		tamper           bool
		fee              int64
		granter          string
	}{
		{"facilitator wrong-payee", sdk.AccAddress([]byte("x402check_wrong_payee")).String(), req.Amount, false, 20, ""},
		{"facilitator underpayment", req.PayTo, underAmount(req.Amount), false, 20, ""},
		{"facilitator bad-signature", req.PayTo, req.Amount, true, 20, ""},
	}
	if g := x402.FeeGranterOf(req); g != "" {
		maxFee := int64(x402.DefaultSponsorMaxFeeUaeth)
		if v, ok := extraPositive(req.Extra, x402.MaxFeeKey); ok {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				maxFee = n
			}
		}
		badCases = append(badCases, struct {
			name, to, amount string
			tamper           bool
			fee              int64
			granter          string
		}{"facilitator sponsored-fee cap", req.PayTo, req.Amount, false, maxFee + 1, g})
	} else {
		rep.skip("facilitator sponsored-fee cap", "offer has no extra.feeGranter")
	}
	for _, c := range badCases {
		tx, err := signExact(signer, req, c.to, c.amount, c.fee, 200000, c.granter, 0)
		if err != nil {
			rep.fail(c.name, err.Error())
			continue
		}
		if c.tamper {
			tx, err = TamperSignature(tx)
			if err != nil {
				rep.fail(c.name, err.Error())
				continue
			}
		}
		body, _ := json.Marshal(x402.VerifyRequest{X402Version: x402.Version, PaymentPayload: paymentPayload(req, tx), PaymentRequirements: req})
		_, out, err := postJSON(opt.client(), base+"/verify", body)
		if err != nil {
			rep.fail(c.name, err.Error())
			continue
		}
		var got x402.VerifyResponse
		_ = json.Unmarshal(out, &got)
		rep.check(c.name, !got.IsValid, got.InvalidReason, "verify accepted a payment it must refuse")
	}
}

func pickExact(pr x402.PaymentRequired, network string) (x402.PaymentRequirements, bool) {
	for _, a := range pr.Accepts {
		if a.Scheme == x402.SchemeExact && a.Network == network {
			return a, true
		}
	}
	return x402.PaymentRequirements{}, false
}

func signExact(signer Signer, req x402.PaymentRequirements, to, amount string, fee int64, gas uint64, granter string, timeout uint64) ([]byte, error) {
	acc, err := signer.Account()
	if err != nil {
		return nil, err
	}
	if timeout == 0 {
		timeout = x402.ExactTimeoutHeight(acc.Height, req.MaxTimeoutSeconds)
	}
	n, ok := math.NewIntFromString(amount)
	if !ok {
		return nil, fmt.Errorf("amount %q", amount)
	}
	return signer.SignSend(to, req.Asset, n, fee, gas, granter, timeout)
}

func paymentPayload(req x402.PaymentRequirements, tx []byte) x402.PaymentPayload {
	pl, _ := json.Marshal(x402.ExactPayload{Transaction: encodeTx(tx)})
	return x402.PaymentPayload{X402Version: x402.Version, Accepted: req, Payload: pl}
}

func encodeTx(tx []byte) string {
	return encodeStd(tx)
}

func underAmount(amount string) string {
	n, err := strconv.ParseInt(amount, 10, 64)
	if err != nil || n <= 1 {
		return "0"
	}
	return strconv.FormatInt(n-1, 10)
}

func firstFail(r Report) string {
	for _, c := range r.Checks {
		if c.Status == Fail {
			return c.Name + ": " + c.Detail
		}
	}
	return "receipt verification failed"
}
