// cmd/facilitator is an x402 (v2) facilitator for the exact scheme on
// Aether (network cosmos:<chain-id>; see package x402). A resource server
// sends it a client's payment to check (POST /verify) or to put on chain
// (POST /settle); GET /supported names what it handles.
//
//	go run ./cmd/facilitator --listen 127.0.0.1:8403 --grpc localhost:9090 --chain-id aether-1 --claims-dir ./claims
//
// It holds no key: the payer signs the whole transaction, pays its fee,
// and this only checks and broadcasts it. Anyone may call it: it handles
// at most --max-concurrent payments at once, and --rate-per-min per caller.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// maxBody bounds a /verify or /settle body: the transaction is at most
// 16 KB, about 22 KB in base64, and it appears once.
const maxBody = 64 << 10

func main() {
	app.SetAddressPrefixes()

	listen := flag.String("listen", ":8403", "address to serve on")
	grpcEndpoint := flag.String("grpc", "localhost:9090", "node gRPC endpoint")
	chainID := flag.String("chain-id", "aether-1", "chain payments are on")
	maxConcurrent := flag.Int("max-concurrent", 32, "most /verify and /settle requests handled at once (each simulates on the node); more get 503")
	settleTimeout := flag.Duration("settle-timeout", 80*time.Second, "how long /settle waits for the transaction to land in a block (a requirement's maxTimeoutSeconds, when larger, wins); the default answers before @x402/core's 90s facilitator timeout")
	verifyTimeout := flag.Duration("verify-timeout", 20*time.Second, "how long /verify may spend checking a payment against the node")
	claimsDir := flag.String("claims-dir", "", "directory of settlement claims (docs/x402/scheme_exact_cosmos.md, Settlement), shared by every facilitator instance on this host: a payment settles once, under one settlementId, and a retry after a restart reconciles instead of re-broadcasting. Empty keeps claims in memory, which forgets them on restart")
	requireClaims := flag.Bool("require-claims", false, "refuse to start unless --claims-dir is set and writable; a public deployment sets this")
	ratePerMin := flag.Int("rate-per-min", defaultRatePerMin, "requests a minute per caller (by X-Forwarded-For from a trusted proxy), 0 for no limit")
	burst := flag.Int("burst", defaultBurst, "requests a caller may make at once before --rate-per-min applies")
	trustedProxies := flag.String("trusted-proxies", "127.0.0.1,::1", "comma-separated addresses of reverse proxies whose X-Forwarded-For names the real caller")
	flag.Parse()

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
	f := x402.NewFacilitator(*chainID, x402.NodeChain{Client: client})
	f.SettleTimeout = *settleTimeout
	f.Claims = claims

	h := newServer(f, serverConfig{
		claimsDir:     *claimsDir,
		claimsMode:    claimsMode,
		verifyTimeout: *verifyTimeout,
	}).handler()
	h = limit(h, *maxConcurrent)
	h = limitRate(h, newRateLimiter(*ratePerMin, *burst, parseTrusted(*trustedProxies)))

	srv := &http.Server{
		Addr:              *listen,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// /settle waits for a block.
		WriteTimeout:   *settleTimeout + 30*time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 16 << 10,
	}
	log.Printf("x402 facilitator for %s on %s (node %s, claims %s)", x402.Network(*chainID), *listen, *grpcEndpoint, claimsMode)
	log.Fatal(srv.ListenAndServe())
}

type serverConfig struct {
	claimsDir     string
	claimsMode    string
	verifyTimeout time.Duration
}

type server struct {
	f   *x402.Facilitator
	cfg serverConfig
}

func newServer(f *x402.Facilitator, cfg serverConfig) *server {
	if cfg.claimsMode == "" {
		cfg.claimsMode = "memory"
	}
	if cfg.verifyTimeout <= 0 {
		cfg.verifyTimeout = 20 * time.Second
	}
	return &server{f: f, cfg: cfg}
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
	out := map[string]any{"ok": true, "network": x402.Network(s.f.ChainID), "claims": s.cfg.claimsMode}
	if _, err := s.f.Chain.LatestHeight(r.Context()); err != nil {
		out["ok"] = false
		out["error"] = "node unreachable"
		writeJSON(w, http.StatusServiceUnavailable, out)
		return
	}
	if s.cfg.claimsMode == "durable" {
		if err := probeClaimsDir(s.cfg.claimsDir); err != nil {
			out["ok"] = false
			out["error"] = "claims unwritable"
			writeJSON(w, http.StatusServiceUnavailable, out)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) verify(w http.ResponseWriter, r *http.Request) {
	req, ok := readRequest(w, r)
	if !ok {
		writeJSON(w, http.StatusBadRequest, x402.VerifyResponse{InvalidReason: x402.ReasonPayload})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.verifyTimeout)
	defer cancel()
	writeJSON(w, http.StatusOK, s.f.Verify(ctx, req.PaymentPayload, req.PaymentRequirements))
}

func (s *server) settle(w http.ResponseWriter, r *http.Request) {
	req, ok := readRequest(w, r)
	if !ok {
		writeJSON(w, http.StatusBadRequest, x402.SettleResponse{ErrorReason: x402.ReasonPayload, Network: x402.Network(s.f.ChainID)})
		return
	}
	resp := s.f.Settle(r.Context(), req.PaymentPayload, req.PaymentRequirements)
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
