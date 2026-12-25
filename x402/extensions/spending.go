package extensions

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// Policy is the spending-policy data model (draft 0.1 field names).
type Policy struct {
	PerTxMax     string   `json:"perTxMax"`
	PerWindowMax string   `json:"perWindowMax"`
	WindowSecs   uint32   `json:"windowSecs"`
	AllowList    []string `json:"allowList"`
	DenyList     []string `json:"denyList"`
	Expiry       *int64   `json:"expiry"`
	Escalation   *string  `json:"escalation"`
	Asset        *string  `json:"asset"`
}

// SpendingLimits are the bounds a facilitator advertises.
type SpendingLimits struct {
	MaxWindowSecs uint32 `json:"maxWindowSecs,omitempty"`
	MaxAmount     string `json:"maxAmount,omitempty"`
	MaxListLength int    `json:"maxListLength,omitempty"`
	MaxTreeDepth  int    `json:"maxTreeDepth,omitempty"`
}

// SpendingInfo is the spending-policy extension info, with Aether binding.
type SpendingInfo struct {
	Registry string          `json:"registry"`
	Account  string          `json:"account,omitempty"`
	Version  string          `json:"version,omitempty"`
	Limits   *SpendingLimits `json:"limits,omitempty"`
	Policy   *Policy         `json:"policy,omitempty"`
	Aether   *AetherSpend    `json:"aether,omitempty"`
}

// AetherSpend is how Aether stores the same limits.
type AetherSpend struct {
	Mandate    *MandateBind    `json:"mandate,omitempty"`
	SessionKey *SessionKeyBind `json:"sessionKey,omitempty"`
	Guardian   *GuardianBind   `json:"guardian,omitempty"`
	Grant      *GrantBind      `json:"grant,omitempty"`
}

// MandateBind is an owner-signed spending mandate (paywall.Mandate).
type MandateBind struct {
	Owner         string   `json:"owner"`
	Agent         string   `json:"agent"`
	MaxPerPayment string   `json:"maxPerPayment"`
	MaxTotal      string   `json:"maxTotal,omitempty"`
	PayTo         []string `json:"payTo,omitempty"`
	NotBefore     int64    `json:"notBefore"`
	Expires       int64    `json:"expires"`
}

// SessionKeyBind is x/accountauth SessionKey spend fields.
type SessionKeyBind struct {
	SpendLimitUaeth string   `json:"spendLimitUaeth"`
	ExpiresAtUnix   int64    `json:"expiresAtUnix"`
	AllowedMsgTypes []string `json:"allowedMsgTypes,omitempty"`
}

// GuardianBind is x/accountauth GuardianThreshold.
type GuardianBind struct {
	Threshold       uint32   `json:"threshold"`
	GuardianPubkeys []string `json:"guardianPubkeys"`
}

// GrantBind is a capped send grant (x/agentauth).
type GrantBind struct {
	PerPaymentLimit string   `json:"perPaymentLimit,omitempty"`
	DailyLimit      string   `json:"dailyLimit,omitempty"`
	SpendLimit      string   `json:"spendLimit,omitempty"`
	AllowList       []string `json:"allowList,omitempty"`
}

// SpendingExtension is the {info, schema} envelope.
type SpendingExtension struct {
	Info   SpendingInfo    `json:"info"`
	Schema json.RawMessage `json:"schema,omitempty"`
}

// Spend is one payment checked against a policy.
type Spend struct {
	Amount        string `json:"amount"`
	Payee         string `json:"payee"`
	Now           int64  `json:"now"`
	SpentInWindow string `json:"spentInWindow"`
	Asset         string `json:"asset,omitempty"`
}

// ParseSpending reads and validates a spending-policy info or envelope.
func ParseSpending(data []byte) (*SpendingInfo, error) {
	if looksLikeEnvelope(data) {
		var env SpendingExtension
		if err := decodeStrict(data, &env); err != nil {
			return nil, err
		}
		if err := ValidateSpending(&env.Info); err != nil {
			return nil, err
		}
		return &env.Info, nil
	}
	var info SpendingInfo
	if err := decodeStrict(data, &info); err != nil {
		return nil, err
	}
	if err := ValidateSpending(&info); err != nil {
		return nil, err
	}
	return &info, nil
}

// ValidateSpending fail-closes on a malformed policy advertisement.
func ValidateSpending(info *SpendingInfo) error {
	if info.Registry == "" {
		return refuse("policy_invalid", "registry is required")
	}
	if info.Version != "" && info.Version != SpendingVersion {
		return refuse("policy_invalid", "version must be 0.1")
	}
	if info.Account != "" {
		if err := requireAddress("account", info.Account); err != nil {
			return refuse("policy_invalid", err.Error())
		}
	}
	if info.Limits != nil {
		if info.Limits.MaxAmount != "" && !validAmount(info.Limits.MaxAmount, true) {
			return refuse("policy_invalid", "limits.maxAmount is malformed")
		}
	}
	if info.Policy != nil {
		if err := ValidatePolicy(info.Policy); err != nil {
			return err
		}
	}
	if info.Aether != nil {
		return validateAetherSpend(info.Aether)
	}
	return nil
}

