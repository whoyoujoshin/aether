// Package api is the indexer's read-only HTTP surface.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/indexer/store"
	indexersync "github.com/whoyoujoshin/aether/indexer/sync"
	"github.com/whoyoujoshin/aether/jobs"
)

// Server serves the analytics API from a Store.
type Server struct {
	Store   store.Store
	Syncer  *indexersync.Syncer
	Hub     *Hub
	ChainID string
	Timeout time.Duration
	Limit   *Limiter
}

func New(st store.Store, syncer *indexersync.Syncer, hub *Hub, chainID string) *Server {
	return &Server{Store: st, Syncer: syncer, Hub: hub, ChainID: chainID, Timeout: 5 * time.Second, Limit: NewLimiter(120, 40)}
}

// Handler is the CORS, timeout and rate-limited mux.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.healthz)
	mux.HandleFunc("/v1/stats", s.stats)
	mux.HandleFunc("/v1/payments", s.payments)
	mux.HandleFunc("/v1/jobs/", s.jobHistory)
	mux.HandleFunc("/v1/bonds/", s.bonds)
	mux.HandleFunc("/v1/rollups/daily", s.rollups)
	mux.HandleFunc("/v1/directory", s.directory)
	mux.HandleFunc("/v1/stream/events", s.stream)
	var h http.Handler = mux
	if s.Limit != nil {
		h = s.Limit.Wrap(h)
	}
	return withCORS(h)
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "read-only: GET only"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) ctx(r *http.Request) (context.Context, context.CancelFunc) {
	d := s.Timeout
	if d <= 0 {
		d = 5 * time.Second
	}
	return context.WithTimeout(r.Context(), d)
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	st, err := s.Store.SyncState(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	tip := int64(0)
	chainID := s.ChainID
	if chainID == "" {
		chainID = st.ChainID
	}
	if s.Syncer != nil {
		ns := s.Syncer.Tip()
		tip = ns.Height
		if chainID == "" {
			chainID = ns.ChainID
		}
	}
	lag := int64(0)
	if tip > st.Height {
		lag = tip - st.Height
	}
	ok := err == nil
	status := http.StatusOK
	if s.Syncer != nil {
		if e := s.Syncer.LastError(); e != nil && lag > 30 {
			ok = false
			status = http.StatusServiceUnavailable
		}
	}
	writeJSON(w, status, map[string]any{
		"ok":             ok,
		"chain_id":       chainID,
		"indexed_height": st.Height,
		"tip_height":     tip,
		"lag":            lag,
		"updated_at":     st.UpdatedAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	st, err := s.Store.Stats(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) payments(w http.ResponseWriter, r *http.Request) {
	q := store.PaymentQuery{
		Payer:  strings.TrimSpace(r.URL.Query().Get("payer")),
		Payee:  strings.TrimSpace(r.URL.Query().Get("payee")),
		Since:  queryInt(r, "since"),
		Until:  queryInt(r, "until"),
		Limit:  queryBoundedInt(r, "limit", 100),
		Offset: queryBoundedInt(r, "offset", 1_000_000),
	}
	ctx, cancel := s.ctx(r)
	defer cancel()
	page, err := s.Store.Payments(ctx, q)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) jobHistory(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/v1/jobs/")
	id = strings.TrimSuffix(id, "/history")
	id = strings.ToLower(strings.Trim(id, "/"))
	if !jobs.ValidID(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "job id is 16 lowercase hex digits"})
		return
	}
	ctx, cancel := s.ctx(r)
	defer cancel()
	events, err := s.Store.JobHistory(ctx, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job_id": id, "events": events})
}

func (s *Server) bonds(w http.ResponseWriter, r *http.Request) {
	addr := strings.TrimPrefix(r.URL.Path, "/v1/bonds/")
	addr = strings.Trim(addr, "/")
	if addr == "" || strings.Contains(addr, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "address required"})
		return
	}
	ctx, cancel := s.ctx(r)
	defer cancel()
	bonds, err := s.Store.Bonds(ctx, addr)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"seller": addr, "bonds": bonds})
}

func (s *Server) rollups(w http.ResponseWriter, r *http.Request) {
	from := r.URL.Query().Get("from")
	to := r.URL.Query().Get("to")
	limit := queryBoundedInt(r, "limit", 366)
	ctx, cancel := s.ctx(r)
	defer cancel()
	rows, err := s.Store.DailyRollups(ctx, from, to, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rollups": rows})
}

func (s *Server) directory(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	rows, err := s.Store.Directory(ctx, queryBoundedInt(r, "limit", 200))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": rows})
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	if s.Hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "stream unavailable"})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	ch := s.Hub.Subscribe()
	defer s.Hub.Unsubscribe(ch)
	fmt.Fprintf(w, "event: hello\ndata: {\"chain_id\":%q}\n\n", s.ChainID)
	flusher.Flush()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			bz, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, bz)
			flusher.Flush()
		}
	}
}

func queryInt(r *http.Request, key string) int64 {
	v := r.URL.Query().Get(key)
	if v == "" {
		return 0
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n
}

// queryBoundedInt parses key as a non-negative int no larger than max.
// strconv.Atoi rejects values that do not fit in int; larger valid ints
// are capped at max.
func queryBoundedInt(r *http.Request, key string, max int) int {
	v := r.URL.Query().Get(key)
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0
	}
	if n > max {
		return max
	}
	return n
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
