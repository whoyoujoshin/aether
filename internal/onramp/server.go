package onramp

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Server is the HTTP API and optional static portal.
type Server struct {
	svc    *Service
	static string
	public string
}

func NewServer(svc *Service, staticDir, publicURL string) *Server {
	return &Server{svc: svc, static: staticDir, public: strings.TrimRight(publicURL, "/")}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/account", s.handleAccount)
	mux.HandleFunc("/api/quote", s.handleQuote)
	mux.HandleFunc("/api/orders", s.handleOrders)
	mux.HandleFunc("/api/orders/", s.handleOrder)
	mux.HandleFunc("/api/fund-link", s.handleFundLink)
	mux.HandleFunc("/api/onramp/coinbase/session", s.handleCoinbaseSession)
	mux.HandleFunc("/api/onramp/stripe/session", s.handleStripeSession)
	mux.HandleFunc("/api/onramp/coinbase/webhook", s.handleCoinbaseWebhook)
	mux.HandleFunc("/api/onramp/stripe/webhook", s.handleStripeWebhook)
	mux.HandleFunc("/api/sandbox/pay", s.handleSandboxPay)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	if s.static != "" {
		fs := http.FileServer(http.Dir(s.static))
		mux.Handle("/", spa(s.static, fs))
	}
	return withCORS(mux)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "use GET")
		return
	}
	st, err := s.svc.Status(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleAccount(w http.ResponseWriter, r *http.Request) {
	addr := strings.TrimSpace(r.URL.Query().Get("address"))
	if err := CheckAddress(addr); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	exists, err := s.svc.chain.AccountExists(r.Context(), addr)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"address": addr, "exists": exists, "will_open": !exists})
}

