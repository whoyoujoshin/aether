package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// Spending mandates (docs/MANDATES.md): the owner signs, with their own
// key, what this agent may pay (agentmcp mandate); agentmcp, given the
// file (--mandate-file), sends it with every paid request so a seller can
// see who answers for the agent and check it is within what the owner
// allowed. The mandate restates the owner's limits for sellers; the
// limits that bind the agent are still this server's own.

var (
	mandateFile string
	mandate     *paywall.Mandate // nil: none
	mandateHdr  string

	mandateAgentOnce sync.Once
	mandateAgent     string // the account this agent pays from; "" if unknown
)

// loadMandate reads --mandate-file at startup: it must verify and be for
// this chain. An expired one is loaded (and reported) so get_mandate can
// say so; it is never sent.
func loadMandate(path string) error {
	bz, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m paywall.Mandate
	if err := json.Unmarshal(bz, &m); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := m.VerifyWith(context.Background(), accountKeys); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if m.Network != chainID {
		return fmt.Errorf("%s is for %s, not %s", path, m.Network, chainID)
	}
	hdr, err := paywall.EncodeMandate(&m)
	if err != nil {
		return err
	}
	mandate, mandateHdr = &m, hdr
	if time.Now().Unix() >= m.Expires {
		log.Printf("mandate %s expired %s: it won't be sent; ask the owner for a new one", m.ID, time.Unix(m.Expires, 0).UTC().Format(time.RFC3339))
	}
	return nil
}

// payingAccount is the account this agent's payments come from.
func payingAccount() string {
	mandateAgentOnce.Do(func() {
		w, err := newWallet()
		if err != nil {
			return
		}
		if agent, err := getOrCreateAgentAccount(w); err == nil {
			mandateAgent = payer(agent.Address)
		}
	})
	return mandateAgent
}

// mandateHeader is the value to send as paywall.HeaderMandate, or "" when
// there is no mandate, it has lapsed, or it names another agent.
func mandateHeader() string {
	if mandate == nil {
		return ""
	}
	now := time.Now().Unix()
	if now < mandate.NotBefore || now >= mandate.Expires {
		return ""
	}
	if a := payingAccount(); a == "" || a != mandate.Agent {
		return ""
	}
	return mandateHdr
}

// mandateRefusal turns a seller's 403 for a mandate into this server's
// error, so the agent sees a code rather than a page.
func mandateRefusal(r *httpResult) error {
	if r.status != http.StatusForbidden {
		return nil
	}
	var body struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(r.body, &body) != nil || !strings.HasPrefix(body.Error, "MANDATE_") {
		return nil
	}
	return newError(codeMandateRefused, fmt.Sprintf("%s: %s (nothing was paid)", body.Error, body.Message))
}

type getMandateOutput struct {
	Present       bool     `json:"present"`
	ID            string   `json:"id,omitempty"`
	Owner         string   `json:"owner,omitempty"`
	Agent         string   `json:"agent,omitempty"`
	MaxPerPayment string   `json:"maxPerPayment,omitempty"`
	MaxTotal      string   `json:"maxTotal,omitempty"`
	PayTo         []string `json:"payTo,omitempty"`
	NotBefore     string   `json:"notBefore,omitempty"`
	Expires       string   `json:"expires,omitempty"`
	Purpose       string   `json:"purpose,omitempty"`
	Sent          bool     `json:"sent" jsonschema:"whether paid requests carry it now"`
	// Set in grant mode when the granter's send grant has a per-payment
	// cap. False means maxPerPayment is above that cap (or a denom the
	// cap does not cover); the chain would refuse the larger payment.
	WithinChainPerPayment *bool  `json:"withinChainPerPayment,omitempty"`
	ChainPerPayment       string `json:"chainPerPayment,omitempty"`
	Message               string `json:"message"`
}

