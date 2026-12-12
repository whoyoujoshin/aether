package main

// Bootstrapping without a human: on aether-1 nothing hands an agent free
// AETH, but an agent can earn it the way anyone does, by mining. Two steps
// take an agent from an empty keyring to a funded account:
//
//   - open_account asks the network's account opener (package opener) to
//     open the agent's address: 0.001 AETH, once, only for an address the
//     chain has never seen, after a small proof of work. A miner's account
//     must exist before its first find can be signed.
//   - start_mining runs a native miner for the agent's own account
//     (package miner/session, the desktop app's Mine tab): finds go to the
//     chain fee-free, and each accepted one pays the miner its share of
//     the block reward.
//
// Mining uses this computer's CPU, so the owner decides how much: at most
// --mining-max-threads threads (1 by default; 0 turns the mining tools
// off). Mining spends nothing, so the spending limits don't apply to it.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"

	"github.com/whoyoujoshin/aether/miner"
	"github.com/whoyoujoshin/aether/miner/node"
	"github.com/whoyoujoshin/aether/miner/session"
	"github.com/whoyoujoshin/aether/opener"
	"github.com/whoyoujoshin/aether/wallet"
)

var (
	openerURL        string // the account opener's /request URL; "" turns open_account off
	miningMaxThreads = 1    // most threads start_mining may use; 0 turns mining off

	agentMineMu  sync.Mutex
	agentMineCur *session.Session

	openerWait = 90 * time.Second
)

const (
	codeOpenerUnavailable = "OPENER_UNAVAILABLE" // none configured, or it didn't answer
	codeOpenerRefused     = "OPENER_REFUSED"     // it answered no (limits, a used address)
	codeMiningDisabled    = "MINING_DISABLED"    // --mining-max-threads 0
)

func init() {
	retryableCodes[codeOpenerUnavailable] = true
}

// --- open_account ---

type openAccountInput struct{}

type openAccountOutput struct {
	Status  string `json:"status" jsonschema:"opened (the opening is in a block), pending (sent, not in a block yet), already_open (the chain already has this account: nothing was asked)"`
	Address string `json:"address"`
	TxHash  string `json:"txHash,omitempty"`
	Message string `json:"message,omitempty"`
}

func toolOpenAccount(ctx context.Context, _ *mcp.CallToolRequest, _ openAccountInput) (*mcp.CallToolResult, openAccountOutput, error) {
	w, err := newWallet()
	if err != nil {
		return nil, openAccountOutput{}, err
	}
	acc, err := getOrCreateAgentAccount(w)
	if err != nil {
		return nil, openAccountOutput{}, err
	}
	client, err := wallet.NewClient(grpcEndpoint)
	if err != nil {
		return nil, openAccountOutput{}, err
	}
	defer client.Close()
	if _, _, err := client.GetAccountInfo(acc.Address); err == nil {
		return nil, openAccountOutput{Status: "already_open", Address: acc.Address,
			Message: "the chain already has this account; it can mine and receive as it is"}, nil
	} else if !session.IsNotFound(err) {
		return nil, openAccountOutput{}, err
	}
	if openerURL == "" {
		return nil, openAccountOutput{}, newError(codeOpenerUnavailable,
			"no account opener is configured for "+chainID+" (--opener): the account opens when someone sends it AETH")
	}
	ctx, cancel := context.WithTimeout(ctx, openerWait)
	defer cancel()
	reply, err := opener.Ask(ctx, http.DefaultClient, openerURL, acc.Address)
	var refused *opener.Refused
	switch {
	case errors.As(err, &refused):
		e := newError(codeOpenerRefused, err.Error())
		e.RetryAfterSeconds = int64(refused.Reply.RetryAfterSeconds)
		e.Retryable = refused.Reply.RetryAfterSeconds > 0
		return nil, openAccountOutput{}, e
	case err != nil:
		return nil, openAccountOutput{}, newError(codeOpenerUnavailable, err.Error())
	case reply.Code == "account_exists":
		return nil, openAccountOutput{Status: "already_open", Address: acc.Address}, nil
	case reply.Code == "pending":
		return nil, openAccountOutput{Status: "pending", Address: acc.Address, TxHash: reply.TxHash,
			Message: "the opening is broadcast but not in a block yet; wait_for_transaction follows it"}, nil
	}
	return nil, openAccountOutput{Status: "opened", Address: acc.Address, TxHash: reply.TxHash, Message: reply.Message}, nil
}

// --- mining ---

type startMiningInput struct {
	Threads int `json:"threads,omitempty" jsonschema:"CPU threads to hash on, 1 to this server's --mining-max-threads (default 1)"`
}

