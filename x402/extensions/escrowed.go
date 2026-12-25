package extensions

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// EscrowedInfo is the escrowed-settlement extension's info object, plus
// the Aether binding fields a mapper needs (payer, arbiter, onExpiry,
// terms, job, milestones, bond).
type EscrowedInfo struct {
	Required       bool              `json:"required,omitempty"`
	Provider       string            `json:"provider"`
	AgreementID    string            `json:"agreementId"`
	Nonce          string            `json:"nonce"`
	Network        string            `json:"network"`
	Asset          string            `json:"asset"`
	Amount         string            `json:"amount"`
	PayTo          string            `json:"payTo"`
	EscrowContract string            `json:"escrowContract,omitempty"`
	Conditions     []EscrowCondition `json:"conditions,omitempty"`
	ExpiresAt      int64             `json:"expiresAt,omitempty"`
	VerifyURL      string            `json:"verifyUrl,omitempty"`
	FundingTx      string            `json:"fundingTx,omitempty"`
	Payer          string            `json:"payer,omitempty"`
}

// EscrowCondition is one advertised release condition.
type EscrowCondition struct {
	Type          string   `json:"type"`
	Arbiter       string   `json:"arbiter,omitempty"`
	OnExpiry      string   `json:"onExpiry,omitempty"`
	JobID         string   `json:"jobId,omitempty"`
	Index         int      `json:"index,omitempty"`
	Amount        string   `json:"amount,omitempty"`
	Terms         string   `json:"terms,omitempty"`
	Seller        string   `json:"seller,omitempty"`
	Arbiters      []string `json:"arbiters,omitempty"`
	WindowSeconds int      `json:"windowSeconds,omitempty"`
}

// EscrowedExtension is the {info, schema} envelope.
type EscrowedExtension struct {
	Info   EscrowedInfo    `json:"info"`
	Schema json.RawMessage `json:"schema,omitempty"`
}

// CreateEscrowParams is MsgCreateEscrow as clients sign it.
type CreateEscrowParams struct {
	Payer     string `json:"payer"`
	Payee     string `json:"payee"`
	Arbiter   string `json:"arbiter,omitempty"`
	Amount    string `json:"amount"`
	Denom     string `json:"denom"`
	ExpiresAt int64  `json:"expiresAt"`
	OnExpiry  string `json:"onExpiry"`
	Terms     string `json:"terms"`
}

// SettleEscrowParams is MsgReleaseEscrow or MsgRefundEscrow.
type SettleEscrowParams struct {
	Action string `json:"action"` // "release" or "refund"
	Sender string `json:"sender"`
	ID     uint64 `json:"id"`
}

// ParseEscrowed reads and validates an escrowed-settlement info object
// or its {info, schema} envelope.
func ParseEscrowed(data []byte) (*EscrowedInfo, error) {
	if looksLikeEnvelope(data) {
		var env EscrowedExtension
		if err := decodeStrict(data, &env); err != nil {
			return nil, err
		}
		if err := ValidateEscrowed(&env.Info); err != nil {
			return nil, err
		}
		return &env.Info, nil
	}
	var info EscrowedInfo
	if err := decodeStrict(data, &info); err != nil {
		return nil, err
	}
	if err := ValidateEscrowed(&info); err != nil {
		return nil, err
	}
	return &info, nil
}

// ValidateEscrowed fail-closes on a malformed offer or echo.
func ValidateEscrowed(info *EscrowedInfo) error {
	if info.Provider != ProviderAetherEscrow {
		return refuse("invalid_payload", "provider must be aether-escrow")
	}
	if info.AgreementID == "" || len(info.AgreementID) > 128 {
		return refuse("invalid_payload", "agreementId is required")
	}
	if !nonceRe.MatchString(info.Nonce) {
		return refuse("invalid_payload", "nonce must be 8 to 128 token characters")
	}
	if err := requireNetwork(info.Network); err != nil {
		return err
	}
	if !validDenom(info.Asset) {
		return refuse("invalid_payload", "asset must be a bank denom")
	}
	if !validAmount(info.Amount, false) {
		return refuse("invalid_payload", "amount must be a positive integer string")
	}
	if err := requireAddress("payTo", info.PayTo); err != nil {
		return err
	}
	if info.EscrowContract != "" {
		if err := requireAddress("escrowContract", info.EscrowContract); err != nil {
			return err
		}
	}
	if info.Payer != "" {
		if err := requireAddress("payer", info.Payer); err != nil {
			return err
		}
		if info.Payer == info.PayTo {
			return refuse("invalid_payload", "payer and payTo are the same account")
		}
	}
	if info.ExpiresAt < 0 {
		return refuse("invalid_payload", "expiresAt must be a unix time")
	}
	if info.VerifyURL != "" && !strings.HasPrefix(info.VerifyURL, "https://") && !strings.HasPrefix(info.VerifyURL, "http://") {
		return refuse("invalid_payload", "verifyUrl must be an http(s) URL")
	}
	if err := checkLen("fundingTx", info.FundingTx, 128); err != nil {
		return err
	}
	return validateConditions(info)
}

