package e2e

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/x402"
)

// Scenario names accepted by the CLI and E2E_SCENARIO.
var Scenarios = []string{"1", "2", "3", "4", "5"}

// RunScenario runs one named scenario against a live stack.
// Scenario 5 starts and stops its own stack.
func RunScenario(s *Stack, name string) error {
	switch name {
	case "1":
		return scenarioExactReceipts(s)
	case "2":
		return scenarioCrashRecovery(s)
	case "3":
		return scenarioGateway(s)
	case "4":
		return scenarioCheckedJobs(s)
	case "5":
		return scenarioTeardown()
	default:
		return fmt.Errorf("unknown scenario %q", name)
	}
}

func scenarioExactReceipts(s *Stack) error {
	paid, err := s.PayExact(s.PaywallURL()+"/", s.Accounts["buyer"])
	if err != nil {
		return fmt.Errorf("direct paywall: %w", err)
	}
	if paid.Status != 200 {
		return fmt.Errorf("direct paywall: paid status %d %s", paid.Status, paid.Body)
	}
	if err := verifyReceipt(s, paid); err != nil {
		return fmt.Errorf("direct paywall receipt: %w", err)
	}

	// Facilitator path: verify + settle a fresh exact payment to the seller.
	req := x402.PaymentRequirements{
		Scheme: x402.SchemeExact, Network: x402.Network(chainID),
		Amount: "1000", Asset: "uaeth", PayTo: s.Accounts["seller"].Address,
		MaxTimeoutSeconds: 60,
	}
	payload, _, err := s.signExact(s.Accounts["buyer"], req)
	if err != nil {
		return err
	}
	var supported x402.SupportedResponse
	if err := getJSON(s.FacilitatorURL()+"/supported", &supported); err != nil {
		return fmt.Errorf("facilitator /supported: %w", err)
	}
	if len(supported.Kinds) == 0 || supported.Kinds[0].Scheme != x402.SchemeExact {
		return fmt.Errorf("facilitator /supported: %+v", supported)
	}
	code, raw, err := postJSON(s.FacilitatorURL()+"/verify", "", x402.VerifyRequest{
		X402Version: x402.Version, PaymentPayload: payload, PaymentRequirements: req,
	}, nil)
	if err != nil {
		return err
	}
	var vr x402.VerifyResponse
	if err := json.Unmarshal(raw, &vr); err != nil {
		return fmt.Errorf("verify decode: %w %s", err, raw)
	}
	if code != 200 || !vr.IsValid {
		return fmt.Errorf("facilitator verify: %d %+v", code, vr)
	}
	settleReq := x402.WithSettlementID(req, "e2e-facilitator-settle-1")
	code, raw, err = postJSON(s.FacilitatorURL()+"/settle", "", x402.VerifyRequest{
		X402Version: x402.Version, PaymentPayload: payload, PaymentRequirements: settleReq,
	}, nil)
	if err != nil {
		return err
	}
	var sr x402.SettleResponse
	if err := json.Unmarshal(raw, &sr); err != nil {
		return fmt.Errorf("settle decode: %w %s", err, raw)
	}
	if code != 200 || !sr.Success || sr.Transaction == "" {
		return fmt.Errorf("facilitator settle: %d %+v", code, sr)
	}
	if err := s.waitTx(sr.Transaction); err != nil {
		return err
	}
	return nil
}

func verifyReceipt(s *Stack, paid *PaidGET) error {
	h := ReceiptHeader(paid.Header)
	if h == "" {
		return fmt.Errorf("paid response has no %s", paywall.HeaderReceipt)
	}
	path := filepath.Join(s.Work, "receipt.b64")
	if err := os.WriteFile(path, []byte(h), 0o600); err != nil {
		return err
	}
	cmd := exec.Command(s.Bin["receiptcheck"], "--json", path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("receiptcheck: %w\n%s", err, out)
	}
	var rep paywall.ReceiptReport
	if err := json.Unmarshal(out, &rep); err != nil {
		return fmt.Errorf("receiptcheck JSON: %w\n%s", err, out)
	}
	if !rep.Valid {
		return fmt.Errorf("receipt invalid: %s", rep.Problem)
	}
	if paid.Payment != "" && !strings.EqualFold(rep.Payment, paid.Payment) {
		return fmt.Errorf("receipt payment %s, settlement %s", rep.Payment, paid.Payment)
	}
	return nil
}

