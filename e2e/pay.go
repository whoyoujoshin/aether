package e2e

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

// PaidGET is the result of an x402 v2 exact purchase.
type PaidGET struct {
	Status  int
	Body    []byte
	Header  http.Header
	Payment string
	Sig     string
	Req     x402.PaymentRequirements
	Payload x402.PaymentPayload
}

func (s *Stack) unpaidGET(url string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	s.setGatewayHost(req)
	return httpClient.Do(req)
}

func (s *Stack) setGatewayHost(req *http.Request) {
	if strings.HasPrefix(req.URL.String(), s.GatewayURL()) {
		if strings.HasPrefix(req.URL.Path, "/api/v1/") {
			req.Host = consoleHost
		} else {
			req.Host = gatewayHost
		}
	}
}

func decodeRequired(resp *http.Response) (x402.PaymentRequired, error) {
	var pr x402.PaymentRequired
	h := resp.Header.Get(paywall.HeaderPaymentRequired)
	if h == "" {
		return pr, fmt.Errorf("402 without PAYMENT-REQUIRED")
	}
	if err := paywall.DecodeHeader(h, &pr); err != nil {
		return pr, err
	}
	return pr, nil
}

func pickExact(pr x402.PaymentRequired) (x402.PaymentRequirements, error) {
	want := x402.Network(chainID)
	for _, a := range pr.Accepts {
		if a.Scheme == x402.SchemeExact && a.Network == want {
			return a, nil
		}
	}
	return x402.PaymentRequirements{}, fmt.Errorf("no exact offer for %s", want)
}

func (s *Stack) signExact(buyer Account, req x402.PaymentRequirements) (x402.PaymentPayload, string, error) {
	latest, err := s.Client.GetLatestHeight()
	if err != nil {
		return x402.PaymentPayload{}, "", err
	}
	amount, ok := math.NewIntFromString(req.Amount)
	if !ok {
		return x402.PaymentPayload{}, "", fmt.Errorf("bad amount %s", req.Amount)
	}
	timeout := x402.ExactTimeoutHeight(latest, req.MaxTimeoutSeconds)
	params, err := s.txParams(buyer, sendGas, "", timeout)
	if err != nil {
		return x402.PaymentPayload{}, "", err
	}
	signed, err := s.Wallet.BuildAndSignSendTx(buyer.Name, buyer.Address, req.PayTo, sdk.NewCoins(sdk.NewCoin(req.Asset, amount)), params)
	if err != nil {
		return x402.PaymentPayload{}, "", err
	}
	pl, _ := json.Marshal(x402.ExactPayload{Transaction: base64.StdEncoding.EncodeToString(signed.Bytes)})
	pay := x402.PaymentPayload{
		X402Version: x402.Version,
		Accepted:    req,
		Payload:     pl,
	}
	sig, err := paywall.EncodeHeader(pay)
	if err != nil {
		return pay, "", err
	}
	return pay, sig, nil
}

// PayExact performs 402 -> signed exact payment -> paid response.
func (s *Stack) PayExact(url string, buyer Account) (*PaidGET, error) {
	resp, err := s.unpaidGET(url)
	if err != nil {
		return nil, err
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusPaymentRequired {
		return nil, fmt.Errorf("GET %s: want 402, got %d %s", url, resp.StatusCode, body)
	}
	pr, err := decodeRequired(resp)
	if err != nil {
		return nil, err
	}
	req, err := pickExact(pr)
	if err != nil {
		return nil, err
	}
	payload, sig, err := s.signExact(buyer, req)
	if err != nil {
		return nil, err
	}
	paid, err := s.ReplayExact(url, sig)
	if err != nil {
		return nil, err
	}
	paid.Sig = sig
	paid.Req = req
	paid.Payload = payload
	return paid, nil
}

// ReplayExact repeats a request with an existing PAYMENT-SIGNATURE.
func (s *Stack) ReplayExact(url, sig string) (*PaidGET, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(paywall.HeaderPaymentSignature, sig)
	s.setGatewayHost(req)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	out := &PaidGET{Status: resp.StatusCode, Body: body, Header: resp.Header.Clone(), Sig: sig}
	if h := resp.Header.Get(paywall.HeaderPaymentResponseV2); h != "" {
		var st x402.SettleResponse
		if err := paywall.DecodeHeader(h, &st); err == nil {
			out.Payment = st.Transaction
		}
	}
	return out, nil
}

// PaymentRequiredError reads the 402 error code.
func PaymentRequiredError(h http.Header) string {
	var pr x402.PaymentRequired
	if err := paywall.DecodeHeader(h.Get(paywall.HeaderPaymentRequired), &pr); err != nil {
		var v1 paywall.PaymentRequired
		if err := paywall.DecodeHeader(h.Get(paywall.HeaderPaymentRequired), &v1); err == nil {
			return v1.Error
		}
		// paywall body also carries error; header is the v2 one
		return ""
	}
	return pr.Error
}

// ReceiptHeader returns the X-PAYMENT-RECEIPT value.
func ReceiptHeader(h http.Header) string {
	return h.Get(paywall.HeaderReceipt)
}
