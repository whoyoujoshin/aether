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
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/paywall/refunds"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// Config is the process configuration.
type Config struct {
	Listen        string
	DataDir       string
	PublicURL     string
	WebDir        string
	AllowPrivate  bool
	MaxBody       int64
	AdminKey      string
	GatewayHost   string
	ConsoleHost   string
	AccountKeys   wallet.AccountKeys
	Pay           PayConfig
	ClaimsDir     string
	MaxConcurrent int
	NodePing      func() error
	// Refunds, if set, serves POST /x402/refund. Nil leaves that path
	// unregistered, as before.
	Refunds *refunds.Engine
	// RefundAdminToken is the bearer token for POST /x402/refund/approve.
	// Empty uses the gateway admin key.
	RefundAdminToken string
	// Receipts, if set, signs paid AETH responses for endpoints whose
	// PayToAETH is ReceiptPayTo.
	Receipts     *paywall.ReceiptConfig
	ReceiptPayTo string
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
	inflight *gate
	healthMu sync.Mutex
	health   healthSnapshot
}

type healthSnapshot struct {
	code int
	body map[string]any
	at   time.Time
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
		inflight: newGate(cfg.MaxConcurrent),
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
	s.mux.HandleFunc("/discovery/resources", s.withCORS(s.handleDiscoveryResources))
	s.mux.HandleFunc("/discovery/search", s.withCORS(s.handleDiscoverySearch))
	s.mux.HandleFunc("/discovery/", http.NotFound)
	s.mux.HandleFunc("/api/v1/accounts", s.withCORS(s.handleAccounts))
	s.mux.HandleFunc("/api/v1/auth/challenge", s.withCORS(s.handleChallenge))
	s.mux.HandleFunc("/api/v1/auth/verify", s.withCORS(s.handleVerify))
	s.mux.HandleFunc("/api/v1/auth/bind-base", s.withCORS(s.auth(s.handleBindBase)))
	s.mux.HandleFunc("/api/v1/me", s.withCORS(s.auth(s.handleMe)))
	s.mux.HandleFunc("/api/v1/keys/rotate", s.withCORS(s.auth(s.handleRotate)))
	s.mux.HandleFunc("/api/v1/endpoints", s.withCORS(s.auth(s.handleEndpoints)))
	s.mux.HandleFunc("/api/v1/endpoints/", s.withCORS(s.auth(s.handleEndpointItem)))
	s.mux.Handle("/g/", isolateGateway(http.HandlerFunc(s.handleGateway)))
	if s.cfg.Refunds != nil {
		s.mux.Handle(refunds.Path, refunds.Handler(s.cfg.Refunds))
		token := s.cfg.RefundAdminToken
		if token == "" {
			token = s.cfg.AdminKey
		}
		s.mux.Handle(refunds.ApprovePath, refunds.ApproveHandler(s.cfg.Refunds, token))
	}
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
	code, body := s.healthResult()
	writeJSON(w, code, body)
}

func (s *Server) healthResult() (int, map[string]any) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	now := time.Now()
	if s.health.body != nil && now.Sub(s.health.at) < healthCacheTTL {
		return s.health.code, cloneMap(s.health.body)
	}
	out := map[string]any{"ok": true, "dryRun": s.pay.DryRun, "chainId": s.pay.ChainID}
	code := http.StatusOK
	if err := s.store.Ping(); err != nil {
		out["ok"] = false
		out["error"] = "store unreadable"
		code = http.StatusServiceUnavailable
	} else if s.cfg.ClaimsDir != "" {
		if err := probeDir(s.cfg.ClaimsDir); err != nil {
			out["ok"] = false
			out["error"] = "claims unwritable"
			code = http.StatusServiceUnavailable
		} else {
			out["claims"] = "durable"
		}
	}
	if code == http.StatusOK && s.cfg.NodePing != nil {
		if err := s.cfg.NodePing(); err != nil {
			out["ok"] = false
			out["error"] = "node unreachable"
			code = http.StatusServiceUnavailable
		}
	}
	s.health = healthSnapshot{code: code, body: out, at: now}
	return code, cloneMap(out)
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// ProbeDir writes, syncs and removes a file in dir.
func ProbeDir(dir string) error { return probeDir(dir) }

