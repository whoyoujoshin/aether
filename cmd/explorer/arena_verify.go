package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/notary"
	"github.com/whoyoujoshin/aether/wallet"
)

type arenaTx struct {
	Hash     string
	Height   int64
	Code     uint32
	Memo     string
	Signer   string
	MsgTypes []string
	Messages []json.RawMessage
	Detail   *wallet.TransactionDetail
}

type rulingVerifyRequest struct {
	JobID        string `json:"jobId"`
	RulingJSON   string `json:"rulingJson"`
	RulingSHA256 string `json:"rulingSha256"`
	TxHash       string `json:"txHash"`
	Memo         string `json:"memo"`
}

type rulingVerifyResult struct {
	Valid          bool     `json:"valid"`
	HashMatch      bool     `json:"hashMatch"`
	ComputedSHA256 string   `json:"computedSha256"`
	MemoMatch      bool     `json:"memoMatch"`
	ExpectedMemo   string   `json:"expectedMemo"`
	TxFound        bool     `json:"txFound"`
	TxSucceeded    bool     `json:"txSucceeded"`
	TxCode         uint32   `json:"txCode"`
	SignerMatch    bool     `json:"signerMatch"`
	MessageMatch   bool     `json:"messageMatch"`
	TxHash         string   `json:"txHash,omitempty"`
	TxHeight       int64    `json:"txHeight,omitempty"`
	TxMemo         string   `json:"txMemo,omitempty"`
	Signer         string   `json:"signer,omitempty"`
	JobID          string   `json:"jobId,omitempty"`
	Problems       []string `json:"problems,omitempty"`
	HowToCheck     string   `json:"howToCheck"`
}

const rulingHowToCheck = "sha256 of rulingJson equals rulingSha256; the settlement transaction succeeded, was signed by the hire's arbiter on the job board, carries MsgReleaseEscrow or MsgRefundEscrow for that hire's escrowId matching the verdict, and has memo arbiter:v1:<jobId>:<rulingSha256>"

func handleArenaVerifyRuling(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("POST a ruling to verify"))
		return
	}
	if !verifyLimit.allow(callerIP(r)) {
		w.Header().Set("Retry-After", "20")
		writeError(w, http.StatusTooManyRequests, fmt.Errorf("too many verification requests from this address"))
		return
	}
	var req rulingVerifyRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("POST JSON with jobId, rulingJson, rulingSha256 and txHash"))
		return
	}
	if req.RulingJSON == "" && jobs.ValidID(req.JobID) {
		if ruling := cachedArenaRuling(r.Context(), req.JobID); ruling != nil {
			req.RulingJSON, req.RulingSHA256, req.TxHash, req.Memo = ruling.RulingJSON, ruling.RulingSHA256, ruling.TxHash, ruling.Memo
		}
	}
	jobID := strings.TrimSpace(req.JobID)
	if jobID == "" {
		var doc struct {
			JobID string `json:"jobId"`
		}
		_ = json.Unmarshal([]byte(req.RulingJSON), &doc)
		jobID = doc.JobID
		req.JobID = jobID
	}
	if !jobs.ValidID(jobID) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("a job id is 16 lowercase hex digits"))
		return
	}
	if req.TxHash != "" && !validTxHash(req.TxHash) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("txHash is 64 hex characters"))
		return
	}
	job, err := withinTimeout(nodeCallTimeout, func() (*jobs.Job, error) {
		return jobBoard().Job(r.Context(), jobID, 15*time.Second)
	})
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	var hire *jobs.Hire
	if job != nil {
		hire = job.Hire
	}
	tx, _ := lookupArenaTx(r.Context(), req.TxHash)
	writeJSON(w, http.StatusOK, verifyArenaRuling(req, tx, hire))
}