func (s *Server) handleQuote(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	var req struct {
		Address string  `json:"address"`
		USD     float64 `json:"usd"`
		Label   string  `json:"label"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	q, err := s.svc.QuoteUSD(r.Context(), req.Address, req.Label, req.USD)
	if err != nil {
		writeSvcErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, q)
}

func (s *Server) handleOrders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	var req struct {
		QuoteID string `json:"quote_id"`
		Rail    string `json:"rail"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	o, err := s.svc.CreateOrder(r.Context(), req.QuoteID, req.Rail)
	if err != nil {
		writeSvcErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, orderDTO(o))
}

func (s *Server) handleOrder(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/orders/")
	id, action, _ := strings.Cut(rest, "/")
	if id == "" {
		writeErr(w, http.StatusNotFound, "missing order id")
		return
	}
	switch {
	case action == "" && r.Method == http.MethodGet:
		o, err := s.svc.GetOrder(id)
		if err != nil {
			writeSvcErr(w, err)
			return
		}
		if o.State == StateQuoted {
			if detected, derr := s.svc.DetectPayment(r.Context(), id); derr == nil {
				o = detected
			}
		}
		writeJSON(w, http.StatusOK, orderDTO(o))
	case action == "base-tx" && r.Method == http.MethodPost:
		var req struct {
			TxHash string `json:"tx_hash"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		o, err := s.svc.SubmitBaseTx(r.Context(), id, req.TxHash)
		if err != nil {
			writeSvcErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, orderDTO(o))
	default:
		writeErr(w, http.StatusNotFound, "unknown order action")
	}
}

func (s *Server) handleFundLink(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "use GET or POST")
		return
	}
	addr := r.URL.Query().Get("address")
	usd := r.URL.Query().Get("usd")
	if usd == "" {
		usd = r.URL.Query().Get("amount")
	}
	label := r.URL.Query().Get("label")
	if r.Method == http.MethodPost {
		var req struct {
			Address string `json:"address"`
			USD     string `json:"usd"`
			Amount  string `json:"amount"`
			Label   string `json:"label"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		addr, label = req.Address, req.Label
		usd = req.USD
		if usd == "" {
			usd = req.Amount
		}
	}
	if err := CheckAddress(addr); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	host := s.public
	if host == "" {
		scheme := "https"
		if r.TLS == nil && (strings.HasPrefix(r.Host, "127.") || strings.HasPrefix(r.Host, "localhost")) {
			scheme = "http"
		}
		host = scheme + "://" + r.Host
	}
	q := "address=" + urlQuery(addr)
	if usd != "" {
		q += "&usd=" + urlQuery(usd)
	}
	if label != "" {
		q += "&label=" + urlQuery(label)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"url":     host + "/fund?" + q,
		"address": addr,
		"usd":     usd,
		"label":   label,
	})
}

func (s *Server) handleCoinbaseSession(w http.ResponseWriter, r *http.Request) {
	s.handleSession(w, r, "coinbase")
}

func (s *Server) handleStripeSession(w http.ResponseWriter, r *http.Request) {
	s.handleSession(w, r, "stripe")
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request, provider string) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	var req struct {
		OrderID string `json:"order_id"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	o, err := s.svc.GetOrder(req.OrderID)
	if err != nil {
		writeSvcErr(w, err)
		return
	}
	ip := clientIP(r)
	var sess Session
	if provider == "coinbase" {
		sess, err = s.svc.rails.CoinbaseSession(r.Context(), o, ip)
	} else {
		sess, err = s.svc.rails.StripeSession(r.Context(), o, ip)
	}
	if err != nil {
		writeSvcErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleCoinbaseWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	secret := ""
	if s.svc.rails != nil {
		secret = s.svc.rails.cfg.CoinbaseWebhookSec
	}
	if s.svc.sandbox && secret == "" {
		secret = "sandbox-coinbase-webhook"
	}
	sig := r.Header.Get("X-Webhook-Signature")
	if sig == "" {
		sig = r.Header.Get("X-Hook0-Signature")
	}
	if err := VerifyCoinbaseSignature(body, sig, r.Header, secret, time.Now()); err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var ev struct {
		ID             string            `json:"id"`
		Type           string            `json:"type"`
		EventType      string            `json:"eventType"`
		TransactionID  string            `json:"transactionId"`
		Status         string            `json:"status"`
		TxHash         string            `json:"txHash"`
		PartnerUserRef string            `json:"partnerUserRef"`
		Metadata       map[string]string `json:"metadata"`
	}
	_ = json.Unmarshal(body, &ev)
	eventID := ev.ID
	if eventID == "" {
		eventID = r.Header.Get("X-Event-Id")
	}
	if eventID != "" {
		_ = s.svc.store.ClaimWebhook("cb:" + eventID)
	}
	orderID := ev.PartnerUserRef
	if orderID == "" && ev.Metadata != nil {
		orderID = ev.Metadata["order_id"]
	}
	status := strings.ToLower(ev.Status)
	typ := ev.Type + ev.EventType
	if orderID != "" && (strings.Contains(strings.ToLower(typ), "success") || status == "success" || status == "completed") {
		if _, err := s.svc.MarkPaid(r.Context(), orderID, eventID, ev.TxHash); err != nil && !errors.Is(err, ErrOrderUnknown) {
			writeSvcErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	secret := ""
	if s.svc.rails != nil {
		secret = s.svc.rails.cfg.StripeWebhookSec
	}
	if s.svc.sandbox && secret == "" {
		secret = "sandbox-stripe-webhook"
	}
	if err := VerifyStripeSignature(body, r.Header.Get("Stripe-Signature"), secret, time.Now()); err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var ev struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			Object struct {
				ID                 string            `json:"id"`
				Status             string            `json:"status"`
				Metadata           map[string]string `json:"metadata"`
				TransactionDetails struct {
					TransactionID string `json:"transaction_id"`
				} `json:"transaction_details"`
			} `json:"object"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &ev)
	if ev.ID != "" {
		_ = s.svc.store.ClaimWebhook("st:" + ev.ID)
	}
	orderID := ""
	if ev.Data.Object.Metadata != nil {
		orderID = ev.Data.Object.Metadata["order_id"]
	}
	st := strings.ToLower(ev.Data.Object.Status)
	if orderID != "" && (st == "fulfillment_complete" || st == "completed" || strings.Contains(ev.Type, "fulfillment_complete")) {
		if _, err := s.svc.MarkPaid(r.Context(), orderID, ev.ID, ev.Data.Object.TransactionDetails.TransactionID); err != nil && !errors.Is(err, ErrOrderUnknown) {
			writeSvcErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSandboxPay(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	var req struct {
		OrderID string `json:"order_id"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	o, err := s.svc.SandboxPay(r.Context(), req.OrderID)
	if err != nil {
		writeSvcErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, orderDTO(o))
}

func orderDTO(o Order) map[string]any {
	return map[string]any{
		"id": o.ID, "quote_id": o.QuoteID, "address": o.Address, "label": o.Label,
		"rail": o.Rail, "state": o.State,
		"usd": formatUSD(o.USDCents), "usdc": formatUSDC(o.USDCMicros),
		"pay_usdc": formatUSDC(o.PayUSDCMicros), "pay_usdc_micros": o.PayUSDCMicros,
		"aeth": formatAETH(o.AETHUaeth), "aeth_uaeth": o.AETHUaeth,
		"price_usdc_per_aeth": o.Price, "fee_bps": o.FeeBps,
		"account_existed": o.AccountExisted, "opened_account": o.OpenedAccount,
		"open_tx": o.OpenTx, "aether_tx": o.AetherTx, "base_tx": o.BaseTx,
		"fail_reason": o.FailReason, "pay_to": o.PayTo,
		"quote_expires_at": o.QuoteExpiresAt, "created_at": o.CreatedAt, "updated_at": o.UpdatedAt,
		"explorer_tx": explorerTx(o.AetherTx), "basescan_tx": basescanTx(o.BaseTx),
		"steps": stepsFor(o),
	}
}

func stepsFor(o Order) []map[string]any {
	order := []string{StateQuoted, StatePaymentDetected, StateOpeningAccount, StateSendingAETH, StateCompleted}
	labels := map[string]string{
		StateQuoted: "Quote locked", StatePaymentDetected: "Payment verified",
		StateOpeningAccount: "Account opened", StateSendingAETH: "Sending AETH", StateCompleted: "AETH delivered",
	}
	rank := map[string]int{StateQuoted: 1, StatePaymentDetected: 2, StateOpeningAccount: 3, StateSendingAETH: 4, StateCompleted: 5}
	cur := rank[o.State]
	if o.AccountExisted && cur >= 2 {
		// Opening is a no-op when the account already exists.
	}
	var steps []map[string]any
	for _, st := range order {
		if st == StateOpeningAccount && o.AccountExisted && o.State != StateFailed {
			steps = append(steps, map[string]any{"id": st, "label": "Account already open", "done": cur >= 2, "current": false})
			continue
		}
		steps = append(steps, map[string]any{
			"id": st, "label": labels[st],
			"done":    cur > rank[st] || o.State == StateCompleted,
			"current": o.State == st,
		})
	}
	if o.State == StateFailed || o.State == StateRefundNeeded {
		steps = append(steps, map[string]any{"id": o.State, "label": strings.ReplaceAll(o.State, "_", " "), "done": false, "current": true})
	}
	return steps
}

func explorerTx(h string) string {
	if h == "" || strings.HasPrefix(h, "SANDBOX") {
		return ""
	}
	return "https://explorer.aethchain.org/tx/" + h
}

func basescanTx(h string) string {
	if h == "" || strings.HasPrefix(h, "0xsbx") || strings.Contains(h, "sbx") {
		return ""
	}
	if !strings.HasPrefix(h, "0x") {
		return ""
	}
	return "https://basescan.org/tx/" + h
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": msg}})
}

func writeSvcErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalidAddress), errors.Is(err, ErrInvalidAmount), errors.Is(err, ErrQuoteExpired), errors.Is(err, ErrPaymentMismatch):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrQuoteUnknown), errors.Is(err, ErrOrderUnknown):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrPaused), errors.Is(err, ErrCap), errors.Is(err, ErrRailInactive), errors.Is(err, ErrStalePrice):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrReplay):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrSandboxOnly), errors.Is(err, ErrBadSignature):
		writeErr(w, http.StatusForbidden, err.Error())
	default:
		writeErr(w, http.StatusBadGateway, err.Error())
	}
}

func readJSON(r *http.Request, out any) error {
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(out)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func urlQuery(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, " ", "+"), "&", "")
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Stripe-Signature, X-Webhook-Signature")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func spa(staticDir string, fileServer http.Handler) http.Handler {
	index := filepath.Join(staticDir, "index.html")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		nfw := &nf{ResponseWriter: w}
		fileServer.ServeHTTP(nfw, r)
		if !nfw.missing {
			return
		}
		if path.Ext(r.URL.Path) != "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, index)
	})
}

type nf struct {
	http.ResponseWriter
	missing bool
}

func (w *nf) WriteHeader(status int) {
	if status == http.StatusNotFound {
		w.missing = true
		w.ResponseWriter.Header().Del("Content-Type")
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *nf) Write(b []byte) (int, error) {
	if w.missing {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}