func probeDir(dir string) error {
	f, err := os.CreateTemp(dir, ".probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err := f.Write([]byte("ok")); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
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

func (s *Server) limitPublic(w http.ResponseWriter, r *http.Request) bool {
	if !s.limit.Allow("public:"+callerIP(r), publicRatePerMin) {
		w.Header().Set("Retry-After", "10")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limited"})
		return false
	}
	return true
}

func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	if !s.limitPublic(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, s.catalog())
}

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	if !s.limitPublic(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, s.openAPI())
}

func (s *Server) handleMCPCatalog(w http.ResponseWriter, r *http.Request) {
	if !s.limitPublic(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, s.mcpCatalog())
}

func (s *Server) handleDiscoveryResources(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "use GET"})
		return
	}
	if !s.limitPublic(w, r) {
		return
	}
	limit, offset, err := parseDiscoveryPage(r, false)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	items := filterDiscovery(s.discoveryItems(), r.URL.Query().Get("type"), r.URL.Query().Get("payTo"), r.URL.Query().Get("scheme"), r.URL.Query().Get("network"), "")
	page, lim, off, total := paginateDiscovery(items, limit, offset)
	var resp discoveryListResponse
	resp.X402Version = x402.Version
	resp.Items = page
	resp.Pagination.Limit = lim
	resp.Pagination.Offset = off
	resp.Pagination.Total = total
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDiscoverySearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "use GET"})
		return
	}
	if !s.limitPublic(w, r) {
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("query"))
	if query == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "query is required"})
		return
	}
	limit, offset, err := parseDiscoveryPage(r, true)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	items := filterDiscovery(s.discoveryItems(), r.URL.Query().Get("type"), r.URL.Query().Get("payTo"), r.URL.Query().Get("scheme"), r.URL.Query().Get("network"), query)
	page, lim, off, total := paginateDiscovery(items, limit, offset)
	out := map[string]any{
		"x402Version": x402.Version,
		"resources":   page,
		"pagination":  map[string]any{"limit": lim, "offset": off, "total": total},
	}
	writeJSON(w, http.StatusOK, out)
}

