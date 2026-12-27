package erc8004

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// SVC-4: the Reader that the hosted MCP (get_agent_profile, get_job) and
// the explorer build with NewReader fetches an agent's registration file
// from whatever URL the agent's owner wrote in Base's registry. Its HTTP
// client dials any address and follows redirects, so a registration URI
// that redirects to a loopback service makes the server read that service.
func TestSVC4_RegistrationClientReachesLoopbackAndFollowsRedirects(t *testing.T) {
	var internalHits atomic.Int32
	// Stands for a service that listens only on the server's loopback
	// (the node's RPC behind Caddy's tx_search 403, pprof, a paywall's
	// upstream).
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		internalHits.Add(1)
		_, _ = io.WriteString(w, `{"name":"internal-only-answer"}`)
	}))
	defer internal.Close()
	// Stands for the attacker's host named in the agent's tokenURI.
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL+"/tx_search?query=%22tx.height%3E0%22", http.StatusFound)
	}))
	defer redirector.Close()

	r := NewReader("https://rpc.invalid")
	resp, err := r.HTTP.Get(redirector.URL + "/registration.json")
	body := ""
	if err == nil {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			body = string(b)
		}
	}
	if internalHits.Load() != 0 || body != "" {
		t.Fatalf("the registration client followed a redirect to a loopback service: %d request(s) reached it, and it read %q", internalHits.Load(), body)
	}
}
