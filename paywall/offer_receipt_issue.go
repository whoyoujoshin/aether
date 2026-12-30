package paywall

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/whoyoujoshin/aether/x402"
)

type offerAccept struct {
	scheme, network, asset, payTo, amount string
}

func (p *Paywall) offerReceiptOn() bool {
	return p.cfg.OfferReceipts != nil && p.cfg.OfferReceipts.Key != nil
}

func (p *Paywall) signedOffers(r *http.Request, accepts []offerAccept, validUntil int64) []JWSArtifact {
	if !p.offerReceiptOn() {
		return nil
	}
	out := make([]JWSArtifact, 0, len(accepts))
	resource := p.resourceURL(r)
	for i, a := range accepts {
		art, err := SignOffer(p.cfg.OfferReceipts, OfferPayload{
			Version: offerReceiptVersion, ResourceURL: resource, Scheme: a.scheme,
			Network: CAIP2Network(a.network), Asset: a.asset, PayTo: a.payTo,
			Amount: a.amount, ValidUntil: validUntil, Answer: p.cfg.Promise,
		}, i)
		if err != nil {
			return nil
		}
		out = append(out, art)
	}
	return out
}

func offerReceiptExtension(offers []JWSArtifact, receipt *JWSArtifact) map[string]any {
	info := OfferReceiptInfo{Offers: offers, Receipt: receipt}
	return map[string]any{OfferReceiptExtension: OfferReceiptExtensionObject{Info: info}}
}

func mergeExtensions(base map[string]any, extra map[string]any) map[string]any {
	if len(extra) == 0 {
		return base
	}
	if base == nil {
		base = map[string]any{}
	}
	for k, v := range extra {
		base[k] = v
	}
	return base
}

func (p *Paywall) attachOfferReceipt(h http.Header, r *http.Request, paid paidRequest, status int) {
	if !p.offerReceiptOn() || status >= 400 {
		return
	}
	payload := OfferReceiptPayload{
		Version: offerReceiptVersion, Network: CAIP2Network(p.cfg.Network),
		ResourceURL: p.resourceURL(r), Payer: paid.payer, IssuedAt: p.cfg.Now().Unix(),
	}
	if paid.network != "" {
		payload.Network = paid.network
	} else if paid.scheme == x402.SchemeExact {
		payload.Network = p.exactNetwork()
	}
	if p.cfg.OfferReceipts.includeTx() {
		payload.Transaction = paid.payment
	}
	art, err := SignOfferReceipt(p.cfg.OfferReceipts, payload)
	if err != nil {
		return
	}
	ext := offerReceiptExtension(nil, &art)
	rewriteSettlementExtensions(h, HeaderPaymentResponse, ext)
	rewriteSettlementExtensions(h, HeaderPaymentResponseV2, ext)
	if auth := p.offerReceiptAuthorization(); auth != "" {
		h.Set(HeaderOfferReceiptKey, auth)
	}
}

func rewriteSettlementExtensions(h http.Header, name string, ext map[string]any) {
	raw := h.Get(name)
	if raw == "" {
		return
	}
	var obj map[string]any
	if err := DecodeHeader(raw, &obj); err != nil {
		return
	}
	existing, _ := obj["extensions"].(map[string]any)
	obj["extensions"] = mergeExtensions(existing, ext)
	enc, err := EncodeHeader(obj)
	if err != nil {
		return
	}
	h.Set(name, enc)
}

func (p *Paywall) offerReceiptAuthorization() string {
	c := p.cfg.OfferReceipts
	if c == nil {
		return ""
	}
	if c.Authorization != nil {
		if c.Authorization.Expires <= p.cfg.Now().Unix() {
			return ""
		}
		h, err := EncodeHeader(c.Authorization)
		if err != nil {
			return ""
		}
		return h
	}
	if c.Authorize == nil {
		return ""
	}
	exp := p.cfg.Now().Add(365 * 24 * time.Hour).Unix()
	a, err := NewOfferReceiptAuthorization(p.cfg.PayTo, c.Key.Public(), c.kid(), exp, c.Authorize)
	if err != nil {
		return ""
	}
	h, err := EncodeHeader(a)
	if err != nil {
		return ""
	}
	return h
}

func checkOfferReceiptConfig(c *OfferReceiptConfig) error {
	if c.Key == nil {
		return errOfferReceiptKey
	}
	_, err := SignOfferReceipt(c, OfferReceiptPayload{
		Version: 1, Network: "cosmos:aether-1", ResourceURL: "https://example.invalid/",
		Payer: "aether1probe", IssuedAt: 1,
	})
	return err
}

var errOfferReceiptKey = errString("offer-receipts need an ML-DSA-65 key")

type errString string

func (e errString) Error() string { return string(e) }

// DecodeOfferReceiptArtifact reads a JWS artifact object.
func DecodeOfferReceiptArtifact(raw []byte) (*JWSArtifact, error) {
	var a JWSArtifact
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if a.Format != "jws" || a.Signature == "" {
		return nil, errString("offer-receipt: not a JWS artifact")
	}
	return &a, nil
}
