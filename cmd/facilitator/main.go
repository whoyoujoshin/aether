// cmd/facilitator is an x402 (v2) facilitator for the exact scheme on
// Aether (network cosmos:<chain-id>; see package x402). A resource server
// sends it a client's payment to check (POST /verify) or to put on chain
// (POST /settle); GET /supported names what it handles.
//
//	go run ./cmd/facilitator --listen 127.0.0.1:8403 --grpc localhost:9090 --chain-id aether-1 --claims-dir ./claims
//
// It holds no key: the payer signs the whole transaction, and this only
// checks and broadcasts it. By default the payer pays the fee. With
// --fee-granter it also accepts payments whose fee.granter is that
// address (x/feegrant); the granter's allowances are granted separately,
// and this process still holds no key. Anyone may call it: it handles
// at most --max-concurrent payments at once, and --rate-per-min per caller.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/internal/metrics"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// maxBody bounds a /verify or /settle body: the transaction is at most
// 16 KB, about 22 KB in base64, and it appears once.
const maxBody = 64 << 10

// healthCacheTTL is how long /healthz reuses the last probe and node
// query. A flood of health checks then costs one disk write and one
// LatestHeight per interval, however many callers ask.
const healthCacheTTL = 5 * time.Second

// settleWriteMargin is how much longer the HTTP write deadline and the
// reverse-proxy timeouts are than the longest /settle wait.
const settleWriteMargin = 30 * time.Second

func main() {
	app.SetAddressPrefixes()

	listen := flag.String("listen", ":8403", "address to serve on")
	grpcEndpoint := flag.String("grpc", "localhost:9090", "node gRPC endpoint")
	chainID := flag.String("chain-id", "aether-1", "chain payments are on")
	maxConcurrent := flag.Int("max-concurrent", 32, "most /verify and /settle requests handled at once (each simulates on the node); more get 503")
	requireTimeout := flag.Bool("require-timeout", false, "refuse an exact payment with no timeout_height, or one further ahead than its window allows (latest + clamp(maxTimeoutSeconds, 60, 600) + 40), so a payment can't be held and broadcast long after the request. Off by default: buyers built before v1.0.24 sign none")
	settleTimeout := flag.Duration("settle-timeout", 80*time.Second, "how long /settle waits for the transaction to land in a block (a requirement's maxTimeoutSeconds, when larger, wins); the default answers before @x402/core's 90s facilitator timeout")
	verifyTimeout := flag.Duration("verify-timeout", 20*time.Second, "how long /verify may spend checking a payment against the node")
	claimsDir := flag.String("claims-dir", "", "directory of settlement claims (docs/x402/scheme_exact_cosmos.md, Settlement), shared by every facilitator instance on this host: a payment settles once, under one settlementId, and a retry after a restart reconciles instead of re-broadcasting. Empty keeps claims in memory, which forgets them on restart")
	requireClaims := flag.Bool("require-claims", false, "refuse to start unless --claims-dir is set and writable; a public deployment sets this")
	ratePerMin := flag.Int("rate-per-min", defaultRatePerMin, "requests a minute per caller (by X-Forwarded-For from a trusted proxy), 0 for no limit")
	burst := flag.Int("burst", defaultBurst, "requests a caller may make at once before --rate-per-min applies")
	trustedProxies := flag.String("trusted-proxies", "127.0.0.1,::1", "comma-separated addresses of reverse proxies whose X-Forwarded-For names the real caller")
	feeGranter := flag.String("fee-granter", "", "sponsor exact-scheme fees from this account's x/feegrant allowances (empty: the payer pays; this process still holds no key)")
	feeSponsorMaxFee := flag.Int64("fee-sponsor-max-fee", 0, "largest sponsored fee in uaeth (default 1000 when --fee-granter is set)")
	feeSponsorMaxGas := flag.Uint64("fee-sponsor-max-gas", 0, "largest sponsored gas limit (default 400000 when --fee-granter is set)")
	feeSponsorPerPayer := flag.Int("fee-sponsor-per-payer", 0, "sponsored payments one payer may make a minute (default 10; -1 turns the per-payer limit off)")
	feeSponsorBurst := flag.Int("fee-sponsor-burst", 0, "sponsored payments a payer may make at once before --fee-sponsor-per-payer applies (default 5)")
	metricsAddr := flag.String("metrics-addr", "", "loopback address for Prometheus /metrics (empty: off). A bare port binds 127.0.0.1")
	flag.Parse()

	sponsor, err := x402.ParseFeeSponsorship(*feeGranter, *feeSponsorMaxFee, *feeSponsorMaxGas, *feeSponsorPerPayer, *feeSponsorBurst)
	if err != nil {
		log.Fatal(err)
	}

	claims, claimsMode, err := prepareClaims(*claimsDir, *requireClaims)
	if err != nil {
		log.Fatal(err)
	}
	if claimsMode == "memory" {
		log.Printf("facilitator: settlement claims are in memory (no --claims-dir): a restart forgets them")
	}

	client, err := wallet.NewClient(*grpcEndpoint)
	if err != nil {
		log.Fatalf("connect to %s: %v", *grpcEndpoint, err)
	}
	var fm *facilitatorMetrics
	if *metricsAddr != "" {
		fm = newFacilitatorMetrics()
		claims = countingClaims{inner: claims, m: fm}
	}

	f := x402.NewFacilitator(*chainID, x402.NodeChain{Client: client})
	f.SettleTimeout = *settleTimeout
	f.Claims = claims
	f.Sponsor = sponsor
	f.RequireTimeout = *requireTimeout

	srvCfg := newServer(f, serverConfig{
		claimsDir:     *claimsDir,
		claimsMode:    claimsMode,
		verifyTimeout: *verifyTimeout,
		settleTimeout: *settleTimeout,
	})
	srvCfg.metrics = fm
	h := srvCfg.handler()
	h = limit(h, *maxConcurrent)
	lim := newRateLimiter(*ratePerMin, *burst, parseTrusted(*trustedProxies))
	if fm != nil {
		lim.onReject = fm.rateLimited
	}
	h = limitRate(h, lim)

	if *metricsAddr != "" {
		if _, err := metrics.Start(*metricsAddr, fm.reg.Handler()); err != nil {
			log.Fatalf("--metrics-addr: %v", err)
		}
		log.Printf("facilitator metrics on %s", *metricsAddr)
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// /settle waits for a block, up to the scheme's 600s window.
		WriteTimeout:   settleWriteTimeout(*settleTimeout),
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 16 << 10,
	}
	if sponsor.Granter != "" {
		log.Printf("x402 facilitator for %s on %s (node %s, claims %s, fee granter %s)", x402.Network(*chainID), *listen, *grpcEndpoint, claimsMode, sponsor.Granter)
	} else {
		log.Printf("x402 facilitator for %s on %s (node %s, claims %s)", x402.Network(*chainID), *listen, *grpcEndpoint, claimsMode)
	}
	log.Fatal(srv.ListenAndServe())
}

