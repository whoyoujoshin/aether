// Package loop runs an unattended relayer: one cycle every interval,
// backing off after failures, with a health endpoint. cmd/outbound uses it
// to relay from Aether onto another chain, cmd/inbound to relay from
// another chain onto Aether.
//
// A cycle keeps no state of its own: it reads what's pending from both
// chains, so a restart or a second instance just picks up where things
// stand (a packet relayed twice is a no-op).
package loop

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/whoyoujoshin/aether/relayer/guarded"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/relayer"
)

// Config is how often to cycle and when to report unhealthy.
type Config struct {
	// Interval is the wait between cycles while they succeed.
	Interval time.Duration
	// MaxBackoff caps the wait after failed cycles (it doubles from
	// Interval with each failure in a row).
	MaxBackoff time.Duration
	// ExpiryWarning: unhealthy when the client expires sooner than this.
	ExpiryWarning time.Duration
	// Listen is the health endpoint's address; empty serves none.
	Listen string
	// Once runs one cycle and exits, non-zero if it failed.
	Once bool
}

// Cycle relays what's pending once. It returns what it did (nil if it
// failed before planning), the client's expiry if it read it, and the
// first error.
type Cycle func() (*guarded.Report, time.Time, error)

// Run calls cycle every Interval until the process ends, recording each
// result for the health endpoint.
func Run(cfg Config, cycle Cycle) {
	st := &Status{}
	if cfg.Listen != "" && !cfg.Once {
		go ServeHealth(cfg.Listen, st, cfg.Interval, cfg.ExpiryWarning)
	}
	failures := 0
	for {
		rep, expiry, err := safely(cycle)
		st.Record(rep, expiry, err)
		if err != nil {
			failures++
		} else {
			failures = 0
		}
		if cfg.Once {
			if failures > 0 {
				os.Exit(1)
			}
			return
		}
		time.Sleep(Backoff(cfg.Interval, cfg.MaxBackoff, failures))
	}
}

// safely runs one cycle; a panic in it is that cycle's error, not the
// end of the process (under systemd, a crash loop that never reaches the
// client update).
func safely(cycle Cycle) (rep *guarded.Report, expiry time.Time, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("cycle: recovered from a panic: %v", r)
		}
	}()
	return cycle()
}

// Backoff is the wait before the next cycle: interval, doubled for each
// failure in a row, at most max. A public RPC rate-limits a relayer that
// keeps retrying every few seconds; on 2026-10-16 one retrying an expired
// client got the seed refused by Osmosis's testnet RPCs.
func Backoff(interval, max time.Duration, failures int) time.Duration {
	wait := interval
	for i := 0; i < failures && wait < max; i++ {
		wait *= 2
	}
	return min(wait, max)
}

// Counts are what the relayer has done since it started.
type Counts struct {
	Updates   int `json:"updates"`
	Packets   int `json:"packets"`
	Acks      int `json:"acknowledgements"`
	Timeouts  int `json:"timeouts"`
	Successes int `json:"cycles_ok"`
	Failures  int `json:"cycles_failed"`
}

// Health is what GET /healthz reports.
type Health struct {
	OK            bool      `json:"ok"`
	LastSuccess   time.Time `json:"last_success,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	ClientExpires time.Time `json:"client_expires,omitempty"`
	Relayed       Counts    `json:"relayed"`
	// Skipped is what is pending and was left out of the last cycle that
	// planned: items whose transaction or proof the node couldn't give,
	// ones the destination refused (set aside and tried again later), and
	// packets held back for the fee reserve.
	Skipped []guarded.Skipped `json:"skipped,omitempty"`
	// Balance is the signer's balance of the fee coin when it was last
	// read; LowBalance is true while packets wait because it is down to
	// the reserve kept for client updates (healthz then answers 503).
	Balance    string `json:"balance,omitempty"`
	LowBalance bool   `json:"low_balance,omitempty"`
}

// Status collects cycle results.
type Status struct {
	mu sync.Mutex
	h  Health
}

// Record notes one cycle's result.
func (s *Status) Record(rep *guarded.Report, expiry time.Time, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !expiry.IsZero() {
		s.h.ClientExpires = expiry
	}
	var plan *relayer.PlanResult
	if rep != nil {
		if rep.Batch != nil || err == nil {
			s.h.Skipped = rep.Skipped
		}
		if rep.Balance != "" {
			s.h.Balance = rep.Balance
		}
		s.h.LowBalance = rep.LowBalance
		// What went out counts even when the cycle ended in an error (a
		// refused batch whose client update was still sent).
		plan = &rep.Sent
		if plan.Update {
			s.h.Relayed.Updates++
		}
		s.h.Relayed.Packets += plan.Packets
		s.h.Relayed.Acks += plan.Acks
		s.h.Relayed.Timeouts += plan.Timeouts
	}
	if err != nil {
		if err.Error() != s.h.LastError {
			log.Printf("cycle failed: %v", err)
		}
		s.h.LastError = err.Error()
		s.h.Relayed.Failures++
		return
	}
	s.h.LastError = ""
	s.h.LastSuccess = time.Now()
	s.h.Relayed.Successes++
}

// Snapshot is the current state.
func (s *Status) Snapshot() Health {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.h
}

// Assess decides health: a recent successful cycle, and a client not
// about to expire.
func Assess(h Health, now time.Time, interval, expiryWarning time.Duration) (Health, error) {
	switch {
	case h.LastSuccess.IsZero():
		return h, errors.New("no successful cycle yet")
	case now.Sub(h.LastSuccess) > 5*interval:
		return h, errors.New("no successful cycle recently")
	case !h.ClientExpires.IsZero() && h.ClientExpires.Sub(now) < expiryWarning:
		return h, errors.New("client expires soon")
	case h.LowBalance:
		return h, errors.New("the signer's balance is down to the reserve kept for client updates; packets are waiting")
	}
	h.OK = true
	return h, nil
}

// ServeHealth answers GET /healthz: 200 while healthy, 503 otherwise,
// with the details as JSON.
func ServeHealth(addr string, st *Status, interval, expiryWarning time.Duration) {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		h, err := Assess(st.Snapshot(), time.Now(), interval, expiryWarning)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			if h.LastError == "" {
				h.LastError = err.Error()
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(h)
	})
	log.Printf("health on http://%s/healthz", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}
