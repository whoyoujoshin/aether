package x402gateway

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// Config is the process configuration.
type Config struct {
	Listen       string
	DataDir      string
	PublicURL    string
	WebDir       string
	AllowPrivate bool
	MaxBody      int64
	AdminKey     string
	GatewayHost  string
	ConsoleHost  string
	AccountKeys  wallet.AccountKeys
	Pay          PayConfig
}

// Server is the gateway HTTP server.
type Server struct {
	cfg      Config
	pay      PayConfig
	store    *Store
	limit    *limiter
	pws      paywallCache
	metrics  metrics
	admin    string
	mux      *http.ServeMux
	upstream http.RoundTripper
	held     heldBudget
	facLimit *limiter
}

func NewServer(cfg Config, store *Store) *Server {
	if cfg.MaxBody <= 0 {
		cfg.MaxBody = defaultMaxBody
	}
	if cfg.Pay.Now == nil {
		cfg.Pay.Now = time.Now
	}
	if cfg.Pay.ChainID == "" {
		cfg.Pay.ChainID = "aether-1"
	}
	s := &Server{
		cfg:      cfg,
		pay:      cfg.Pay,
		store:    store,
		limit:    newLimiter(),
		pws:      paywallCache{items: map[string]cachedPaywall{}},
		mux:      http.NewServeMux(),
		upstream: upstreamTransport(cfg.AllowPrivate),
		held:     heldBudget{max: maxHeldBytes},
		facLimit: newLimiter(),
	}
	if cfg.AdminKey != "" {
		s.admin = hashKey(cfg.AdminKey)
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler { return s.isolateHosts(s.mux) }

func (s *Server) routes() {
	s.mux.HandleFunc("/healthz", s.handleHealth)
	s.mux.HandleFunc("/api/config", s.withCORS(s.handleConfig))
	s.mux.HandleFunc("/api/catalog", s.withCORS(s.handleCatalog))
	s.mux.HandleFunc("/openapi.json", s.withCORS(s.handleOpenAPI))
	s.mux.HandleFunc("/api/openapi.json", s.withCORS(s.handleOpenAPI))
	s.mux.HandleFunc("/mcp/catalog.json", s.withCORS(s.handleMCPCatalog))
	s.mux.HandleFunc("/api/v1/accounts", s.withCORS(s.handleAccounts))
	s.mux.HandleFunc("/api/v1/auth/challenge", s.withCORS(s.handleChallenge))
	s.mux.HandleFunc("/api/v1/auth/verify", s.withCORS(s.handleVerify))
	s.mux.HandleFunc("/api/v1/auth/bind-base", s.withCORS(s.auth(s.handleBindBase)))
	s.mux.HandleFunc("/api/v1/me", s.withCORS(s.auth(s.handleMe)))
	s.mux.HandleFunc("/api/v1/keys/rotate", s.withCORS(s.auth(s.handleRotate)))
	s.mux.HandleFunc("/api/v1/endpoints", s.withCORS(s.auth(s.handleEndpoints)))
	s.mux.HandleFunc("/api/v1/endpoints/", s.withCORS(s.auth(s.handleEndpointItem)))
	s.mux.Handle("/g/", isolateGateway(http.HandlerFunc(s.handleGateway)))
	if s.cfg.AllowPrivate {
		s.mux.HandleFunc("/_demo/echo", s.handleDemoEcho)
	}
	if s.cfg.WebDir != "" {
		fs := http.FileServer(http.Dir(s.cfg.WebDir))
		s.mux.Handle("/", spaFallback(s.cfg.WebDir, fs))
	} else {
		s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"service": "aether-x402-gateway",
				"catalog": "/api/catalog",
				"openapi": "/openapi.json",
				"mcp":     "/mcp/catalog.json",
				"healthz": "/healthz",
			})
		})
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dryRun": s.pay.DryRun, "chainId": s.pay.ChainID})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"chainId":     s.pay.ChainID,
		"publicUrl":   s.cfg.PublicURL,
		"gatewayHost": s.cfg.GatewayHost,
		"consoleHost": s.cfg.ConsoleHost,
		"dryRun":      s.pay.DryRun,
	})
}

func (s *Server) MetricsHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", s.handleMetrics)
	return mux
}

