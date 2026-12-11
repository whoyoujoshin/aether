package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/opener"
	"github.com/whoyoujoshin/aether/wallet"
)

// The Mine tab opens a new account through the account opener (package
// opener): a new miner's account must exist before its first find can be
// signed and sent, and on aether-1 nothing else hands out AETH.

// openerURL is the opener's /request URL: the network's unless --opener
// gives one; "" where none runs.
var openerURL string

// accountExists reports whether the chain has an account at address.
func accountExists(client *wallet.Client, address string) (bool, error) {
	_, _, err := client.GetAccountInfo(address)
	if err == nil {
		return true, nil
	}
	if isNotFound(err) {
		return false, nil
	}
	return false, nodeError(err)
}

// isNotFound reports whether a node's answer means it has no account at
// the address, as opposed to the node not answering.
func isNotFound(err error) bool {
	return status.Code(err) == codes.NotFound || strings.Contains(err.Error(), "not found")
}

// GET  /api/accounts/open?name= -> {"exists": bool, "opener": bool}
// POST /api/accounts/open {"name"} -> asks the opener to open it:
// {"opened": true, "tx_hash"} once sent, or {"exists": true} if it
// already has an account.
func handleOpenAccount(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if r.Method == http.MethodPost {
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
			return
		}
		name = req.Name
	} else if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("use GET or POST"))
		return
	}
	if name == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("missing account name"))
		return
	}
	wal, err := newWallet()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	acct, err := wal.GetAccount(name)
	if err != nil {
		writeError(w, http.StatusNotFound, fmt.Errorf("account %q not found: %w", name, err))
		return
	}
	client, err := wallet.NewClient(grpcEndpoint)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	defer client.Close()
	exists, err := accountExists(client, acct.Address)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	if r.Method == http.MethodGet || exists {
		writeJSON(w, http.StatusOK, map[string]any{"exists": exists, "opener": openerURL != ""})
		return
	}
	if openerURL == "" {
		writeError(w, http.StatusConflict, fmt.Errorf("this network has no account opener: the account opens when someone sends it AETH"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	reply, err := opener.Ask(ctx, http.DefaultClient, openerURL, acct.Address)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"opened": true, "tx_hash": reply.TxHash, "pending": reply.Code == "pending"})
}