func validateConditions(info *EscrowedInfo) error {
	seen := map[string]bool{}
	var milestoneSum uint64
	milestones := 0
	for i, c := range info.Conditions {
		switch c.Type {
		case "arbiter":
			if err := requireAddress("arbiter", c.Arbiter); err != nil {
				return err
			}
			if c.Arbiter == info.PayTo || (info.Payer != "" && c.Arbiter == info.Payer) {
				return refuse("invalid_payload", "the arbiter must be a third account")
			}
		case "onExpiry":
			if c.OnExpiry != "release" && c.OnExpiry != "refund" {
				return refuse("invalid_payload", "onExpiry must be release or refund")
			}
		case "job":
			if !jobIDRe.MatchString(c.JobID) {
				return refuse("invalid_payload", "jobId is 16 lowercase hex digits")
			}
		case "milestone":
			if c.Index < 1 {
				return refuse("invalid_payload", "milestone index starts at 1")
			}
			if !validAmount(c.Amount, false) {
				return refuse("invalid_payload", "milestone amount must be a positive integer string")
			}
			n, err := strconv.ParseUint(c.Amount, 10, 64)
			if err != nil {
				return refuse("invalid_payload", "milestone amount is too large")
			}
			milestoneSum += n
			milestones++
			if err := checkLen("milestone terms", c.Terms, 200); err != nil {
				return err
			}
		case "bond":
			if err := requireAddress("bond seller", c.Seller); err != nil {
				return err
			}
			if len(c.Arbiters) > 2 {
				return refuse("invalid_payload", "a bond names at most 2 arbiters")
			}
			seenArb := map[string]bool{}
			for _, a := range c.Arbiters {
				if err := requireAddress("bond arbiter", a); err != nil {
					return err
				}
				if a == c.Seller || seenArb[a] {
					return refuse("invalid_payload", "bond arbiters must be distinct third accounts")
				}
				seenArb[a] = true
			}
		case "optimistic":
			if c.WindowSeconds < 60 {
				return refuse("invalid_payload", "optimistic windowSeconds is at least 60")
			}
		default:
			return refuse("invalid_payload", fmt.Sprintf("conditions[%d]: unknown type %q", i, c.Type))
		}
		key := c.Type
		if c.Type == "milestone" {
			key = fmt.Sprintf("milestone:%d", c.Index)
		}
		if seen[key] && c.Type != "milestone" {
			return refuse("invalid_payload", "duplicate condition "+c.Type)
		}
		seen[key] = true
	}
	if milestones > 0 {
		total, err := strconv.ParseUint(info.Amount, 10, 64)
		if err != nil || milestoneSum != total {
			return refuse("agreement_terms_mismatch", "milestone amounts must sum to amount")
		}
	}
	return nil
}

func condition(info *EscrowedInfo, typ string) *EscrowCondition {
	for i := range info.Conditions {
		if info.Conditions[i].Type == typ {
			return &info.Conditions[i]
		}
	}
	return nil
}

// OfferToEscrows maps a validated offer to one MsgCreateEscrow per
// milestone, or a single create when there are no milestones. A bond
// condition maps to the seller's bond escrow instead of a hire.
func OfferToEscrows(info *EscrowedInfo) ([]CreateEscrowParams, error) {
	if err := ValidateEscrowed(info); err != nil {
		return nil, err
	}
	if info.Payer == "" {
		return nil, refuse("invalid_payload", "payer is required to map an offer to MsgCreateEscrow")
	}
	if info.ExpiresAt <= 0 {
		return nil, refuse("invalid_payload", "expiresAt is required to map an offer to MsgCreateEscrow")
	}
	if bond := condition(info, "bond"); bond != nil {
		terms := "bond:" + bond.Seller
		if len(bond.Arbiters) > 0 {
			terms += ":" + strings.Join(bond.Arbiters, ",")
		}
		if len(terms) > 256 {
			return nil, refuse("invalid_payload", "bond terms exceed 256 bytes")
		}
		return []CreateEscrowParams{{
			Payer: bond.Seller, Payee: JobBoardAddress, Amount: info.Amount, Denom: info.Asset,
			ExpiresAt: info.ExpiresAt, OnExpiry: "refund", Terms: terms,
		}}, nil
	}
	arbiter := ""
	if c := condition(info, "arbiter"); c != nil {
		arbiter = c.Arbiter
	}
	onExpiry := "refund"
	if c := condition(info, "onExpiry"); c != nil {
		onExpiry = c.OnExpiry
	} else if condition(info, "job") != nil {
		onExpiry = "release"
	}
	terms := ""
	if c := condition(info, "job"); c != nil {
		terms = "job:" + c.JobID
	}
	var milestones []EscrowCondition
	for _, c := range info.Conditions {
		if c.Type == "milestone" {
			milestones = append(milestones, c)
		}
	}
	if len(milestones) == 0 {
		if len(terms) > 256 {
			return nil, refuse("invalid_payload", "terms exceed 256 bytes")
		}
		return []CreateEscrowParams{{
			Payer: info.Payer, Payee: info.PayTo, Arbiter: arbiter, Amount: info.Amount, Denom: info.Asset,
			ExpiresAt: info.ExpiresAt, OnExpiry: onExpiry, Terms: terms,
		}}, nil
	}
	out := make([]CreateEscrowParams, 0, len(milestones))
	for _, m := range milestones {
		mt := fmt.Sprintf("milestone:%d", m.Index)
		if terms != "" {
			mt += ":" + terms
		}
		if m.Terms != "" {
			mt += ":" + m.Terms
		}
		if len(mt) > 256 {
			return nil, refuse("invalid_payload", "milestone terms exceed 256 bytes")
		}
		out = append(out, CreateEscrowParams{
			Payer: info.Payer, Payee: info.PayTo, Arbiter: arbiter, Amount: m.Amount, Denom: info.Asset,
			ExpiresAt: info.ExpiresAt, OnExpiry: onExpiry, Terms: mt,
		})
	}
	return out, nil
}