func (s *Server) StartJanitor(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				s.limit.Prune(15 * time.Minute)
				s.facLimit.Prune(15 * time.Minute)
				_ = s.store.Prune(now, callRetention)
			}
		}
	}()
}

func (s *Server) consoleOrigin(r *http.Request) string {
	if s.cfg.ConsoleHost != "" {
		return s.cfg.ConsoleHost
	}
	return r.Host
}

func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.catalog())
}

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.openAPI())
}

func (s *Server) handleMCPCatalog(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mcpCatalog())
}

func (s *Server) handleDemoEcho(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"method": r.Method,
		"path":   r.URL.Path,
		"payer":  r.Header.Get(headerPayer),
		"tx":     r.Header.Get(headerPaymentTx),
	})
}

type ctxAccount struct {
	Account
	Admin bool
}

func (s *Server) auth(next func(http.ResponseWriter, *http.Request, ctxAccount)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		acc, admin, err := s.authenticate(r)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r, ctxAccount{Account: acc, Admin: admin})
	}
}

func (s *Server) authenticate(r *http.Request) (Account, bool, error) {
	h := r.Header.Get("Authorization")
	token := strings.TrimPrefix(h, "Bearer ")
	if token == "" || token == h {
		token = r.Header.Get("X-Api-Key")
	}
	if token == "" {
		return Account{}, false, errors.New("missing token")
	}
	sum := hashKey(token)
	if s.admin != "" && sum == s.admin {
		return Account{ID: "admin"}, true, nil
	}
	if acc, err := s.store.AccountByKeyHash(sum); err == nil {
		return acc, false, nil
	}
	if acc, err := s.store.AccountBySessionHash(sum, time.Now()); err == nil {
		return acc, false, nil
	}
	return Account{}, false, errors.New("unauthorized")
}

func (s *Server) handleAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "create an account by signing a challenge at /api/v1/auth/verify"})
}