// ValidatePolicy applies the draft 0.1 wire rules.
func ValidatePolicy(p *Policy) error {
	if !validAmount(p.PerTxMax, true) {
		return refuse("policy_invalid", "perTxMax must be an integer string")
	}
	if !validAmount(p.PerWindowMax, true) {
		return refuse("policy_invalid", "perWindowMax must be an integer string")
	}
	if p.WindowSecs < 1 {
		return refuse("policy_invalid", "windowSecs must be at least 1")
	}
	if p.Expiry != nil && *p.Expiry < 1 {
		return refuse("policy_invalid", "expiry 0 is invalid; use null for never")
	}
	if p.Escalation != nil {
		if *p.Escalation == "" {
			return refuse("policy_invalid", "escalation must be an address or key")
		}
		if ValidAddress(*p.Escalation) {
			// ok
		} else if len(*p.Escalation) < 8 {
			return refuse("policy_invalid", "escalation is malformed")
		}
	}
	if p.Asset != nil && *p.Asset == "" {
		return refuse("policy_invalid", "asset must be a CAIP-19 id or omitted")
	}
	if err := checkAddrList("allowList", p.AllowList); err != nil {
		return err
	}
	if err := checkAddrList("denyList", p.DenyList); err != nil {
		return err
	}
	return nil
}

func checkAddrList(field string, list []string) error {
	seen := map[string]bool{}
	for _, a := range list {
		if !ValidAddress(a) {
			return refuse("policy_invalid", field+" entries must be aether1 addresses")
		}
		if seen[a] {
			return refuse("policy_invalid", field+" has a duplicate")
		}
		seen[a] = true
	}
	return nil
}

func validateAetherSpend(a *AetherSpend) error {
	if a.Mandate != nil {
		m := a.Mandate
		if err := requireAddress("mandate.owner", m.Owner); err != nil {
			return err
		}
		if err := requireAddress("mandate.agent", m.Agent); err != nil {
			return err
		}
		if m.MaxPerPayment == "" {
			return refuse("policy_invalid", "mandate.maxPerPayment is required")
		}
		if m.Expires <= m.NotBefore {
			return refuse("policy_invalid", "mandate.expires must be after notBefore")
		}
		for _, p := range m.PayTo {
			if err := requireAddress("mandate.payTo", p); err != nil {
				return err
			}
		}
	}
	if a.SessionKey != nil {
		if !validAmount(a.SessionKey.SpendLimitUaeth, true) {
			return refuse("policy_invalid", "sessionKey.spendLimitUaeth must be an integer string")
		}
		if a.SessionKey.ExpiresAtUnix <= 0 {
			return refuse("policy_invalid", "sessionKey.expiresAtUnix must be a unix time")
		}
	}
	if a.Guardian != nil {
		if a.Guardian.Threshold < 1 || int(a.Guardian.Threshold) > len(a.Guardian.GuardianPubkeys) {
			return refuse("policy_invalid", "guardian threshold must be 1..N")
		}
		if len(a.Guardian.GuardianPubkeys) == 0 || len(a.Guardian.GuardianPubkeys) > 10 {
			return refuse("policy_invalid", "guardian set is 1 to 10 keys")
		}
	}
	if a.Grant != nil {
		g := a.Grant
		for _, pair := range [][2]string{{"perPaymentLimit", g.PerPaymentLimit}, {"dailyLimit", g.DailyLimit}, {"spendLimit", g.SpendLimit}} {
			if pair[1] != "" && !validAmount(pair[1], true) {
				return refuse("policy_invalid", "grant."+pair[0]+" must be an integer string")
			}
		}
		if err := checkAddrList("grant.allowList", g.AllowList); err != nil {
			return err
		}
	}
	return nil
}

func parseUint(s string) (uint64, error) {
	return strconv.ParseUint(s, 10, 64)
}

// CheckPolicy evaluates one spend against one policy, in the draft's order.
func CheckPolicy(p *Policy, spend Spend) error {
	if err := ValidatePolicy(p); err != nil {
		return err
	}
	if !validAmount(spend.Amount, true) {
		return refuse("invalid_payload", "spend amount must be an integer string")
	}
	if err := requireAddress("payee", spend.Payee); err != nil {
		return err
	}
	if spend.SpentInWindow == "" {
		spend.SpentInWindow = "0"
	}
	if !validAmount(spend.SpentInWindow, true) {
		return refuse("invalid_payload", "spentInWindow must be an integer string")
	}
	if p.Expiry != nil && spend.Now >= *p.Expiry {
		return refuse("policy_expired", "policy expired")
	}
	for _, d := range p.DenyList {
		if d == spend.Payee {
			return refuse("payee_denied", "payee is denied")
		}
	}
	if p.AllowList != nil {
		ok := false
		for _, a := range p.AllowList {
			if a == spend.Payee {
				ok = true
				break
			}
		}
		if !ok {
			return refuse("payee_not_allowed", "payee is not on the allow list")
		}
	}
	amt, _ := parseUint(spend.Amount)
	perTx, _ := parseUint(p.PerTxMax)
	if amt > perTx {
		return refuse("per_tx_exceeded", "amount exceeds perTxMax")
	}
	spent, _ := parseUint(spend.SpentInWindow)
	perWin, _ := parseUint(p.PerWindowMax)
	if spent+amt < spent || spent+amt > perWin {
		return refuse("per_window_exceeded", "window cap exceeded")
	}
	if p.Asset != nil && spend.Asset != "" && *p.Asset != spend.Asset && *p.Asset != AssetUAETH {
		// CAIP-19 form cosmos:aether-1/coin:uaeth also accepted
		want := *p.Asset
		if want != spend.Asset && want != NetworkMainnet+"/coin:"+spend.Asset {
			return refuse("asset_not_covered", "spend asset is not the policy asset")
		}
	}
	return nil
}