type serverConfig struct {
	claimsDir     string
	claimsMode    string
	verifyTimeout time.Duration
	settleTimeout time.Duration
	healthTTL     time.Duration
}

type healthSnapshot struct {
	code int
	body map[string]any
	at   time.Time
}

type server struct {
	f        *x402.Facilitator
	cfg      serverConfig
	now      func() time.Time
	probe    func(string) error
	healthMu sync.Mutex
	health   healthSnapshot
	metrics  *facilitatorMetrics
}

func newServer(f *x402.Facilitator, cfg serverConfig) *server {
	if cfg.claimsMode == "" {
		cfg.claimsMode = "memory"
	}
	if cfg.verifyTimeout <= 0 {
		cfg.verifyTimeout = 20 * time.Second
	}
	if cfg.settleTimeout <= 0 {
		cfg.settleTimeout = 80 * time.Second
	}
	if cfg.healthTTL == 0 {
		cfg.healthTTL = healthCacheTTL
	}
	return &server{f: f, cfg: cfg, now: time.Now, probe: probeClaimsDir}
}

func newHandler(f *x402.Facilitator) http.Handler {
	return newServer(f, serverConfig{}).handler()
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /supported", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, s.f.Supported())
	})
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("POST /verify", s.verify)
	mux.HandleFunc("POST /settle", s.settle)
	return mux
}

func (s *server) healthz(w http.ResponseWriter, r *http.Request) {
	code, body := s.healthResult(r)
	writeJSON(w, code, body)
}