func handleArenaVerifyNotary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("POST a receipt to verify"))
		return
	}
	if !verifyLimit.allow(callerIP(r)) {
		w.Header().Set("Retry-After", "20")
		writeError(w, http.StatusTooManyRequests, fmt.Errorf("too many verification requests from this address"))
		return
	}
	var req struct {
		Hash    string          `json:"hash"`
		Receipt *notary.Receipt `json:"receipt"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("POST a receipt or a hash"))
		return
	}
	if req.Hash != "" && !jobs.ValidHash(strings.ToLower(req.Hash)) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("hash is 64 lowercase hex characters"))
		return
	}
	var receipts []notary.Receipt
	if req.Receipt != nil {
		receipts = []notary.Receipt{*req.Receipt}
	} else if req.Hash != "" {
		p := fetchArenaNotary(r.Context(), strings.ToLower(req.Hash))
		receipts = p.Receipts
	}
	if len(receipts) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"valid": false, "present": false, "problems": []string{"no notary receipt"}})
		return
	}
	client, err := newWalletClient()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	defer client.Close()
	lookup := func(hash string) (*wallet.TransactionDetail, error) {
		if !validTxHash(hash) {
			return nil, wallet.ErrTransactionNotFound
		}
		if missedRecently(hash) {
			return nil, wallet.ErrTransactionNotFound
		}
		d, err := withinTimeout(nodeCallTimeout, func() (*wallet.TransactionDetail, error) {
			return client.GetTransactionByHash(hash)
		})
		if errors.Is(err, wallet.ErrTransactionNotFound) {
			txMiss.Store(strings.ToLower(hash), time.Now())
		}
		return d, err
	}
	results := make([]notary.Result, 0, len(receipts))
	ok := false
	for _, rc := range receipts {
		res := notary.Check(rc, chainID, lookup, func(a string) bool { return notary.IsKnown(chainID, a) })
		if res.Valid {
			ok = true
		}
		results = append(results, res)
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": ok, "present": true, "results": results, "receipts": receipts})
}

func verifyArenaRuling(req rulingVerifyRequest, tx *arenaTx, hire *jobs.Hire) rulingVerifyResult {
	out := rulingVerifyResult{TxHash: req.TxHash, JobID: req.JobID, HowToCheck: rulingHowToCheck}
	if strings.TrimSpace(req.RulingJSON) == "" {
		out.Problems = append(out.Problems, "rulingJson is empty")
		return out
	}
	sum := sha256.Sum256([]byte(req.RulingJSON))
	out.ComputedSHA256 = hex.EncodeToString(sum[:])
	want := strings.ToLower(strings.TrimSpace(req.RulingSHA256))
	out.HashMatch = want != "" && out.ComputedSHA256 == want
	if !out.HashMatch {
		out.Problems = append(out.Problems, "sha256(rulingJson) does not equal rulingSha256")
	}

	var doc struct {
		Version  string `json:"version"`
		JobID    string `json:"jobId"`
		EscrowID uint64 `json:"escrowId"`
		Arbiter  string `json:"arbiter"`
		Verdict  string `json:"verdict"`
	}
	if err := json.Unmarshal([]byte(req.RulingJSON), &doc); err != nil {
		out.Problems = append(out.Problems, "rulingJson is not arbiter:v1 JSON")
	} else {
		if doc.Version != "" && doc.Version != "arbiter:v1" {
			out.Problems = append(out.Problems, "ruling version is not arbiter:v1")
		}
		if out.JobID == "" {
			out.JobID = doc.JobID
		} else if doc.JobID != "" && doc.JobID != out.JobID {
			out.Problems = append(out.Problems, "rulingJson names a different job")
		}
	}
	if out.JobID == "" {
		out.Problems = append(out.Problems, "no job id")
	}
	out.ExpectedMemo = "arbiter:v1:" + out.JobID + ":" + out.ComputedSHA256

	if hire == nil {
		out.Problems = append(out.Problems, "the job board has no hire for this job")
		return out
	}
	if hire.Arbiter == "" {
		out.Problems = append(out.Problems, "the hire names no arbiter")
	} else if doc.Arbiter != "" && doc.Arbiter != hire.Arbiter {
		out.Problems = append(out.Problems, "rulingJson names an arbiter that is not the hire's arbiter")
	}
	if doc.EscrowID != 0 && doc.EscrowID != hire.EscrowID {
		out.Problems = append(out.Problems, "rulingJson names an escrow that is not the hire's escrow")
	}

	if tx == nil {
		out.Problems = append(out.Problems, "settlement transaction was not found")
		return out
	}
	out.TxFound = true
	out.TxHash, out.TxHeight, out.TxMemo, out.TxCode, out.Signer = tx.Hash, tx.Height, tx.Memo, tx.Code, tx.Signer
	out.TxSucceeded = tx.Code == 0
	if tx.Code != 0 {
		out.Problems = append(out.Problems, fmt.Sprintf("settlement transaction failed (code %d)", tx.Code))
	}
	out.MemoMatch = tx.Memo == out.ExpectedMemo
	if !out.MemoMatch {
		out.Problems = append(out.Problems, "on-chain memo is not "+out.ExpectedMemo)
	}
	if hire.Arbiter != "" && tx.Signer == hire.Arbiter {
		out.SignerMatch = true
	} else {
		out.Problems = append(out.Problems, "the transaction signer is not the hire's arbiter")
	}
	if err := rulingMessageMatches(tx, hire.EscrowID, doc.Verdict, hire.Arbiter); err != nil {
		out.Problems = append(out.Problems, err.Error())
	} else {
		out.MessageMatch = true
	}
	out.Valid = out.HashMatch && out.MemoMatch && out.TxFound && out.TxSucceeded && out.SignerMatch && out.MessageMatch && len(out.Problems) == 0
	return out
}

func rulingMessageMatches(tx *arenaTx, escrowID uint64, verdict, arbiter string) error {
	wantType := ""
	switch verdict {
	case "release":
		wantType = "MsgReleaseEscrow"
	case "refund":
		wantType = "MsgRefundEscrow"
	default:
		return fmt.Errorf("ruling verdict is neither release nor refund")
	}
	if len(tx.Messages) == 0 {
		return fmt.Errorf("the transaction carries no decoded messages")
	}
	var matched bool
	for i, raw := range tx.Messages {
		var msg struct {
			Type   string `json:"@type"`
			Sender string `json:"sender"`
			ID     string `json:"id"`
		}
		if json.Unmarshal(raw, &msg) != nil {
			continue
		}
		name := msg.Type
		if i < len(tx.MsgTypes) && tx.MsgTypes[i] != "" {
			name = tx.MsgTypes[i]
		}
		if !strings.HasSuffix(name, wantType) && !strings.Contains(msg.Type, wantType) {
			continue
		}
		id, _ := strconv.ParseUint(msg.ID, 10, 64)
		if id != escrowID {
			return fmt.Errorf("the %s is for escrow %s, the hire is escrow %d", wantType, msg.ID, escrowID)
		}
		if arbiter != "" && msg.Sender != "" && msg.Sender != arbiter {
			return fmt.Errorf("the %s sender is not the arbiter", wantType)
		}
		matched = true
	}
	if !matched {
		return fmt.Errorf("the transaction does not carry %s for escrow %d", wantType, escrowID)
	}
	return nil
}

func lookupArenaTx(ctx context.Context, hash string) (*arenaTx, error) {
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return nil, fmt.Errorf("missing tx hash")
	}
	if !validTxHash(hash) {
		return nil, fmt.Errorf("txHash is 64 hex characters")
	}
	if missedRecently(hash) {
		return nil, wallet.ErrTransactionNotFound
	}
	client, err := newWalletClient()
	if err != nil {
		return nil, err
	}
	defer client.Close()
	detail, err := withinTimeout(nodeCallTimeout, func() (*wallet.TransactionDetail, error) {
		return client.GetTransactionByHash(hash)
	})
	if err != nil {
		if errors.Is(err, wallet.ErrTransactionNotFound) {
			txMiss.Store(strings.ToLower(hash), time.Now())
		}
		return nil, err
	}
	out := &arenaTx{Hash: detail.Hash, Height: detail.Height, Code: detail.Code, Memo: detail.Memo, Detail: detail}
	extras, err := withinTimeout(nodeCallTimeout, func() (txExtrasDTO, error) {
		return txExtras(ctx, toTransactionDetailDTO(detail))
	})
	if err == nil {
		out.Signer, out.MsgTypes, out.Messages, out.Memo = extras.Signer, extras.MsgTypes, extras.Messages, extras.Memo
	}
	if out.Signer == "" {
		out.Signer = detail.From
	}
	return out, nil
}

func missedRecently(hash string) bool {
	return txMiss.Missed(hash)
}