func mandateAmount(s string) (string, error) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return "", refuse("policy_invalid", "mandate amount is malformed")
	}
	n := s[:i]
	if n != "0" && n[0] == '0' {
		return "", refuse("policy_invalid", "mandate amount has a leading zero")
	}
	denom := s[i:]
	if denom != "" && denom != AssetUAETH {
		return "", refuse("asset_not_covered", "this binding maps uaeth mandates")
	}
	return n, nil
}

// MandateToPolicy maps an Aether mandate onto a spending-policy object.
func MandateToPolicy(m MandateBind) (*Policy, error) {
	if err := validateAetherSpend(&AetherSpend{Mandate: &m}); err != nil {
		return nil, err
	}
	perTx, err := mandateAmount(m.MaxPerPayment)
	if err != nil {
		return nil, err
	}
	perWin := perTx
	if m.MaxTotal != "" {
		perWin, err = mandateAmount(m.MaxTotal)
		if err != nil {
			return nil, err
		}
	}
	exp := m.Expires
	asset := AssetUAETH
	p := &Policy{
		PerTxMax: perTx, PerWindowMax: perWin, WindowSecs: 86400,
		AllowList: append([]string(nil), m.PayTo...), DenyList: []string{},
		Expiry: &exp, Asset: &asset,
	}
	if len(m.PayTo) == 0 {
		p.AllowList = nil
	}
	if err := ValidatePolicy(p); err != nil {
		return nil, err
	}
	return p, nil
}

// SessionKeyToPolicy maps a session key's lifetime uaeth cap.
func SessionKeyToPolicy(s SessionKeyBind) (*Policy, error) {
	if err := validateAetherSpend(&AetherSpend{SessionKey: &s}); err != nil {
		return nil, err
	}
	exp := s.ExpiresAtUnix
	asset := AssetUAETH
	p := &Policy{
		PerTxMax: s.SpendLimitUaeth, PerWindowMax: s.SpendLimitUaeth, WindowSecs: 86400,
		DenyList: []string{}, Expiry: &exp, Asset: &asset,
	}
	return p, ValidatePolicy(p)
}

// GrantToPolicy maps a capped send grant. Daily window is 86400 seconds.
func GrantToPolicy(g GrantBind) (*Policy, error) {
	if err := validateAetherSpend(&AetherSpend{Grant: &g}); err != nil {
		return nil, err
	}
	perTx := g.PerPaymentLimit
	if perTx == "" {
		perTx = g.SpendLimit
	}
	if perTx == "" {
		perTx = g.DailyLimit
	}
	if perTx == "" {
		return nil, refuse("policy_invalid", "grant has no cap to map")
	}
	perWin := g.DailyLimit
	if perWin == "" {
		perWin = g.SpendLimit
	}
	if perWin == "" {
		perWin = perTx
	}
	asset := AssetUAETH
	p := &Policy{
		PerTxMax: perTx, PerWindowMax: perWin, WindowSecs: 86400,
		AllowList: append([]string(nil), g.AllowList...), DenyList: []string{}, Asset: &asset,
	}
	if len(g.AllowList) == 0 {
		p.AllowList = nil
	}
	return p, ValidatePolicy(p)
}

// PolicyToMandate maps a policy back to mandate fields. Owner and agent
// must be supplied; they are not policy fields.
func PolicyToMandate(p *Policy, owner, agent string, notBefore int64) (*MandateBind, error) {
	if err := ValidatePolicy(p); err != nil {
		return nil, err
	}
	if err := requireAddress("owner", owner); err != nil {
		return nil, err
	}
	if err := requireAddress("agent", agent); err != nil {
		return nil, err
	}
	if p.Expiry == nil {
		return nil, refuse("policy_invalid", "a mandate needs an expiry")
	}
	m := &MandateBind{
		Owner: owner, Agent: agent, MaxPerPayment: p.PerTxMax, MaxTotal: p.PerWindowMax,
		PayTo: append([]string(nil), p.AllowList...), NotBefore: notBefore, Expires: *p.Expiry,
	}
	return m, validateAetherSpend(&AetherSpend{Mandate: m})
}

// GuardianEscalation is the escalation label for an M-of-N guardian set.
func GuardianEscalation(g GuardianBind) string {
	return fmt.Sprintf("guardian:%d-of-%d", g.Threshold, len(g.GuardianPubkeys))
}