func (s *server) healthResult(_ *http.Request) (int, map[string]any) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	now := s.now()
	if s.cfg.healthTTL > 0 && s.health.body != nil && now.Sub(s.health.at) < s.cfg.healthTTL {
		return s.health.code, cloneMap(s.health.body)
	}
	out := map[string]any{"ok": true, "network": x402.Network(s.f.ChainID), "claims": s.cfg.claimsMode}
	code := http.StatusOK
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.f.Chain.LatestHeight(ctx); err != nil {
		out["ok"] = false
		out["error"] = "node unreachable"
		code = http.StatusServiceUnavailable
	} else if s.cfg.claimsMode == "durable" {
		probe := s.probe
		if probe == nil {
			probe = probeClaimsDir
		}
		if err := probe(s.cfg.claimsDir); err != nil {
			out["ok"] = false
			out["error"] = "claims unwritable"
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

// maxSettleWait is the longest /settle waits: --settle-timeout, or the
// payment's maxTimeoutSeconds when that is larger, capped at the exact
// scheme's 600s window. A larger maxTimeoutSeconds cannot hold the
// handler past the HTTP write deadline.
func maxSettleWait(settleTimeout time.Duration) time.Duration {
	if settleTimeout <= 0 {
		settleTimeout = 80 * time.Second
	}
	schemeMax := time.Duration(x402.ExactMaxTimeoutSeconds) * time.Second
	if schemeMax > settleTimeout {
		return schemeMax
	}
	return settleTimeout
}

func settleWriteTimeout(settleTimeout time.Duration) time.Duration {
	return maxSettleWait(settleTimeout) + settleWriteMargin
}

func settleWait(settleTimeout time.Duration, maxTimeoutSeconds int) time.Duration {
	wait := settleTimeout
	if wait <= 0 {
		wait = 80 * time.Second
	}
	if t := time.Duration(maxTimeoutSeconds) * time.Second; t > wait {
		wait = t
	}
	if cap := maxSettleWait(settleTimeout); wait > cap {
		wait = cap
	}
	return wait
}

func (s *server) verify(w http.ResponseWriter, r *http.Request) {
	req, ok := readRequest(w, r)
	if !ok {
		s.metrics.observeVerify(x402.SchemeExact, x402.ReasonPayload)
		writeJSON(w, http.StatusBadRequest, x402.VerifyResponse{InvalidReason: x402.ReasonPayload})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.verifyTimeout)
	defer cancel()
	resp := s.f.Verify(ctx, req.PaymentPayload, req.PaymentRequirements)
	s.metrics.observeVerify(schemeOf(req), resultOfVerify(resp.IsValid, resp.InvalidReason))
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) settle(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	req, ok := readRequest(w, r)
	if !ok {
		s.metrics.observeSettle(x402.SchemeExact, x402.ReasonPayload, time.Since(start))
		writeJSON(w, http.StatusBadRequest, x402.SettleResponse{ErrorReason: x402.ReasonPayload, Network: x402.Network(s.f.ChainID)})
		return
	}
	wait := settleWait(s.cfg.settleTimeout, req.PaymentRequirements.MaxTimeoutSeconds)
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	resp := s.f.Settle(ctx, req.PaymentPayload, req.PaymentRequirements)
	if ctx.Err() != nil && !resp.Success && resp.Transaction != "" && resp.ErrorReason == x402.ReasonUnexpectedSettle {
		// The wait hit this process's cap. The claim stays pending; a
		// retry of the same settlement reconciles it.
		resp.ErrorReason = x402.ReasonTransactionState
	}
	s.metrics.observeSettle(schemeOf(req), resultOfSettle(resp.Success, resp.ErrorReason), time.Since(start))
	if resp.Success {
		// Amount, payer and hash are already on chain. The signed
		// transaction itself is never logged.
		log.Printf("settled %s %s from %s: %s", resp.Amount, req.PaymentRequirements.Asset, resp.Payer, resp.Transaction)
	} else if resp.ErrorReason != "" {
		log.Printf("settle refused: %s", resp.ErrorReason)
	}
	writeJSON(w, http.StatusOK, resp)
}

func readRequest(w http.ResponseWriter, r *http.Request) (x402.VerifyRequest, bool) {
	var req x402.VerifyRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&req); err != nil {
		return req, false
	}
	return req, true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