func (s *Server) handleChallenge(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var in struct {
		Address string `json:"address"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if _, err := sdk.AccAddressFromBech32(in.Address); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "address must be aether1..."})
		return
	}
	if !s.limit.Allow("challenge:"+callerIP(r), 10) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limited"})
		return
	}
	nonce, err := randomToken(16)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "rng"})
		return
	}
	until := time.Now().Add(5 * time.Minute).UTC().Truncate(time.Second)
	if err := s.store.PutChallenge(nonce, in.Address, until); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"address":   in.Address,
		"nonce":     nonce,
		"message":   ChallengeMessage(s.consoleOrigin(r), s.pay.ChainID, in.Address, nonce, until.UTC().Format(time.RFC3339)),
		"expiresAt": until.UTC().Format(time.RFC3339),
		"origin":    s.consoleOrigin(r),
		"chainId":   s.pay.ChainID,
	})
}

// ChallengeMessage is the bytes an account signs to prove it holds the
// payout key. The console origin, chain ID and expiry are bound in so a
// signature for one gateway cannot be replayed at another.
func ChallengeMessage(origin, chainID, address, nonce, expires string) string {
	return "aether-x402-gateway-auth\n" + origin + "\n" + chainID + "\n" + address + "\n" + nonce + "\n" + expires
}

func (s *Server) handleVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var in struct {
		Address   string `json:"address"`
		Nonce     string `json:"nonce"`
		PublicKey string `json:"publicKey"`
		Signature string `json:"signature"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if !s.limit.Allow("verify:"+callerIP(r), 10) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limited"})
		return
	}
	expires, err := s.store.TakeChallenge(in.Nonce, in.Address, time.Now())
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
		return
	}
	pubBytes, err := hex.DecodeString(strings.TrimPrefix(in.PublicKey, "0x"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "publicKey must be hex"})
		return
	}
	sig, err := hex.DecodeString(strings.TrimPrefix(in.Signature, "0x"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "signature must be hex"})
		return
	}
	pub := &mldsa.PubKey{Key: pubBytes}
	ok, err := wallet.SignsFor(r.Context(), s.cfg.AccountKeys, in.Address, pubBytes)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "could not read the account key"})
		return
	}
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "public key does not sign for this address"})
		return
	}
	if !pub.VerifySignature([]byte(ChallengeMessage(s.consoleOrigin(r), s.pay.ChainID, in.Address, in.Nonce, expires.Format(time.RFC3339))), sig) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "signature did not verify"})
		return
	}
	acc, err := s.store.AccountByPayTo(in.Address)
	if errors.Is(err, sql.ErrNoRows) {
		acc, _, err = s.store.CreateAccount(in.Address)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	plain, err := randomToken(24)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "rng"})
		return
	}
	token := "aethsess_" + plain
	if err := s.store.PutSession(acc.ID, hashKey(token), time.Now().Add(12*time.Hour)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	apiKey, err := s.store.RotateKey(acc.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": acc, "token": token, "apiKey": apiKey})
}

func BindBaseMessage(address, nonce, payToBase string) string {
	return "aether-x402-gateway-bind-base\n" + address + "\n" + nonce + "\n" + strings.ToLower(payToBase)
}

func (s *Server) handleBindBase(w http.ResponseWriter, r *http.Request, acc ctxAccount) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var in struct {
		Nonce     string `json:"nonce"`
		PublicKey string `json:"publicKey"`
		Signature string `json:"signature"`
		PayToBase string `json:"payToBase"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if !x402.ValidEVMAddress(in.PayToBase) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "payToBase must be a 0x address"})
		return
	}
	if _, err := s.store.TakeChallenge(in.Nonce, acc.PayToAETH, time.Now()); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
		return
	}
	pubBytes, err := hex.DecodeString(strings.TrimPrefix(in.PublicKey, "0x"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "publicKey must be hex"})
		return
	}
	sig, err := hex.DecodeString(strings.TrimPrefix(in.Signature, "0x"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "signature must be hex"})
		return
	}
	ok, err := wallet.SignsFor(r.Context(), s.cfg.AccountKeys, acc.PayToAETH, pubBytes)
	if err != nil || !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "public key does not sign for this address"})
		return
	}
	pub := &mldsa.PubKey{Key: pubBytes}
	if !pub.VerifySignature([]byte(BindBaseMessage(acc.PayToAETH, in.Nonce, in.PayToBase)), sig) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "signature did not verify"})
		return
	}
	if err := s.store.SetPayToBase(acc.ID, in.PayToBase); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"payToBase": in.PayToBase})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, acc ctxAccount) {
	writeJSON(w, http.StatusOK, map[string]any{"account": acc.Account, "admin": acc.Admin})
}

func (s *Server) handleRotate(w http.ResponseWriter, r *http.Request, acc ctxAccount) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	if acc.Admin {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "admin key is configured, not rotated here"})
		return
	}
	key, err := s.store.RotateKey(acc.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apiKey": key})
}

func (s *Server) handleEndpoints(w http.ResponseWriter, r *http.Request, acc ctxAccount) {
	switch r.Method {
	case http.MethodGet:
		id := acc.ID
		if acc.Admin {
			id = ""
		}
		eps, err := s.store.ListEndpoints(id)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		out := make([]Endpoint, 0, len(eps))
		for _, ep := range eps {
			ep.AuthValue = ""
			out = append(out, ep)
		}
		writeJSON(w, http.StatusOK, map[string]any{"endpoints": out})
	case http.MethodPost:
		if acc.Admin {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "create endpoints with a developer API key"})
			return
		}
		var in EndpointInput
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		ep, err := s.endpointFromInput(acc.Account, in, Endpoint{})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := s.store.InsertEndpoint(ep); err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "slug already registered"})
			return
		}
		ep.AuthValue = ""
		writeJSON(w, http.StatusCreated, ep)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET or POST"})
	}
}

func (s *Server) handleEndpointItem(w http.ResponseWriter, r *http.Request, acc ctxAccount) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/endpoints/")
	slug, action, _ := strings.Cut(rest, "/")
	ep, err := s.store.EndpointBySlug(slug)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown endpoint"})
		return
	}
	if !acc.Admin && ep.AccountID != acc.ID {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown endpoint"})
		return
	}
	switch action {
	case "":
		s.handleEndpointCRUD(w, r, ep, acc.Admin)
	case "pause":
		s.setStatus(w, r, ep, StatusPaused)
	case "resume":
		s.setStatus(w, r, ep, StatusActive)
	case "stats":
		window := r.URL.Query().Get("window")
		if window == "" {
			window = Window24h
		}
		st, err := s.store.Stats(ep.ID, window, time.Now())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, st)
	case "receipts", "calls":
		calls, err := s.store.RecentCalls(ep.ID, 50)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"calls": calls})
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) handleEndpointCRUD(w http.ResponseWriter, r *http.Request, ep Endpoint, admin bool) {
	switch r.Method {
	case http.MethodGet:
		ep.AuthValue = ""
		writeJSON(w, http.StatusOK, ep)
	case http.MethodPatch, http.MethodPut:
		var in EndpointInput
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		if admin && in.UpstreamURL != "" && in.UpstreamURL != ep.UpstreamURL {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "admin cannot change upstreamUrl"})
			return
		}
		acc, _ := s.store.AccountByID(ep.AccountID)
		updated, err := s.endpointFromInput(acc, in, ep)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := s.store.UpdateEndpoint(updated); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		updated.AuthValue = ""
		writeJSON(w, http.StatusOK, updated)
	case http.MethodDelete:
		if err := s.store.DeleteEndpoint(ep.ID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": ep.Slug})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET, PATCH or DELETE"})
	}
}

func (s *Server) setStatus(w http.ResponseWriter, r *http.Request, ep Endpoint, status string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	ep.Status = status
	ep.UpdatedAt = time.Now().UTC()
	if err := s.store.UpdateEndpoint(ep); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"slug": ep.Slug, "status": ep.Status})
}

func (s *Server) endpointFromInput(acc Account, in EndpointInput, existing Endpoint) (Endpoint, error) {
	ep := existing
	now := time.Now().UTC()
	if existing.ID == "" {
		id, err := randomToken(8)
		if err != nil {
			return Endpoint{}, err
		}
		ep.ID = id
		ep.AccountID = acc.ID
		ep.CreatedAt = now
		ep.Status = StatusActive
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return Endpoint{}, err
		}
		ep.InvoiceKey = key
		if in.Slug == "" {
			in.Slug = paywall.ServiceSlug(in.Title)
		}
		if !slugOK(in.Slug) {
			return Endpoint{}, fmt.Errorf("slug must be lowercase letters, digits and hyphens")
		}
		ep.Slug = in.Slug
	}
	if in.Title != "" {
		ep.Title = in.Title
	}
	if ep.Title == "" {
		return Endpoint{}, fmt.Errorf("title is required")
	}
	if in.Description != "" || existing.ID == "" {
		ep.Description = in.Description
	}
	if in.Kind != "" {
		ep.Kind = in.Kind
	}
	if ep.Kind == "" {
		ep.Kind = KindHTTP
	}
	if ep.Kind != KindHTTP && ep.Kind != KindMCP {
		return Endpoint{}, fmt.Errorf("kind must be http or mcp")
	}
	prevURL := ep.UpstreamURL
	if in.UpstreamURL != "" {
		ep.UpstreamURL = in.UpstreamURL
	}
	if _, err := CheckUpstreamURL(ep.UpstreamURL, s.cfg.AllowPrivate); err != nil {
		return Endpoint{}, err
	}
	if existing.ID != "" && in.UpstreamURL != "" && upstreamOrigin(prevURL) != upstreamOrigin(ep.UpstreamURL) && in.AuthValue == "" {
		ep.AuthValue = ""
	}
	if len(in.Methods) > 0 {
		ep.Methods = normalizeMethods(in.Methods)
	}
	if len(ep.Methods) == 0 {
		ep.Methods = []string{http.MethodGet, http.MethodPost}
	}
	if acc.PayToAETH == "" {
		return Endpoint{}, fmt.Errorf("account has no verified payout address")
	}
	if in.PayToAETH != "" && in.PayToAETH != acc.PayToAETH {
		return Endpoint{}, fmt.Errorf("payToAeth must be the account's verified address")
	}
	ep.PayToAETH = acc.PayToAETH
	if in.PayToBase != "" && (acc.PayToBase == "" || !x402.SameEVMAddress(in.PayToBase, acc.PayToBase)) {
		return Endpoint{}, fmt.Errorf("payToBase must be bound with a signed bind-base request")
	}
	if existing.ID == "" {
		ep.PayToBase = acc.PayToBase
	} else if in.PayToBase != "" {
		ep.PayToBase = acc.PayToBase
	}
	if in.PriceUAETH != 0 || existing.ID == "" {
		ep.PriceUAETH = in.PriceUAETH
	}
	if in.PriceUSDC != "" {
		amt, err := paywall.ParseUSDC(in.PriceUSDC)
		if err != nil {
			return Endpoint{}, err
		}
		ep.PriceUSDC = amt.Int64()
	}
	if ep.PriceUAETH <= 0 && ep.PriceUSDC <= 0 {
		return Endpoint{}, fmt.Errorf("set a price in uaeth and/or USDC")
	}
	if ep.PriceUAETH > 0 {
		if _, err := sdk.AccAddressFromBech32(ep.PayToAETH); err != nil {
			return Endpoint{}, fmt.Errorf("payToAeth must be an aether1 address when charging AETH")
		}
	}
	if ep.PriceUSDC > 0 {
		if acc.PayToBase == "" || !x402.ValidEVMAddress(acc.PayToBase) {
			return Endpoint{}, fmt.Errorf("bind a Base payout address with a signed bind-base request before charging USDC")
		}
		ep.PayToBase = acc.PayToBase
	}
	if in.AuthHeader != "" || existing.ID == "" {
		ep.AuthHeader = in.AuthHeader
	}
	if in.AuthValue != "" {
		ep.AuthValue = in.AuthValue
	}
	if in.TimeoutMS > 0 {
		ep.TimeoutMS = in.TimeoutMS
	}
	if ep.TimeoutMS <= 0 {
		ep.TimeoutMS = int(defaultTimeout / time.Millisecond)
	}
	if ep.TimeoutMS > maxTimeoutMS {
		return Endpoint{}, fmt.Errorf("timeoutMs must be at most %d", maxTimeoutMS)
	}
	if in.RateLimit > 0 {
		ep.RateLimit = in.RateLimit
	}
	if ep.RateLimit <= 0 {
		ep.RateLimit = defaultRate
	}
	if ep.RateLimit > maxRateLimit {
		return Endpoint{}, fmt.Errorf("rateLimit must be at most %d", maxRateLimit)
	}
	ep.UpdatedAt = now
	ep.AuthSet = ep.AuthHeader != "" && ep.AuthValue != ""
	return ep, nil
}

func normalizeMethods(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range in {
		m = strings.ToUpper(strings.TrimSpace(m))
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out
}

func (s *Server) handleGateway(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	s.metrics.requests.Add(1)
	rest := strings.TrimPrefix(r.URL.Path, "/g/")
	slug, pathRest, _ := strings.Cut(rest, "/")
	if slug == "" {
		http.NotFound(w, r)
		return
	}
	ep, err := s.store.EndpointBySlug(slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	rec := &statusCapture{ResponseWriter: w, status: http.StatusOK}
	defer func() {
		paid := rec.status > 0 && rec.status < 400 && (r.Header.Get(paywall.HeaderPaymentSignature) != "" || r.Header.Get(paywall.HeaderPayment) != "")
		payer, tx := paywall.Settlement(rec.Header())
		rail, amount := "", ""
		if paid {
			rail = RailAETH
			amount = fmt.Sprintf("%d", ep.PriceUAETH)
			if ep.PriceUAETH == 0 || strings.HasPrefix(strings.ToLower(payer), "0x") {
				rail = RailBase
				amount = fmt.Sprintf("%d", ep.PriceUSDC)
			}
			s.metrics.paid.Add(1)
		}
		if rec.status == http.StatusPaymentRequired {
			s.metrics.challenges.Add(1)
		}
		if rec.status == http.StatusTooManyRequests {
			s.metrics.rejected.Add(1)
		}
		if rec.status >= 500 {
			s.metrics.upstream.Add(1)
		}
		if rec.status == http.StatusPaymentRequired || rec.status == http.StatusTooManyRequests {
			return
		}
		path := "/" + pathRest
		if len(path) > callPathMax {
			path = path[:callPathMax]
		}
		_ = s.store.RecordCall(Call{
			EndpointID: ep.ID, Slug: ep.Slug, At: start.UTC(), Method: r.Method,
			Path: path, Status: rec.status, LatencyMS: time.Since(start).Milliseconds(),
			Paid: paid, Rail: rail, Payer: payer, TxHash: tx, Amount: amount,
		})
	}()

	if ep.Status != StatusActive {
		s.metrics.rejected.Add(1)
		http.Error(rec, "endpoint paused", http.StatusServiceUnavailable)
		return
	}
	if !methodAllowed(ep, r.Method) {
		s.metrics.rejected.Add(1)
		http.Error(rec, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	paidReq := r.Header.Get(paywall.HeaderPaymentSignature) != "" || r.Header.Get(paywall.HeaderPayment) != ""
	bucket := "unpaid:"
	limit := 30
	if paidReq {
		bucket = "paid:"
		limit = ep.RateLimit
	}
	if !s.limit.Allow(bucket+ep.ID+":"+callerIP(r), limit) {
		http.Error(rec, "rate limited", http.StatusTooManyRequests)
		return
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path = "/" + pathRest
	if r2.URL.Path == "//" {
		r2.URL.Path = "/"
	}
	r2.Header.Del(headerPayer)
	r2.Header.Del(headerPaymentTx)

	proxy := s.proxyTo(ep)
	paid := s.paidHandler(ep, withPayerHeaders(proxy))
	limitBody(s.cfg.MaxBody, stripClientPayment(paid)).ServeHTTP(rec, r2)
}

type statusCapture struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *statusCapture) WriteHeader(code int) {
	if code >= 100 && code < 200 {
		s.ResponseWriter.WriteHeader(code)
		return
	}
	if !s.wrote {
		s.status = code
		s.wrote = true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusCapture) Write(b []byte) (int, error) {
	if !s.wrote {
		s.status = http.StatusOK
		s.wrote = true
	}
	return s.ResponseWriter.Write(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func (s *Server) withCORS(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Api-Key, PAYMENT-SIGNATURE, X-PAYMENT")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

type notFoundInterceptor struct {
	http.ResponseWriter
	notFound bool
}

func (w *notFoundInterceptor) WriteHeader(status int) {
	if status == http.StatusNotFound {
		w.notFound = true
		h := w.ResponseWriter.Header()
		h.Del("Content-Type")
		h.Del("X-Content-Type-Options")
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *notFoundInterceptor) Write(b []byte) (int, error) {
	if w.notFound {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

func spaFallback(staticDir string, fileServer http.Handler) http.Handler {
	indexPath := filepath.Join(staticDir, "index.html")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nfw := &notFoundInterceptor{ResponseWriter: w}
		fileServer.ServeHTTP(nfw, r)
		if !nfw.notFound {
			return
		}
		if path.Ext(r.URL.Path) != "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, indexPath)
	})
}

// SeedDemo registers a demo account and echo endpoint for local dry-run.
func (s *Server) SeedDemo(listen string) (apiKey string, err error) {
	payTo := sdk.AccAddress("gateway_demo_payto___").String()
	acc, key, err := s.store.CreateAccount(payTo)
	if err != nil {
		return "", err
	}
	if err := s.store.SetPayToBase(acc.ID, "0x209693Bc6afc0C5328bA36FaF03C514EF312287C"); err != nil {
		return "", err
	}
	acc.PayToBase = "0x209693Bc6afc0C5328bA36FaF03C514EF312287C"
	in := EndpointInput{
		Slug:        "demo-echo",
		Title:       "Demo echo",
		Description: "Local dry-run echo upstream",
		Kind:        KindHTTP,
		UpstreamURL: "http://" + listen + "/_demo/echo",
		Methods:     []string{"GET", "POST"},
		PayToAETH:   payTo,
		PriceUAETH:  1000,
		PriceUSDC:   "0.001",
		PayToBase:   "0x209693Bc6afc0C5328bA36FaF03C514EF312287C",
	}
	ep, err := s.endpointFromInput(acc, in, Endpoint{})
	if err != nil {
		return "", err
	}
	if err := s.store.InsertEndpoint(ep); err != nil {
		return "", err
	}
	log.Printf("x402gateway: demo endpoint /g/demo-echo/ API key %s", key)
	return key, nil
}