type miningStatusOutput struct {
	Running    bool   `json:"running"`
	Address    string `json:"address,omitempty"`
	Threads    int    `json:"threads"`
	MaxThreads int    `json:"maxThreads" jsonschema:"the most threads the owner allows (--mining-max-threads)"`
	HashRate   string `json:"hashRate" jsonschema:"hashes a second over about the last 10 s"`
	Hashes     uint64 `json:"hashes" jsonschema:"hashes tried since this miner started"`
	Height     int64  `json:"height,omitempty" jsonschema:"the block the current header is mined on"`
	Difficulty string `json:"difficulty,omitempty" jsonschema:"about how many hashes a find takes"`
	// ExpectedSecondsPerFind is difficulty / hash rate: on average, how
	// long a find takes at this rate. Finds are random: some come much
	// sooner, some much later.
	ExpectedSecondsPerFind int64                `json:"expectedSecondsPerFind,omitempty" jsonschema:"difficulty divided by the hash rate: the average wait for a find (finds are random)"`
	Finds                  int                  `json:"finds"`
	Accepted               int                  `json:"accepted" jsonschema:"finds the chain accepted; each pays this account its share of the block reward"`
	Submissions            []session.Submission `json:"submissions" jsonschema:"the newest finds first, with what became of each"`
	Error                  string               `json:"error,omitempty"`
	Message                string               `json:"message,omitempty"`
}

type emptyInput struct{}

// agentReadWork reads the work from the node.
func agentReadWork(ctx context.Context) (miner.Work, error) {
	conn, err := grpc.NewClient(grpcEndpoint, grpc.WithTransportCredentials(wallet.GRPCCredentials(grpcEndpoint)))
	if err != nil {
		return miner.Work{}, err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return node.Work(ctx, conn)
}

func miningStatus(s *session.Session) miningStatusOutput {
	if s == nil {
		return miningStatusOutput{MaxThreads: miningMaxThreads, HashRate: "0 H/s", Submissions: []session.Submission{}}
	}
	st := s.Status(miningMaxThreads)
	out := miningStatusOutput{Running: st.Running, Address: st.Address, Threads: st.Threads, MaxThreads: miningMaxThreads,
		HashRate: strconv.FormatFloat(st.Rate, 'f', 0, 64) + " H/s", Hashes: st.Hashes, Height: st.Height, Difficulty: st.Difficulty,
		Finds: st.Finds, Accepted: st.Accepted, Submissions: st.Submissions, Error: st.Error}
	if d, err := strconv.ParseFloat(st.Difficulty, 64); err == nil && st.Rate > 0 && st.Running {
		out.ExpectedSecondsPerFind = int64(d / st.Rate)
	}
	return out
}

func toolStartMining(ctx context.Context, _ *mcp.CallToolRequest, in startMiningInput) (*mcp.CallToolResult, miningStatusOutput, error) {
	if miningMaxThreads < 1 {
		return nil, miningStatusOutput{}, newError(codeMiningDisabled, "mining is off on this server (--mining-max-threads 0): its owner hasn't allowed it this computer's CPU")
	}
	threads := in.Threads
	if threads == 0 {
		threads = 1
	}
	if threads < 1 || threads > miningMaxThreads {
		return nil, miningStatusOutput{}, newError(codeInvalidArgument, fmt.Sprintf("threads must be 1 to %d (the owner's --mining-max-threads)", miningMaxThreads))
	}
	w, err := newWallet()
	if err != nil {
		return nil, miningStatusOutput{}, err
	}
	acc, err := getOrCreateAgentAccount(w)
	if err != nil {
		return nil, miningStatusOutput{}, err
	}
	client, err := wallet.NewClient(grpcEndpoint)
	if err != nil {
		return nil, miningStatusOutput{}, err
	}
	_, _, err = client.GetAccountInfo(acc.Address)
	client.Close()
	if err != nil && session.IsNotFound(err) {
		return nil, miningStatusOutput{}, newError(codeAccountNotFound,
			"the chain has no account for "+acc.Address+" yet, and a find can only be signed from one that exists: call open_account first")
	} else if err != nil {
		return nil, miningStatusOutput{}, err
	}
	work, err := agentReadWork(ctx)
	if err != nil {
		return nil, miningStatusOutput{}, newError(codeNodeUnreachable, "can't read the chain tip: "+err.Error())
	}
	agentMineMu.Lock()
	defer agentMineMu.Unlock()
	if agentMineCur != nil {
		agentMineCur.Stop()
	}
	s, err := session.Start(session.Config{Name: accountName, Address: acc.Address, Threads: threads, Wallet: w,
		GRPC: grpcEndpoint, ChainID: chainID, ReadWork: agentReadWork, Sequence: minerSequence(acc.Address),
		SequenceMismatch: func(n uint64) { stateMu.Lock(); resetSequence(acc.Address, n); stateMu.Unlock() },
		NoAccount:        "the chain has no account for this address yet: call open_account first"}, work)
	if err != nil {
		return nil, miningStatusOutput{}, err
	}
	agentMineCur = s
	out := miningStatus(s)
	out.Message = "mining in the background; get_mining_status shows the rate, finds and what each earned"
	return nil, out, nil
}

func toolStopMining(_ context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, miningStatusOutput, error) {
	agentMineMu.Lock()
	s := agentMineCur
	if s != nil {
		s.Stop()
	}
	agentMineMu.Unlock()
	if s != nil {
		<-s.Done()
	}
	out := miningStatus(s)
	out.Message = "stopped; a find already on its way still lands"
	return nil, out, nil
}

func toolGetMiningStatus(_ context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, miningStatusOutput, error) {
	agentMineMu.Lock()
	s := agentMineCur
	agentMineMu.Unlock()
	return nil, miningStatus(s), nil
}