func scenarioCrashRecovery(s *Stack) error {
	paid, err := s.PayExact(s.PaywallURL()+"/", s.Accounts["buyer"])
	if err != nil {
		return err
	}
	if paid.Status != 200 {
		return fmt.Errorf("pre-crash pay: %d %s", paid.Status, paid.Body)
	}
	sig := paid.Sig

	facReq := x402.PaymentRequirements{
		Scheme: x402.SchemeExact, Network: x402.Network(chainID),
		Amount: "1000", Asset: "uaeth", PayTo: s.Accounts["seller"].Address,
		MaxTimeoutSeconds: 60,
	}
	facPayload, _, err := s.signExact(s.Accounts["buyer"], facReq)
	if err != nil {
		return err
	}
	facSettle := x402.WithSettlementID(facReq, "e2e-crash-settle-1")
	code, raw, err := postJSON(s.FacilitatorURL()+"/settle", "", x402.VerifyRequest{
		X402Version: x402.Version, PaymentPayload: facPayload, PaymentRequirements: facSettle,
	}, nil)
	if err != nil {
		return err
	}
	var sr x402.SettleResponse
	if err := json.Unmarshal(raw, &sr); err != nil || code != 200 || !sr.Success {
		return fmt.Errorf("pre-crash facilitator settle: %d %s", code, raw)
	}

	if err := s.RestartFacilitator(); err != nil {
		return fmt.Errorf("restart facilitator: %w", err)
	}
	if err := s.RestartPaywall(); err != nil {
		return fmt.Errorf("restart paywall: %w", err)
	}

	code, raw, err = postJSON(s.FacilitatorURL()+"/settle", "", x402.VerifyRequest{
		X402Version: x402.Version, PaymentPayload: facPayload, PaymentRequirements: facSettle,
	}, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &sr); err != nil || !sr.Success {
		return fmt.Errorf("facilitator reconcile after crash: %d %s", code, raw)
	}
	other := x402.WithSettlementID(facReq, "e2e-crash-settle-other")
	code, raw, err = postJSON(s.FacilitatorURL()+"/settle", "", x402.VerifyRequest{
		X402Version: x402.Version, PaymentPayload: facPayload, PaymentRequirements: other,
	}, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &sr); err != nil {
		return err
	}
	if sr.Success || sr.ErrorReason != x402.ReasonSettlementClaimed {
		return fmt.Errorf("facilitator claim replay after crash: %+v", sr)
	}

	replay, err := s.ReplayExact(s.PaywallURL()+"/", sig)
	if err != nil {
		return err
	}
	if replay.Status != 402 {
		return fmt.Errorf("replay after crash: want 402, got %d %s", replay.Status, replay.Body)
	}
	errCode := PaymentRequiredError(replay.Header)
	if errCode == "" {
		var body map[string]any
		_ = json.Unmarshal(replay.Body, &body)
		if e, ok := body["error"].(string); ok {
			errCode = e
		}
	}
	switch errCode {
	case paywall.ErrAlreadyRedeemed, x402.ReasonSettlementClaimed, x402.ReasonAlreadySettled, x402.ReasonSequence:
		// durable claims / redeemed store held
	default:
		return fmt.Errorf("replay after crash: error %q body %s", errCode, replay.Body)
	}

	fresh, err := s.PayExact(s.PaywallURL()+"/", s.Accounts["buyer"])
	if err != nil {
		return fmt.Errorf("fresh payment after restart: %w", err)
	}
	if fresh.Status != 200 {
		return fmt.Errorf("fresh payment after restart: %d %s", fresh.Status, fresh.Body)
	}
	return verifyReceipt(s, fresh)
}

