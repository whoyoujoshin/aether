package jobcheck

import (
	"crypto/ed25519"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
)

const maxRequestBytes = 512 << 10 // delivery 256 KiB + spec/check overhead

// Server is the runner's HTTP API. POST /v1/run is authenticated; GET
// /healthz and GET /v1/info are not.
type Server struct {
	Secret []byte
	Key    ed25519.PrivateKey
	Exec   Executor
	Limits Limits
	Now    func() time.Time
	Log    *log.Logger

	run sync.Mutex // one check at a time: untrusted code, bounded host
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) limits() Limits { return s.Limits.withDefaults() }

func (s *Server) logf(format string, args ...any) {
	if s.Log != nil {
		s.Log.Printf(format, args...)
	}
}

// Handler is the runner's routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /v1/info", s.info)
	mux.HandleFunc("POST /v1/run", s.runCheck)
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) info(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"service": "Aether job check runner",
		"version": Version,
		"runner":  PublicKeyHex(s.Key),
		"docs":    "https://github.com/whoyoujoshin/aether/blob/main/docs/JOB-CHECK-RUNNER.md",
	})
}

func (s *Server) runCheck(w http.ResponseWriter, r *http.Request) {
	lim := s.limits()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if len(body) > maxRequestBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "request body is too large")
		return
	}
	if err := CheckRequest(s.Secret, r, body, s.now(), lim.MaxSkew); err != nil {
		writeErr(w, http.StatusUnauthorized, "unauthorized", err.Error())
		return
	}
	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "the body is a jobcheck Request")
		return
	}
	if req.Version == "" {
		req.Version = RequestVersion
	}
	if err := req.validate(lim.MaxDeliveryBytes); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if s.Exec == nil {
		writeErr(w, http.StatusServiceUnavailable, "no_executor", "this runner has no executor")
		return
	}

	if !s.run.TryLock() {
		writeErr(w, http.StatusServiceUnavailable, "busy", "another check is running")
		return
	}
	defer s.run.Unlock()

	// Pull may take minutes; the check itself is bounded by its timeout.
	ctx := r.Context()
	res, err := s.Exec.Run(ctx, req.Check, req.Delivery)
	if err != nil {
		s.logf("run job %s: %v", req.JobID, err)
		writeErr(w, http.StatusServiceUnavailable, "run_error", err.Error())
		return
	}

	v := Verdict{
		Version:      Version,
		JobID:        req.JobID,
		DeliveryHash: req.DeliveryHash,
		Image:        req.Check.Image,
		Passed:       res.Passed,
		ExitCode:     res.ExitCode,
		TimedOut:     res.TimedOut,
		OutputHash:   res.OutputHash,
		OutputBytes:  res.OutputBytes,
		Seconds:      res.Seconds,
		Runner:       PublicKeyHex(s.Key),
	}
	if req.Nonce != "" {
		v.Version, v.CheckHash, v.Nonce = Version2, CheckHash(req.Check), req.Nonce
	}
	if v.OutputHash == "" {
		v.OutputHash = jobs.Hash(nil)
	}
	signed, err := SignVerdict(s.Key, v, res.Output)
	if err != nil {
		s.logf("sign job %s: %v", req.JobID, err)
		writeErr(w, http.StatusInternalServerError, "sign_error", "couldn't sign the verdict")
		return
	}
	s.logf("job %s delivery %s: passed=%v exit=%d timedOut=%v", req.JobID, req.DeliveryHash, v.Passed, v.ExitCode, v.TimedOut)
	writeJSON(w, http.StatusOK, signed)
}
