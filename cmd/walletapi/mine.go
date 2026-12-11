package main

// The desktop app's Mine tab: native scrypt on this computer's CPU, for one
// of the wallet's own accounts (package miner/session). The work comes from
// the explorer's /api/mine/work (one cached read serves every miner), or
// straight from the node if the explorer can't answer; finds are signed
// here and broadcast to the node. One miner runs at a time.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/whoyoujoshin/aether/miner"
	"github.com/whoyoujoshin/aether/miner/node"
	"github.com/whoyoujoshin/aether/miner/session"
	"github.com/whoyoujoshin/aether/wallet"
)

// explorerURL serves /api/mine/work; empty reads the work from the node.
var explorerURL string

// noAccountReason is why a find can't be sent from an account the chain
// doesn't have yet, in the Mine tab's words.
const noAccountReason = "this account doesn't exist on chain yet: open it first (Mine → Open the account), or have someone send it AETH"

var (
	mineMu  sync.Mutex
	mineCur *session.Session
)

// readWork is the work to mine on: the explorer's cached answer, else the
// node's own.
func readWork(ctx context.Context) (miner.Work, error) {
	if explorerURL != "" {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		w, err := miner.FromExplorer(ctx, http.DefaultClient, explorerURL)
		cancel()
		if err == nil {
			return w, nil
		}
	}
	conn, err := grpc.NewClient(grpcEndpoint, grpc.WithTransportCredentials(wallet.GRPCCredentials(grpcEndpoint)))
	if err != nil {
		return miner.Work{}, err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return node.Work(ctx, conn)
}

// POST /api/mine/start {"name": "...", "threads": 2}
func handleMineStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
		return
	}
	var req struct {
		Name    string `json:"name"`
		Threads int    `json:"threads"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}
	if req.Threads < 1 || req.Threads > runtime.NumCPU() {
		writeError(w, http.StatusBadRequest, fmt.Errorf("threads must be 1 to %d", runtime.NumCPU()))
		return
	}
	wal, err := newWallet()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	acc, err := wal.GetAccount(req.Name)
	if err != nil {
		writeError(w, http.StatusNotFound, fmt.Errorf("account %q not found: %w", req.Name, err))
		return
	}
	work, err := readWork(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, nodeError(fmt.Errorf("can't read the chain tip: %w", err)))
		return
	}

	mineMu.Lock()
	defer mineMu.Unlock()
	if mineCur != nil {
		mineCur.Stop()
	}
	s, err := session.Start(session.Config{Name: req.Name, Address: acc.Address, Threads: req.Threads, Wallet: wal,
		GRPC: grpcEndpoint, ChainID: chainID, ReadWork: readWork, NoAccount: noAccountReason, NodeError: nodeError}, work)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	mineCur = s
	writeJSON(w, http.StatusOK, s.Status(runtime.NumCPU()))
}

// POST /api/mine/stop
func handleMineStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
		return
	}
	mineMu.Lock()
	s := mineCur
	if s != nil {
		s.Stop()
	}
	mineMu.Unlock()
	writeJSON(w, http.StatusOK, currentMineStatus(s))
}

// GET /api/mine/status
func handleMineStatus(w http.ResponseWriter, r *http.Request) {
	mineMu.Lock()
	s := mineCur
	mineMu.Unlock()
	writeJSON(w, http.StatusOK, currentMineStatus(s))
}

func currentMineStatus(s *session.Session) session.Status {
	if s == nil {
		return session.Status{MaxThreads: runtime.NumCPU(), Submissions: []session.Submission{}}
	}
	return s.Status(runtime.NumCPU())
}