func toolGetMandate(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, getMandateOutput, error) {
	if mandate == nil {
		return nil, getMandateOutput{Message: "no spending mandate: paid requests carry none. The owner can sign one with `agentmcp mandate` and start this server with --mandate-file."}, nil
	}
	m := mandate
	out := getMandateOutput{
		Present: true, ID: m.ID, Owner: m.Owner, Agent: m.Agent, MaxPerPayment: m.MaxPerPayment, MaxTotal: m.MaxTotal, PayTo: m.PayTo,
		NotBefore: time.Unix(m.NotBefore, 0).UTC().Format(time.RFC3339), Expires: time.Unix(m.Expires, 0).UTC().Format(time.RFC3339),
		Purpose: m.Purpose, Sent: mandateHeader() != "",
	}
	now := time.Now().Unix()
	switch {
	case now >= m.Expires:
		out.Message = "expired: it isn't sent; ask the owner for a new one"
	case now < m.NotBefore:
		out.Message = "not valid yet: it is sent from notBefore"
	case payingAccount() != m.Agent:
		out.Message = fmt.Sprintf("it names agent %s, but this agent pays from %s: it isn't sent", m.Agent, payingAccount())
	default:
		out.Message = "sent with every paid request; sellers that check mandates see the owner and these limits"
	}
	if within, text, note := mandateChainCap(m); note != "" || text != "" {
		out.WithinChainPerPayment = &within
		out.ChainPerPayment = text
		if !within && note != "" {
			out.Message = strings.TrimSpace(out.Message + " " + note)
		}
	}
	return nil, out, nil
}

// mandateChainCap compares the mandate's maxPerPayment with the
// granter's on-chain per-payment cap, when this agent pays from a
// grant. A node that can't be asked is not an error: the mandate is
// still reported.
func mandateChainCap(m *paywall.Mandate) (within bool, capText, note string) {
	if granter == "" || m == nil || m.MaxPerPayment == "" {
		return false, "", ""
	}
	c, err := dialChain()
	if err != nil {
		return false, "", ""
	}
	defer c.close()
	w, err := newWallet()
	if err != nil {
		return false, "", ""
	}
	acc, err := getOrCreateAgentAccount(w)
	if err != nil {
		return false, "", ""
	}
	g, err := c.sendGrant(granter, acc.Address)
	if err != nil || g == nil || len(g.PerPayment) == 0 {
		return false, "", ""
	}
	return compareMandateCap(m.MaxPerPayment, g.PerPayment)
}

// compareMandateCap reports whether maxPerPayment, written as a receipt
// amount, is within per. comparable is false when maxPerPayment does
// not parse or per has no cap to compare.
func compareMandateCap(maxPer string, per sdk.Coins) (within bool, capText, note string) {
	denom, amt, ok := parseReceiptAmount(maxPer)
	if !ok || len(per) == 0 {
		return false, "", ""
	}
	cap, ok := coinAmount(per, denom)
	if !ok {
		return false, "", "warning: the on-chain per-payment cap does not cover this mandate's asset, so the chain would refuse that payment"
	}
	capText = cap.String()
	if denom != "" && denom != "uaeth" {
		capText += denom
	}
	if amt.GT(cap) {
		return false, capText, fmt.Sprintf("warning: maxPerPayment is above the on-chain per-payment cap (%s); the chain will refuse a larger payment", capText)
	}
	return true, capText, ""
}

// onChainPerPayment reads the granter's per-payment cap for grantee.
func onChainPerPayment(grpc, granter, grantee string) (sdk.Coins, error) {
	c, err := wallet.NewClient(grpc)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	g, err := c.GetSendGrant(granter, grantee)
	if err != nil {
		return nil, fmt.Errorf("reading the send grant: %w", err)
	}
	if len(g.PerPayment) == 0 {
		return nil, errors.New("that grant has no per-payment cap; pass --max-per-payment")
	}
	return g.PerPayment, nil
}

func parseReceiptAmount(s string) (denom string, amount math.Int, ok bool) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return "", math.Int{}, false
	}
	amount, ok = math.NewIntFromString(s[:i])
	if !ok || !amount.IsPositive() {
		return "", math.Int{}, false
	}
	denom = s[i:]
	if denom == "" {
		denom = "uaeth"
	}
	return denom, amount, true
}