// EscrowToOffer maps a create-escrow (or an open escrow) back to an
// escrowed-settlement info. agreementId and nonce identify the offer.
func EscrowToOffer(p CreateEscrowParams, agreementID, nonce, network string) (*EscrowedInfo, error) {
	if err := requireAddress("payer", p.Payer); err != nil {
		return nil, err
	}
	if err := requireAddress("payee", p.Payee); err != nil {
		return nil, err
	}
	if p.Payer == p.Payee {
		return nil, refuse("invalid_payload", "payer and payee are the same account")
	}
	if p.Arbiter != "" {
		if err := requireAddress("arbiter", p.Arbiter); err != nil {
			return nil, err
		}
		if p.Arbiter == p.Payer || p.Arbiter == p.Payee {
			return nil, refuse("invalid_payload", "the arbiter must be a third account")
		}
	}
	if !validAmount(p.Amount, false) {
		return nil, refuse("invalid_payload", "amount must be a positive integer string")
	}
	if !validDenom(p.Denom) {
		return nil, refuse("invalid_payload", "denom must be a bank denom")
	}
	if p.OnExpiry != "release" && p.OnExpiry != "refund" {
		return nil, refuse("invalid_payload", "onExpiry must be release or refund")
	}
	if p.ExpiresAt <= 0 {
		return nil, refuse("invalid_payload", "expiresAt must be a unix time")
	}
	if err := checkLen("terms", p.Terms, 256); err != nil {
		return nil, err
	}
	if err := requireNetwork(network); err != nil {
		return nil, err
	}
	info := &EscrowedInfo{
		Provider: ProviderAetherEscrow, AgreementID: agreementID, Nonce: nonce,
		Network: network, Asset: p.Denom, Amount: p.Amount, PayTo: p.Payee,
		EscrowContract: EscrowModuleAccount, ExpiresAt: p.ExpiresAt, Payer: p.Payer,
		Conditions: []EscrowCondition{{Type: "onExpiry", OnExpiry: p.OnExpiry}},
	}
	if p.Arbiter != "" {
		info.Conditions = append([]EscrowCondition{{Type: "arbiter", Arbiter: p.Arbiter}}, info.Conditions...)
	}
	if strings.HasPrefix(p.Terms, "job:") {
		id := strings.TrimPrefix(p.Terms, "job:")
		if !jobIDRe.MatchString(id) {
			return nil, refuse("invalid_payload", "job terms must be job:<16 hex>")
		}
		info.Conditions = append(info.Conditions, EscrowCondition{Type: "job", JobID: id})
	}
	if strings.HasPrefix(p.Terms, "bond:") {
		seller, arbiters, ok := parseBondTerms(p.Terms)
		if !ok {
			return nil, refuse("invalid_payload", "bond terms are malformed")
		}
		info.PayTo = p.Payee
		info.Conditions = append(info.Conditions, EscrowCondition{Type: "bond", Seller: seller, Arbiters: arbiters})
	}
	if err := ValidateEscrowed(info); err != nil {
		return nil, err
	}
	return info, nil
}

func parseBondTerms(terms string) (string, []string, bool) {
	rest, found := strings.CutPrefix(terms, "bond:")
	if !found || rest == "" {
		return "", nil, false
	}
	seller, list, hasList := strings.Cut(rest, ":")
	if seller == "" {
		return "", nil, false
	}
	if !hasList {
		return seller, nil, true
	}
	if list == "" {
		return "", nil, false
	}
	return seller, strings.Split(list, ","), true
}

// SettlementToEscrow maps a release or refund onto the matching message.
func SettlementToEscrow(action, sender string, id uint64) (*SettleEscrowParams, error) {
	if action != "release" && action != "refund" {
		return nil, refuse("invalid_payload", "settlement action must be release or refund")
	}
	if err := requireAddress("sender", sender); err != nil {
		return nil, err
	}
	if id == 0 {
		return nil, refuse("invalid_payload", "escrow id must be at least 1")
	}
	return &SettleEscrowParams{Action: action, Sender: sender, ID: id}, nil
}
