package onramp

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RailConfig holds operator merchant credentials. Empty values leave
// that rail inactive unless Sandbox is set.
type RailConfig struct {
	Sandbox bool

	BasePayTo   string
	BaseNetwork string
	BaseRPC     string

	CoinbaseBearer     string
	CoinbaseKeyName    string
	CoinbaseKeySecret  string
	CoinbaseWebhookSec string

	StripeSecret      string
	StripePublishable string
	StripeWebhookSec  string
}

func (c RailConfig) CoinbaseReady() bool {
	return c.Sandbox || c.CoinbaseBearer != "" || (c.CoinbaseKeyName != "" && c.CoinbaseKeySecret != "")
}

func (c RailConfig) StripeReady() bool {
	return c.Sandbox || c.StripeSecret != ""
}

func (c RailConfig) BaseReady() bool {
	return c.Sandbox || x402Addr(c.BasePayTo)
}

func x402Addr(s string) bool {
	return len(s) == 42 && strings.HasPrefix(s, "0x")
}

// Session is what the portal needs to launch a card on-ramp.
type Session struct {
	Provider     string `json:"provider"`
	OrderID      string `json:"order_id"`
	Token        string `json:"token,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
	WidgetURL    string `json:"widget_url,omitempty"`
	Sandbox      bool   `json:"sandbox"`
	PayTo        string `json:"pay_to,omitempty"`
	AmountUSDC   string `json:"amount_usdc,omitempty"`
}

// Rails talks to Coinbase and Stripe, or simulates them in sandbox.
type Rails struct {
	cfg  RailConfig
	http *http.Client
}

func NewRails(cfg RailConfig) *Rails {
	if cfg.BaseNetwork == "" {
		cfg.BaseNetwork = "base"
	}
	return &Rails{cfg: cfg, http: &http.Client{Timeout: 20 * time.Second}}
}

func (r *Rails) CoinbaseSession(ctx context.Context, order Order, clientIP string) (Session, error) {
	if !r.cfg.CoinbaseReady() {
		return Session{}, ErrRailInactive
	}
	if r.cfg.Sandbox {
		return Session{
			Provider: "coinbase", OrderID: order.ID, Token: "sandbox-coinbase-" + order.ID,
			WidgetURL: "", Sandbox: true, PayTo: order.PayTo, AmountUSDC: formatUSDC(order.PayUSDCMicros),
		}, nil
	}
	bearer, err := r.coinbaseBearer("POST", "api.developer.coinbase.com", "/onramp/v1/token")
	if err != nil {
		return Session{}, err
	}
	body, _ := json.Marshal(map[string]any{
		"addresses": []map[string]any{{"address": order.PayTo, "blockchains": []string{"base"}}},
		"assets":    []string{"USDC"},
		"clientIp":  clientIP,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.developer.coinbase.com/onramp/v1/token", bytes.NewReader(body))
	if err != nil {
		return Session{}, err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	res, err := r.http.Do(req)
	if err != nil {
		return Session{}, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode/100 != 2 {
		return Session{}, fmt.Errorf("coinbase session: HTTP %d: %s", res.StatusCode, bytes.TrimSpace(raw))
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Token == "" {
		return Session{}, fmt.Errorf("coinbase session: unreadable response")
	}
	widget := "https://pay.coinbase.com/buy/select-asset?sessionToken=" + url.QueryEscape(out.Token) +
		"&defaultAsset=USDC&defaultNetwork=base&presetCryptoAmount=" + url.QueryEscape(formatUSDC(order.PayUSDCMicros))
	return Session{Provider: "coinbase", OrderID: order.ID, Token: out.Token, WidgetURL: widget, PayTo: order.PayTo, AmountUSDC: formatUSDC(order.PayUSDCMicros)}, nil
}

func (r *Rails) StripeSession(ctx context.Context, order Order, clientIP string) (Session, error) {
	if !r.cfg.StripeReady() {
		return Session{}, ErrRailInactive
	}
	if r.cfg.Sandbox {
		return Session{
			Provider: "stripe", OrderID: order.ID, ClientSecret: "sandbox-stripe-" + order.ID,
			Sandbox: true, PayTo: order.PayTo, AmountUSDC: formatUSDC(order.PayUSDCMicros),
		}, nil
	}
	form := url.Values{}
	form.Set("wallet_addresses[base]", order.PayTo)
	form.Set("wallet_addresses[ethereum]", order.PayTo)
	form.Set("destination_currency", "usdc")
	form.Add("destination_currencies[]", "usdc")
	form.Add("destination_networks[]", "base")
	form.Set("destination_network", "base")
	form.Set("source_currency", "usd")
	form.Set("source_amount", formatUSD(order.USDCents))
	form.Set("lock_wallet_address", "true")
	if clientIP != "" {
		form.Set("customer_ip_address", clientIP)
	}
	form.Set("metadata[order_id]", order.ID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.stripe.com/v1/crypto/onramp_sessions", strings.NewReader(form.Encode()))
	if err != nil {
		return Session{}, err
	}
	req.Header.Set("Authorization", "Bearer "+r.cfg.StripeSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := r.http.Do(req)
	if err != nil {
		return Session{}, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode/100 != 2 {
		return Session{}, fmt.Errorf("stripe session: HTTP %d: %s", res.StatusCode, bytes.TrimSpace(raw))
	}
	var out struct {
		ID           string `json:"id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ClientSecret == "" {
		return Session{}, fmt.Errorf("stripe session: unreadable response")
	}
	return Session{Provider: "stripe", OrderID: order.ID, ClientSecret: out.ClientSecret, Token: out.ID, PayTo: order.PayTo, AmountUSDC: formatUSDC(order.PayUSDCMicros)}, nil
}

func (r *Rails) coinbaseBearer(method, host, path string) (string, error) {
	if r.cfg.CoinbaseBearer != "" {
		return r.cfg.CoinbaseBearer, nil
	}
	return mintCoinbaseJWT(r.cfg.CoinbaseKeyName, r.cfg.CoinbaseKeySecret, method, host, path)
}

func mintCoinbaseJWT(name, secret, method, host, path string) (string, error) {
	key, err := decodeEd25519(secret)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	now := time.Now().Unix()
	header, _ := json.Marshal(map[string]any{"alg": "EdDSA", "kid": name, "nonce": fmt.Sprintf("%x", nonce), "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"sub": name, "iss": "cdp", "aud": []string{"cdp_service"},
		"nbf": now, "exp": now + 120,
		"uri": method + " " + host + path,
	})
	unsigned := b64(header) + "." + b64(claims)
	sig := ed25519.Sign(key, []byte(unsigned))
	return unsigned + "." + b64(sig), nil
}

func decodeEd25519(secret string) (ed25519.PrivateKey, error) {
	secret = strings.TrimSpace(secret)
	raw, err := base64.StdEncoding.DecodeString(secret)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(secret)
	}
	if err != nil {
		return nil, fmt.Errorf("coinbase key secret: %w", err)
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(raw), nil
	default:
		return nil, fmt.Errorf("coinbase key secret: want a base64 Ed25519 seed or private key")
	}
}

func b64(b []byte) string {
	return strings.TrimRight(base64.URLEncoding.EncodeToString(b), "=")
}