// runMandateCommand is `agentmcp mandate`: the owner signs a mandate with
// their own key, wherever that key is (not on the agent's machine).
func runMandateCommand(args []string) error {
	fs := flag.NewFlagSet("mandate", flag.ExitOnError)
	ownerKey := fs.String("owner-key", "", "keyring account of the owner, who signs")
	dir := fs.String("keyring-dir", "", "keyring directory holding --owner-key")
	backend := fs.String("keyring-backend", "test", "keyring backend holding --owner-key")
	agent := fs.String("agent", "", "the agent's paying address (get_agent_address; in grant mode, the granter)")
	maxPer := fs.String("max-per-payment", "", `the most one payment may be, with its unit, e.g. "0.01 AETH" or "0.05 USDC". Omit it with --grpc and --grantee to use the on-chain uaeth per-payment cap`)
	grpcAddr := fs.String("grpc", "", "optional node gRPC (host:port), to read an on-chain per-payment cap")
	grantee := fs.String("grantee", "", "optional agent key address whose send grant --grpc reads")
	maxTotal := fs.String("max-total", "", "optional: the most in all, with its unit (stated for sellers; agentmcp's --daily-limit is what binds)")
	payTo := fs.String("pay-to", "", "optional: the only payees allowed (comma-separated addresses)")
	validFor := fs.Duration("valid-for", 30*24*time.Hour, "how long the mandate lasts from now")
	purpose := fs.String("purpose", "", "optional: what the agent is for, shown to sellers (one line)")
	chain := fs.String("chain-id", wallet.DefaultNetwork.ChainID, "chain ID")
	out := fs.String("out", "mandate.json", "file to write")
	usdc := wallet.USDCFlags(fs, wallet.USDCSetting{})
	_ = fs.Parse(args)
	if *ownerKey == "" || *dir == "" || *agent == "" {
		return errors.New("--owner-key, --keyring-dir and --agent are required")
	}
	if *maxPer == "" && (*grpcAddr == "" || *grantee == "") {
		return errors.New("--max-per-payment is required (or pass --grpc and --grantee to use the on-chain uaeth per-payment cap)")
	}
	if _, err := sdk.AccAddressFromBech32(*agent); err != nil {
		return fmt.Errorf("--agent: %w", err)
	}
	if *grantee != "" {
		if _, err := sdk.AccAddressFromBech32(*grantee); err != nil {
			return fmt.Errorf("--grantee: %w", err)
		}
	}
	a, err := wallet.NewAssetsFor(*usdc)
	if err != nil {
		return err
	}
	amount := func(name, s string) (string, error) {
		if s == "" {
			return "", nil
		}
		asset, n, err := a.Parse(s)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		return paywall.ReceiptAmount(n, asset.Denom), nil
	}
	m := paywall.Mandate{Network: *chain, Agent: *agent, Purpose: *purpose}
	if m.MaxPerPayment, err = amount("--max-per-payment", *maxPer); err != nil {
		return err
	}
	if m.MaxTotal, err = amount("--max-total", *maxTotal); err != nil {
		return err
	}
	for _, p := range strings.Split(*payTo, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		if _, err := sdk.AccAddressFromBech32(p); err != nil {
			return fmt.Errorf("--pay-to %q: %w", p, err)
		}
		m.PayTo = append(m.PayTo, p)
	}
	registry := codectypes.NewInterfaceRegistry()
	mldsa.RegisterInterfaces(registry)
	w, err := wallet.NewWallet("aetherd", *backend, *dir, codec.NewProtoCodec(registry))
	if err != nil {
		return fmt.Errorf("opening the keyring: %w", err)
	}
	acc, err := w.GetAccount(*ownerKey)
	if err != nil {
		return fmt.Errorf("--owner-key %q: %w", *ownerKey, err)
	}
	if *grpcAddr != "" && *grantee != "" {
		per, ferr := onChainPerPayment(*grpcAddr, acc.Address, *grantee)
		if *maxPer == "" {
			if ferr != nil {
				return ferr
			}
			uaethAmt, ok := coinAmount(per, "uaeth")
			if !ok {
				return errors.New("the on-chain per-payment cap has no uaeth amount; pass --max-per-payment")
			}
			m.MaxPerPayment = paywall.ReceiptAmount(uaethAmt, paywall.Asset)
			*maxPer = uaethAmt.String() + "uaeth"
		} else if ferr == nil {
			if within, _, note := compareMandateCap(m.MaxPerPayment, per); !within && note != "" {
				fmt.Fprintln(os.Stderr, note)
			}
		}
	}
	if m.MaxPerPayment == "" {
		return errors.New("--max-per-payment is required (or pass --grpc and --grantee to use the on-chain uaeth per-payment cap)")
	}
	now := time.Now()
	m.Owner, m.NotBefore, m.Expires = acc.Address, now.Unix(), now.Add(*validFor).Unix()
	signed, err := paywall.NewMandate(m, func(msg []byte) ([]byte, []byte, error) { return w.SignBytes(*ownerKey, msg) })
	if err != nil {
		return err
	}
	bz, _ := json.MarshalIndent(signed, "", "  ")
	if err := os.WriteFile(*out, append(bz, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("Signed mandate %s: %s may pay up to %s a payment for %s until %s.\nWrote %s: start agentmcp with --mandate-file %s.\n",
		signed.ID, signed.Agent, *maxPer, signed.Owner, time.Unix(signed.Expires, 0).UTC().Format(time.RFC3339), *out, *out)
	return nil
}