func parseDiscoveryPage(r *http.Request, search bool) (limit, offset int, err error) {
	limit = discoveryDefaultLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, conv := strconv.Atoi(raw)
		if conv != nil || n < 1 || n > discoveryMaxLimit {
			return 0, 0, fmt.Errorf("limit must be 1 to %d", discoveryMaxLimit)
		}
		limit = n
	}
	if raw := r.URL.Query().Get("offset"); raw != "" {
		n, conv := strconv.Atoi(raw)
		if conv != nil || n < 0 {
			return 0, 0, fmt.Errorf("offset must be a non-negative integer")
		}
		offset = n
	}
	_ = search
	return limit, offset, nil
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
	if !s.limit.Allow("challenge:"+callerIP(r), authRatePerMin) {
		w.Header().Set("Retry-After", "10")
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
		log.Printf("x402gateway: put challenge: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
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
	if !s.limit.Allow("verify:"+callerIP(r), authRatePerMin) {
		w.Header().Set("Retry-After", "10")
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
	created := false
	apiKey := ""
	if errors.Is(err, sql.ErrNoRows) {
		acc, apiKey, err = s.store.CreateAccount(in.Address)
		created = true
	}
	if err != nil {
		log.Printf("x402gateway: login account: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	plain, err := randomToken(24)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "rng"})
		return
	}
	token := "aethsess_" + plain
	if err := s.store.PutSession(acc.ID, hashKey(token), time.Now().Add(12*time.Hour)); err != nil {
		log.Printf("x402gateway: put session: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	out := map[string]any{"account": acc, "token": token}
	if created {
		out["apiKey"] = apiKey
	}
	writeJSON(w, http.StatusOK, out)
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
		log.Printf("x402gateway: bind base: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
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
		log.Printf("x402gateway: rotate key: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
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
			log.Printf("x402gateway: list endpoints: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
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
		n, err := s.store.CountEndpoints(acc.ID)
		if err != nil {
			log.Printf("x402gateway: count endpoints: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		if n >= maxEndpointsAccount {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("at most %d endpoints per account", maxEndpointsAccount)})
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
			log.Printf("x402gateway: stats: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		writeJSON(w, http.StatusOK, st)
	case "receipts", "calls":
		calls, err := s.store.RecentCalls(ep.ID, 50)
		if err != nil {
			log.Printf("x402gateway: calls: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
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
			log.Printf("x402gateway: update endpoint: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		updated.AuthValue = ""
		writeJSON(w, http.StatusOK, updated)
	case http.MethodDelete:
		if err := s.store.DeleteEndpoint(ep.ID); err != nil {
			log.Printf("x402gateway: delete endpoint: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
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
		log.Printf("x402gateway: set status: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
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
	if len(ep.Title) > maxTitleLen {
		return Endpoint{}, fmt.Errorf("title must be at most %d characters", maxTitleLen)
	}
	if in.Description != "" || existing.ID == "" {
		ep.Description = in.Description
	}
	if len(ep.Description) > maxDescriptionLen {
		return Endpoint{}, fmt.Errorf("description must be at most %d characters", maxDescriptionLen)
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
	if len(ep.UpstreamURL) > maxUpstreamURLLen {
		return Endpoint{}, fmt.Errorf("upstream URL must be at most %d characters", maxUpstreamURLLen)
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
	if ep.AuthHeader != "" && !authHeaderOK(ep.AuthHeader) {
		return Endpoint{}, fmt.Errorf("authHeader must be a simple HTTP header name")
	}
	if in.AuthValue != "" {
		if len(in.AuthValue) > maxAuthValueLen {
			return Endpoint{}, fmt.Errorf("authValue must be at most %d characters", maxAuthValueLen)
		}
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

func authHeaderOK(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	switch strings.ToLower(name) {
	case "host", "cookie", "set-cookie", "content-length", "transfer-encoding", "connection",
		"upgrade", "trailer", "te", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"proxy-connection", "forwarded", "x-forwarded-for", "x-forwarded-host", "x-forwarded-proto",
		"x-real-ip", "x-api-key", "payment-signature", "payment-required", "payment-response",
		"x-payment", "x-aether-payer", "x-aether-payment-tx":
		return false
	}
	return true
}

func (s *Server) handleGateway(w http.ResponseWriter, r *http.Request) {
	if !s.inflight.acquire() {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "gateway busy; retry shortly", http.StatusServiceUnavailable)
		return
	}
	defer s.inflight.release()
	start := time.Now()
	s.metrics.requests.Add(1)
	// First, before anything reads or sets a header: what the buyer's
	// Connection header lists goes now, with Connection itself, or the
	// proxy would remove those names after the gateway has set the
	// seller's credential and the payer under them. The gateway passes no
	// protocol upgrade on (it holds responses), so Upgrade goes too.
	paywall.DropConnectionHeaders(r.Header)
	r.Header.Del("Connection")
	r.Header.Del("Upgrade")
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
	// The rest of the path goes to the seller's upstream, under the path
	// the seller configured and with the seller's credential: nothing in
	// it may climb out (cleanRestPath).
	restPath, ok := cleanRestPath(pathRest)
	if !ok {
		s.metrics.rejected.Add(1)
		http.Error(w, "invalid path: \".\" and \"..\" segments are not forwarded", http.StatusBadRequest)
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
			s.metrics.addRoutePaid(ep.Slug)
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
		// 429s stay out of the call log so a rate-limit flood cannot fill
		// the 30-day table. Unpaid 402 challenges are recorded: /stats
		// counts them from status = 402.
		if rec.status == http.StatusTooManyRequests {
			return
		}
		path := restPath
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
	r2.URL.Path, r2.URL.RawPath = restPath, ""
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
		origin := "*"
		if s.cfg.ConsoleHost != "" && !publicCORSPath(r.URL.Path) {
			origin = corsConsoleOrigin(r, s.cfg.ConsoleHost)
		}
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Api-Key, PAYMENT-SIGNATURE, X-PAYMENT")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

func publicCORSPath(path string) bool {
	switch path {
	case "/api/catalog", "/openapi.json", "/api/openapi.json", "/mcp/catalog.json", "/api/config",
		"/discovery/resources", "/discovery/search":
		return true
	}
	return false
}

func corsConsoleOrigin(r *http.Request, consoleHost string) string {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return ""
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return ""
	}
	if strings.EqualFold(u.Hostname(), consoleHost) || strings.EqualFold(u.Host, consoleHost) {
		return origin
	}
	return ""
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
