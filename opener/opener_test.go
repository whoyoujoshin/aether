package opener

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// A stand-in for cmd/faucet --opener: /challenge, then /request checked
// the way cmd/faucet/pow.go checks it.
func fakeOpener(t *testing.T, bits int, answer func(w http.ResponseWriter)) *httptest.Server {
	t.Helper()
	const challenge = "tag.mac"
	mux := http.NewServeMux()
	mux.HandleFunc("/challenge", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "aether1new", r.URL.Query().Get("address"))
		json.NewEncoder(w).Encode(map[string]any{"challenge": challenge, "bits": bits})
	})
	mux.HandleFunc("/request", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		var req struct {
			Address string
			Pow     struct{ Challenge, Nonce string }
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		require.Equal(t, "aether1new", req.Address)
		require.Equal(t, challenge, req.Pow.Challenge)
		sum := sha256.Sum256([]byte(req.Pow.Challenge + ":" + req.Pow.Nonce))
		require.GreaterOrEqual(t, ZeroBits(sum[:]), bits, "the nonce meets the challenge")
		answer(w)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestAskOpener(t *testing.T) {
	ctx := context.Background()

	srv := fakeOpener(t, 12, func(w http.ResponseWriter) {
		json.NewEncoder(w).Encode(map[string]any{"success": true, "code": "sent", "tx_hash": "ABC"})
	})
	reply, err := Ask(ctx, srv.Client(), srv.URL+"/request", "aether1new")
	require.NoError(t, err)
	require.Equal(t, "ABC", reply.TxHash)

	// Broadcast, not in a block yet: still opened.
	srv = fakeOpener(t, 4, func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]any{"code": "pending", "tx_hash": "DEF"})
	})
	reply, err = Ask(ctx, srv.Client(), srv.URL+"/request", "aether1new")
	require.NoError(t, err)
	require.Equal(t, "DEF", reply.TxHash)

	// Already has an account: nothing to do, not an error.
	srv = fakeOpener(t, 4, func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]any{"code": "account_exists", "message": "this address already has an account"})
	})
	_, err = Ask(ctx, srv.Client(), srv.URL+"/request", "aether1new")
	require.NoError(t, err)

	// A refusal says why, and when to try again.
	srv = fakeOpener(t, 4, func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusTooManyRequests)
		json.NewEncoder(w).Encode(map[string]any{"code": "caller_limit", "message": "this caller may fund 0 more address(es)", "retry_after_seconds": 120})
	})
	_, err = Ask(ctx, srv.Client(), srv.URL+"/request", "aether1new")
	require.ErrorContains(t, err, "may fund 0 more")
	require.ErrorContains(t, err, "2m0s")

	_, err = Ask(ctx, srv.Client(), srv.URL+"/open", "aether1new")
	require.ErrorContains(t, err, "doesn't end in /request")
}

func TestSolveOpenerChallenge(t *testing.T) {
	nonce, err := Solve(context.Background(), "abc", 16)
	require.NoError(t, err)
	sum := sha256.Sum256([]byte("abc:" + nonce))
	require.GreaterOrEqual(t, ZeroBits(sum[:]), 16)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = Solve(ctx, "abc", 32)
	require.Error(t, err, "a cancelled search gives up")
}

// The shared vectors every client checks its solver against
// (clients/testdata/opener.json).
func TestSolve_SharedVectors(t *testing.T) {
	bz, err := os.ReadFile("../clients/testdata/opener.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Solutions []struct {
			Challenge string `json:"challenge"`
			Bits      int    `json:"bits"`
			Nonce     string `json:"nonce"`
		} `json:"solutions"`
		ZeroBits []struct {
			Hex  string `json:"hex"`
			Bits int    `json:"zeroBits"`
		} `json:"zeroBits"`
	}
	if err := json.Unmarshal(bz, &v); err != nil {
		t.Fatal(err)
	}
	for _, s := range v.Solutions {
		n, err := Solve(context.Background(), s.Challenge, s.Bits)
		if err != nil || n != s.Nonce {
			t.Fatalf("%s/%d: got %s %v, want %s", s.Challenge, s.Bits, n, err, s.Nonce)
		}
	}
	for _, z := range v.ZeroBits {
		b, _ := hex.DecodeString(z.Hex)
		if got := ZeroBits(b); got != z.Bits {
			t.Fatalf("%s: %d zero bits, want %d", z.Hex, got, z.Bits)
		}
	}
}
