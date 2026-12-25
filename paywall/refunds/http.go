package refunds

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Path is the buyer-facing refund endpoint.
const Path = "/x402/refund"

// ApprovePath is the operator endpoint that pays a queued refund.
const ApprovePath = "/x402/refund/approve"

const maxBody = 64 << 10

// Handler serves Path. A nil engine answers 404 so a seller that left
// refunds off keeps the previous behaviour of that URL.
func Handler(e *Engine) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e == nil {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, deny("method_not_allowed", "POST a signed receipt"))
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, deny(CodeInvalidReceipt, "could not read the request"))
			return
		}
		if len(raw) > maxBody {
			writeJSON(w, http.StatusRequestEntityTooLarge, deny(CodeInvalidReceipt, "receipt is too large"))
			return
		}
		receipt := extractReceipt(raw)
		res := e.Refund(r.Context(), receipt)
		writeJSON(w, statusFor(res), res)
	})
}

// ApproveHandler serves ApprovePath. token, if non-empty, must match
// the Authorization Bearer token.
func ApproveHandler(e *Engine, token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e == nil {
			http.NotFound(w, r)
			return
		}
		if token != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if got != token {
				writeJSON(w, http.StatusUnauthorized, deny("unauthorized", "operator token required"))
				return
			}
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, deny("method_not_allowed", "POST {\"receiptId\":\"...\"}"))
			return
		}
		var body struct {
			ReceiptID string `json:"receiptId"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil || body.ReceiptID == "" {
			writeJSON(w, http.StatusBadRequest, deny(CodeInvalidReceipt, `body must be {"receiptId":"..."}`))
			return
		}
		res := e.Approve(r.Context(), body.ReceiptID)
		writeJSON(w, statusFor(res), res)
	})
}

func extractReceipt(raw []byte) []byte {
	raw = trimSpace(raw)
	if len(raw) == 0 {
		return raw
	}
	if raw[0] != '{' {
		return raw
	}
	var wrap struct {
		Receipt json.RawMessage `json:"receipt"`
	}
	if err := json.Unmarshal(raw, &wrap); err == nil && len(wrap.Receipt) > 0 {
		inner := trimSpace(wrap.Receipt)
		if len(inner) > 0 && inner[0] == '"' {
			var s string
			if err := json.Unmarshal(inner, &s); err == nil {
				return []byte(s)
			}
		}
		return inner
	}
	return raw
}

func trimSpace(b []byte) []byte {
	i, j := 0, len(b)
	for i < j && (b[i] == ' ' || b[i] == '\n' || b[i] == '\r' || b[i] == '\t') {
		i++
	}
	for j > i && (b[j-1] == ' ' || b[j-1] == '\n' || b[j-1] == '\r' || b[j-1] == '\t') {
		j--
	}
	return b[i:j]
}

func statusFor(res Result) int {
	if res.OK {
		return http.StatusOK
	}
	switch res.Code {
	case CodeDisabled:
		return http.StatusNotFound
	case CodeRateLimit:
		return http.StatusTooManyRequests
	case CodeAlreadyRefunded, CodeBudget, CodeAmountCap:
		return http.StatusConflict
	case CodeUnavailable, CodePayout:
		return http.StatusServiceUnavailable
	case CodeWindowExpired, CodeNotFailed, CodePayeeMismatch, CodeBadSignature, CodePayment, CodeScheme, CodeNetworkMismatch:
		return http.StatusForbidden
	default:
		return http.StatusBadRequest
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
