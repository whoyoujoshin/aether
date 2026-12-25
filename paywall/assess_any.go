package paywall

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/whoyoujoshin/aether/crypto/mldsa65"
	"github.com/whoyoujoshin/aether/wallet"
)

// ArtifactReport is what receiptcheck prints for either receipt format.
// Aether ML-DSA-44 reports keep the ReceiptReport fields; Format and Alg
// name which artifact was checked.
type ArtifactReport struct {
	ReceiptReport
	Format      string `json:"format,omitempty"`
	Alg         string `json:"alg,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Kid         string `json:"kid,omitempty"`
	ResourceURL string `json:"resourceUrl,omitempty"`
	IssuedAt    int64  `json:"issuedAt,omitempty"`
	Authorized  string `json:"authorized,omitempty"`
}

// AssessOptions control offline verification of either format.
type AssessOptions struct {
	Keys          wallet.AccountKeys
	Pub           *mldsa65.PublicKey
	Authorization *OfferReceiptAuthorization
	PayTo         string
	Now           int64
}

// AssessAnyBytes verifies an Aether ML-DSA-44 receipt or a standard
// x402 ML-DSA-65 offer-receipt (artifact, JWS, settlement, or 402).
func AssessAnyBytes(ctx context.Context, raw []byte, opt AssessOptions) ArtifactReport {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ArtifactReport{ReceiptReport: ReceiptReport{Problem: "receipt: empty"}}
	}
	if looksLikeJWS(string(raw)) {
		return assessJWS(string(raw), opt, "")
	}
	if raw[0] != '{' {
		if decoded, err := decodeFlexible(string(raw)); err == nil {
			return AssessAnyBytes(ctx, decoded, opt)
		}
		return ArtifactReport{ReceiptReport: AssessReceiptBytes(ctx, opt.Keys, raw)}
	}

	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return ArtifactReport{ReceiptReport: ReceiptReport{Problem: "receipt: " + err.Error()}}
	}
	if _, ok := probe["format"]; ok {
		return assessArtifactJSON(raw, opt)
	}
	if ext, ok := probe["extensions"]; ok {
		if rep, found := assessExtensions(ext, opt); found {
			return rep
		}
	}
	if _, ok := probe["signature"]; ok {
		if _, hasPayTo := probe["payTo"]; hasPayTo {
			rep := AssessReceiptBytes(ctx, opt.Keys, raw)
			return ArtifactReport{ReceiptReport: rep, Format: "aether-mldsa44", Alg: "ML-DSA-44", Kind: "receipt", Authorized: aetherAuthorized(rep)}
		}
	}
	if _, ok := probe["x402Version"]; ok {
		if _, hasPayTo := probe["payTo"]; hasPayTo {
			rep := AssessReceiptBytes(ctx, opt.Keys, raw)
			return ArtifactReport{ReceiptReport: rep, Format: "aether-mldsa44", Alg: "ML-DSA-44", Kind: "receipt", Authorized: aetherAuthorized(rep)}
		}
	}
	rep := AssessReceiptBytes(ctx, opt.Keys, raw)
	if rep.Valid || strings.Contains(rep.Problem, "receipt:") {
		return ArtifactReport{ReceiptReport: rep, Format: "aether-mldsa44", Alg: "ML-DSA-44", Kind: "receipt", Authorized: aetherAuthorized(rep)}
	}
	return ArtifactReport{ReceiptReport: ReceiptReport{Problem: "receipt: unrecognized format"}}
}

func aetherAuthorized(rep ReceiptReport) string {
	if !rep.Valid {
		return ""
	}
	return "payee-address"
}

func looksLikeJWS(s string) bool {
	if strings.HasPrefix(s, "{") || strings.Count(s, ".") != 2 {
		return false
	}
	parts := strings.Split(s, ".")
	if parts[0] == "" || parts[1] == "" || parts[2] == "" || strings.ContainsAny(s, " \n\t{}") {
		return false
	}
	for _, p := range parts {
		if _, err := base64.RawURLEncoding.DecodeString(p); err != nil {
			return false
		}
	}
	return true
}

func decodeFlexible(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(s)
}

func assessArtifactJSON(raw []byte, opt AssessOptions) ArtifactReport {
	art, err := DecodeOfferReceiptArtifact(raw)
	if err != nil {
		return ArtifactReport{ReceiptReport: ReceiptReport{Problem: err.Error()}, Format: "x402-offer-receipt"}
	}
	return assessJWS(art.Signature, opt, artifactKind(art.Signature))
}

func artifactKind(compact string) string {
	p, err := ParseOfferReceiptJWS(compact)
	if err != nil {
		return ""
	}
	if _, ok := p.Payload["payTo"]; ok {
		return "offer"
	}
	if _, ok := p.Payload["issuedAt"]; ok {
		return "receipt"
	}
	return ""
}

func assessExtensions(extRaw json.RawMessage, opt AssessOptions) (ArtifactReport, bool) {
	var ext map[string]json.RawMessage
	if err := json.Unmarshal(extRaw, &ext); err != nil {
		return ArtifactReport{}, false
	}
	or, ok := ext[OfferReceiptExtension]
	if !ok {
		return ArtifactReport{}, false
	}
	var wrap struct {
		Info OfferReceiptInfo `json:"info"`
	}
	if err := json.Unmarshal(or, &wrap); err != nil {
		// also accept the info object directly
		if err := json.Unmarshal(or, &wrap.Info); err != nil {
			return ArtifactReport{ReceiptReport: ReceiptReport{Problem: "offer-receipt: " + err.Error()}, Format: "x402-offer-receipt"}, true
		}
	}
	if wrap.Info.Receipt != nil {
		return assessJWS(wrap.Info.Receipt.Signature, opt, "receipt"), true
	}
	if len(wrap.Info.Offers) > 0 {
		return assessJWS(wrap.Info.Offers[0].Signature, opt, "offer"), true
	}
	return ArtifactReport{ReceiptReport: ReceiptReport{Problem: "offer-receipt: no offer or receipt"}, Format: "x402-offer-receipt"}, true
}

func assessJWS(compact string, opt AssessOptions, kind string) ArtifactReport {
	out := ArtifactReport{Format: "x402-offer-receipt", Alg: mldsa65.Alg, Kind: kind}
	if kind == "" {
		kind = artifactKind(compact)
		out.Kind = kind
	}
	var (
		parsed *ParsedJWS
		err    error
	)
	switch kind {
	case "offer":
		var offer OfferPayload
		parsed, offer, err = VerifyOffer(compact, opt.Pub)
		if err == nil {
			out.Valid = true
			out.Network, out.PayTo, out.Scheme, out.Amount = offer.Network, offer.PayTo, offer.Scheme, offer.Amount
			out.ResourceURL = offer.ResourceURL
			out.Kid = parsed.Kid
			out.Notes = append(out.Notes, "a signed offer commits the seller to these payment terms; it is not a receipt")
		}
	default:
		var rec OfferReceiptPayload
		parsed, rec, err = VerifyOfferReceipt(compact, opt.Pub)
		out.Kind = "receipt"
		if err == nil {
			out.Valid = true
			out.Network, out.Payer, out.Payment = rec.Network, rec.Payer, rec.Transaction
			out.ResourceURL, out.IssuedAt, out.At = rec.ResourceURL, rec.IssuedAt, rec.IssuedAt
			out.Kid = parsed.Kid
			out.Notes = append(out.Notes, "an x402 receipt is privacy-minimal: it names the payer, resource and time; amount and HTTP status are not in the signed payload")
			if rec.Transaction == "" {
				out.Notes = append(out.Notes, "transaction omitted: look the payment up separately if you need the hash")
			}
		}
	}
	if err != nil {
		out.Problem = err.Error()
		return out
	}
	out.Authorized = "signature-only"
	out.Notes = append(out.Notes, "jwk proves the signing key; it does not prove that key may sign for the resource")
	if opt.Authorization != nil {
		payTo := opt.PayTo
		if payTo == "" {
			payTo = out.PayTo
		}
		if err := CheckAuthorization(opt.Authorization, parsed, payTo, opt.Now); err != nil {
			out.Valid = false
			out.Problem = err.Error()
			out.Authorized = ""
			return out
		}
		if opt.Keys != nil {
			pub, err := decodePubKey(opt.Authorization.PayToPubKey)
			if err != nil {
				out.Valid = false
				out.Problem = err.Error()
				return out
			}
			ok, err := wallet.SignsFor(context.Background(), opt.Keys, opt.Authorization.PayTo, pub.Key)
			if err != nil || !ok {
				out.Valid = false
				out.Problem = "authorization: not signed by the payee's current key"
				return out
			}
		}
		out.Authorized = "payee-address"
		out.PayTo = opt.Authorization.PayTo
	}
	return out
}

// FormatArtifactReport is a human reading of either format.
func FormatArtifactReport(rep ArtifactReport) string {
	if rep.Format == "x402-offer-receipt" {
		var b strings.Builder
		if !rep.Valid {
			fmt.Fprintf(&b, "valid: no\nformat: %s\nproblem: %s\n", rep.Format, rep.Problem)
			return b.String()
		}
		fmt.Fprintf(&b, "valid: yes\nformat: %s\nalg: %s\nkind: %s\nkid: %s\nnetwork: %s\n",
			rep.Format, rep.Alg, rep.Kind, rep.Kid, rep.Network)
		if rep.Kind == "offer" {
			fmt.Fprintf(&b, "payTo: %s\nscheme: %s\namount: %s\nresourceUrl: %s\n",
				rep.PayTo, rep.Scheme, rep.Amount, rep.ResourceURL)
		} else {
			fmt.Fprintf(&b, "payer: %s\npayment: %s\nresourceUrl: %s\nissuedAt: %d\n",
				rep.Payer, rep.Payment, rep.ResourceURL, rep.IssuedAt)
		}
		if rep.Authorized != "" {
			fmt.Fprintf(&b, "authorized: %s\n", rep.Authorized)
		}
		for _, n := range rep.Notes {
			fmt.Fprintf(&b, "note: %s\n", n)
		}
		return b.String()
	}
	s := FormatReceiptReport(rep.ReceiptReport)
	if rep.Valid {
		s = "format: aether-mldsa44\nalg: ML-DSA-44\n" + s
	}
	return s
}