func scenarioGateway(s *Stack) error {
	seller := s.Accounts["gateway"]
	apiKey, err := gatewayOnboard(s, seller)
	if err != nil {
		return fmt.Errorf("onboard: %w", err)
	}
	code, raw, err := postJSONHost(s.GatewayURL()+"/api/v1/endpoints", consoleHost, apiKey, map[string]any{
		"slug":        "e2e-echo",
		"title":       "E2E Echo",
		"description": "local e2e upstream",
		"kind":        "http",
		"upstreamUrl": fmt.Sprintf("http://127.0.0.1:%d", s.Ports.Upstream),
		"methods":     []string{"GET", "POST"},
		"payToAeth":   seller.Address,
		"priceUaeth":  1000,
	}, nil)
	if err != nil {
		return err
	}
	if code != 201 {
		return fmt.Errorf("register endpoint: %d %s", code, raw)
	}

	var disc struct {
		Items []struct {
			Resource string `json:"resource"`
		} `json:"items"`
	}
	if err := getJSONHost(s.GatewayURL()+"/discovery/resources", gatewayHost, &disc); err != nil {
		return fmt.Errorf("discovery: %w", err)
	}
	found := false
	want := s.GatewayURL() + "/g/e2e-echo/"
	for _, it := range disc.Items {
		if strings.Contains(it.Resource, "/g/e2e-echo") {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("discovery/resources missing e2e-echo (want %s): %+v", want, disc.Items)
	}

	paid, err := s.PayExact(s.GatewayURL()+"/g/e2e-echo/", s.Accounts["buyer"])
	if err != nil {
		return fmt.Errorf("gateway paid call: %w", err)
	}
	if paid.Status != 200 {
		return fmt.Errorf("gateway paid call: %d %s", paid.Status, paid.Body)
	}

	s.SetUpstreamFail(true)
	failPay, err := s.PayExact(s.GatewayURL()+"/g/e2e-echo/", s.Accounts["buyer"])
	s.SetUpstreamFail(false)
	if err != nil {
		return fmt.Errorf("gateway 5xx call: %w", err)
	}
	if failPay.Status < 500 {
		return fmt.Errorf("gateway 5xx: want 5xx, got %d %s", failPay.Status, failPay.Body)
	}
	return nil
}

func gatewayOnboard(s *Stack, seller Account) (string, error) {
	code, raw, err := postJSONHost(s.GatewayURL()+"/api/v1/auth/challenge", consoleHost, "", map[string]string{"address": seller.Address}, nil)
	if err != nil {
		return "", err
	}
	if code != 200 {
		return "", fmt.Errorf("challenge: %d %s", code, raw)
	}
	var ch struct {
		Nonce   string `json:"nonce"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &ch); err != nil {
		return "", err
	}
	sig, pub, err := s.Wallet.SignBytes(seller.Name, []byte(ch.Message))
	if err != nil {
		return "", err
	}
	code, raw, err = postJSONHost(s.GatewayURL()+"/api/v1/auth/verify", consoleHost, "", map[string]string{
		"address":   seller.Address,
		"nonce":     ch.Nonce,
		"publicKey": hex.EncodeToString(pub),
		"signature": hex.EncodeToString(sig),
	}, nil)
	if err != nil {
		return "", err
	}
	if code != 200 {
		return "", fmt.Errorf("verify: %d %s", code, raw)
	}
	var out struct {
		APIKey string `json:"apiKey"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if out.APIKey != "" {
		return out.APIKey, nil
	}
	if out.Token != "" {
		return out.Token, nil
	}
	return "", fmt.Errorf("onboard returned no key: %s", raw)
}

func scenarioCheckedJobs(s *Stack) error {
	if _, err := s.PostBond(); err != nil {
		return fmt.Errorf("bond: %w", err)
	}

	passID, err := s.PostCheckedJob("e2e pass")
	if err != nil {
		return fmt.Errorf("post pass job: %w", err)
	}
	if err := s.OfferOnJob(passID); err != nil {
		return fmt.Errorf("offer pass: %w", err)
	}
	if _, err := s.HireJob(passID); err != nil {
		return fmt.Errorf("hire pass: %w", err)
	}
	if err := s.DeliverJob(passID, "the work is done: PASS"); err != nil {
		return fmt.Errorf("deliver pass: %w", err)
	}
	sellerBefore, err := s.BalanceUAETH(s.Accounts["seller"].Address)
	if err != nil {
		return err
	}
	ruling, _, err := s.Rule(passID)
	if err != nil {
		return fmt.Errorf("rule pass: %w", err)
	}
	if v, _ := ruling["verdict"].(string); v != "" && v != "release" {
		// some responses nest the ruling
		if rj, ok := ruling["rulingJson"].(string); ok {
			var inner map[string]any
			_ = json.Unmarshal([]byte(rj), &inner)
			if iv, _ := inner["verdict"].(string); iv != "release" {
				return fmt.Errorf("pass job verdict %q / %q: %+v", v, iv, ruling)
			}
		} else if v != "release" {
			return fmt.Errorf("pass job verdict %q: %+v", v, ruling)
		}
	}
	sellerAfter, err := s.BalanceUAETH(s.Accounts["seller"].Address)
	if err != nil {
		return err
	}
	if sellerAfter-sellerBefore < 1_000_000 {
		return fmt.Errorf("pass job: seller balance %d -> %d, want +1000000", sellerBefore, sellerAfter)
	}

	failID, err := s.PostCheckedJob("e2e fail")
	if err != nil {
		return fmt.Errorf("post fail job: %w", err)
	}
	if err := s.OfferOnJob(failID); err != nil {
		return fmt.Errorf("offer fail: %w", err)
	}
	if _, err := s.HireJob(failID); err != nil {
		return fmt.Errorf("hire fail: %w", err)
	}
	if err := s.DeliverJob(failID, "wrong answer"); err != nil {
		return fmt.Errorf("deliver fail: %w", err)
	}
	buyerBefore, err := s.BalanceUAETH(s.Accounts["buyer"].Address)
	if err != nil {
		return err
	}
	ruling, _, err = s.Rule(failID)
	if err != nil {
		return fmt.Errorf("rule fail: %w", err)
	}
	if rj, ok := ruling["rulingJson"].(string); ok {
		var inner map[string]any
		_ = json.Unmarshal([]byte(rj), &inner)
		if iv, _ := inner["verdict"].(string); iv != "" && iv != "refund" {
			return fmt.Errorf("fail job verdict %q: %s", iv, rj)
		}
	}
	buyerAfter, err := s.BalanceUAETH(s.Accounts["buyer"].Address)
	if err != nil {
		return err
	}
	// hire refunded, plus the same amount from the seller's bond
	if buyerAfter-buyerBefore < 2_000_000 {
		return fmt.Errorf("fail job: buyer balance %d -> %d, want +2000000 (refund + bond slash)", buyerBefore, buyerAfter)
	}
	return nil
}

func scenarioTeardown() error {
	s, err := Start(Options{})
	if err != nil {
		return err
	}
	pids := []int{}
	for _, p := range s.Procs.snapshot() {
		if p.Cmd != nil && p.Cmd.Process != nil {
			pids = append(pids, p.Cmd.Process.Pid)
		}
	}
	ports := s.TrackedPorts()
	work := s.Work
	s.Stop()

	time.Sleep(300 * time.Millisecond)
	var leaked []int
	for _, pid := range pids {
		if pidAlive(pid) {
			leaked = append(leaked, pid)
		}
	}
	if len(leaked) > 0 {
		return fmt.Errorf("leaked child processes: %v", leaked)
	}
	var busy []int
	for _, port := range ports {
		if port != 0 && !PortFree(port) {
			busy = append(busy, port)
		}
	}
	if len(busy) > 0 {
		return fmt.Errorf("ports still bound after teardown: %v", busy)
	}
	if _, err := os.Stat(work); err == nil {
		return fmt.Errorf("temp work dir still present: %s", work)
	}
	return nil
}
