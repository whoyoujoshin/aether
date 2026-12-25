package extensions

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/whoyoujoshin/aether/jobs"
)

// WorkInfo is a work-scheme job, offer, hire, delivery or ruling.
type WorkInfo struct {
	Kind       string          `json:"kind"`
	Network    string          `json:"network"`
	JobID      string          `json:"jobId,omitempty"`
	Poster     string          `json:"poster,omitempty"`
	Seller     string          `json:"seller,omitempty"`
	Arbiter    string          `json:"arbiter,omitempty"`
	Price      string          `json:"price,omitempty"`
	Note       string          `json:"note,omitempty"`
	Spec       json.RawMessage `json:"spec,omitempty"`
	SpecHash   string          `json:"specHash,omitempty"`
	WorkHash   string          `json:"workHash,omitempty"`
	Amount     string          `json:"amount,omitempty"`
	Asset      string          `json:"asset,omitempty"`
	ExpiresAt  int64           `json:"expiresAt,omitempty"`
	OnExpiry   string          `json:"onExpiry,omitempty"`
	EscrowID   uint64          `json:"escrowId,omitempty"`
	Outcome    string          `json:"outcome,omitempty"`
	RulingHash string          `json:"rulingHash,omitempty"`
}

// WorkExtension is the {info, schema} envelope.
type WorkExtension struct {
	Info   WorkInfo        `json:"info"`
	Schema json.RawMessage `json:"schema,omitempty"`
}

// BoardAction is the 1 uaeth memo a job-board step signs.
type BoardAction struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Amount string `json:"amount"`
	Denom  string `json:"denom"`
	Memo   string `json:"memo"`
}

// ParseWork reads and validates a work-scheme info or envelope.
func ParseWork(data []byte) (*WorkInfo, error) {
	if looksLikeEnvelope(data) {
		var env WorkExtension
		if err := decodeStrict(data, &env); err != nil {
			return nil, err
		}
		if err := ValidateWork(&env.Info); err != nil {
			return nil, err
		}
		return &env.Info, nil
	}
	var info WorkInfo
	if err := decodeStrict(data, &info); err != nil {
		return nil, err
	}
	if err := ValidateWork(&info); err != nil {
		return nil, err
	}
	return &info, nil
}

// ValidateWork fail-closes on a malformed job-board payload.
func ValidateWork(info *WorkInfo) error {
	if err := requireNetwork(info.Network); err != nil {
		return err
	}
	switch info.Kind {
	case "job":
		if err := requireAddress("poster", info.Poster); err != nil {
			return err
		}
		if len(info.Spec) == 0 {
			if !hashRe.MatchString(info.SpecHash) {
				return refuse("invalid_payload", "job spec or specHash is required")
			}
			return nil
		}
		spec, err := jobs.DecodeSpec(info.Spec)
		if err != nil {
			return refuse("invalid_payload", err.Error())
		}
		_, hash, err := spec.Encode()
		if err != nil {
			return refuse("invalid_payload", err.Error())
		}
		if info.SpecHash != "" && info.SpecHash != hash {
			return refuse("invalid_payload", "specHash does not match the spec")
		}
		info.SpecHash = hash
	case "offer":
		if !jobIDRe.MatchString(info.JobID) {
			return refuse("invalid_payload", "jobId is 16 lowercase hex digits")
		}
		if err := requireAddress("seller", info.Seller); err != nil {
			return err
		}
		if !priceRe.MatchString(info.Price) {
			return refuse("invalid_payload", "price must be an amount with its unit, e.g. \"1.5 AETH\"")
		}
		if err := checkLen("note", info.Note, jobs.MaxNote); err != nil {
			return err
		}
	case "hire":
		if !jobIDRe.MatchString(info.JobID) {
			return refuse("invalid_payload", "jobId is 16 lowercase hex digits")
		}
		if err := requireAddress("poster", info.Poster); err != nil {
			return err
		}
		if err := requireAddress("seller", info.Seller); err != nil {
			return err
		}
		if info.Poster == info.Seller {
			return refuse("invalid_payload", "poster and seller are the same account")
		}
		if info.Arbiter != "" {
			if err := requireAddress("arbiter", info.Arbiter); err != nil {
				return err
			}
			if info.Arbiter == info.Poster || info.Arbiter == info.Seller {
				return refuse("invalid_payload", "the arbiter must be a third account")
			}
		}
		if !validAmount(info.Amount, false) {
			return refuse("invalid_payload", "amount must be a positive integer string")
		}
		if info.Asset == "" {
			info.Asset = AssetUAETH
		}
		if !validDenom(info.Asset) {
			return refuse("invalid_payload", "asset must be a bank denom")
		}
		if info.ExpiresAt <= 0 {
			return refuse("invalid_payload", "expiresAt is required")
		}
		if info.OnExpiry == "" {
			info.OnExpiry = "release"
		}
		if info.OnExpiry != "release" && info.OnExpiry != "refund" {
			return refuse("invalid_payload", "onExpiry must be release or refund")
		}
	case "delivery":
		if !jobIDRe.MatchString(info.JobID) {
			return refuse("invalid_payload", "jobId is 16 lowercase hex digits")
		}
		if err := requireAddress("seller", info.Seller); err != nil {
			return err
		}
		if !hashRe.MatchString(info.WorkHash) {
			return refuse("invalid_payload", "workHash is a lowercase hex sha256")
		}
	case "ruling":
		if !jobIDRe.MatchString(info.JobID) {
			return refuse("invalid_payload", "jobId is 16 lowercase hex digits")
		}
		if err := requireAddress("arbiter", info.Arbiter); err != nil {
			return err
		}
		if info.EscrowID == 0 {
			return refuse("invalid_payload", "escrowId must be at least 1")
		}
		if info.Outcome != "release" && info.Outcome != "refund" {
			return refuse("invalid_payload", "outcome must be release or refund")
		}
		if info.RulingHash != "" && !hashRe.MatchString(info.RulingHash) {
			return refuse("invalid_payload", "rulingHash is a lowercase hex sha256")
		}
	default:
		return refuse("invalid_payload", "kind must be job, offer, hire, delivery or ruling")
	}
	return nil
}

// WorkToBoard maps a job, offer or delivery to the board memo action.
func WorkToBoard(info *WorkInfo) (*BoardAction, error) {
	if err := ValidateWork(info); err != nil {
		return nil, err
	}
	switch info.Kind {
	case "job":
		spec, err := jobs.DecodeSpec(info.Spec)
		if err != nil {
			return nil, refuse("invalid_payload", err.Error())
		}
		_, hash, err := spec.Encode()
		if err != nil {
			return nil, refuse("invalid_payload", err.Error())
		}
		return &BoardAction{From: info.Poster, To: JobBoardAddress, Amount: ActionAmount, Denom: AssetUAETH, Memo: jobs.PostMemo(hash)}, nil
	case "offer":
		memo, err := jobs.OfferMemo(info.JobID, info.Price, info.Note)
		if err != nil {
			return nil, refuse("invalid_payload", err.Error())
		}
		return &BoardAction{From: info.Seller, To: JobBoardAddress, Amount: ActionAmount, Denom: AssetUAETH, Memo: memo}, nil
	case "delivery":
		return &BoardAction{From: info.Seller, To: JobBoardAddress, Amount: ActionAmount, Denom: AssetUAETH, Memo: jobs.DeliverMemo(info.JobID, info.WorkHash)}, nil
	default:
		return nil, refuse("invalid_payload", "kind "+info.Kind+" is not a board memo")
	}
}

// WorkToHire maps a hire to MsgCreateEscrow with terms job:<id>.
func WorkToHire(info *WorkInfo) (*CreateEscrowParams, error) {
	if err := ValidateWork(info); err != nil {
		return nil, err
	}
	if info.Kind != "hire" {
		return nil, refuse("invalid_payload", "kind must be hire")
	}
	return &CreateEscrowParams{
		Payer: info.Poster, Payee: info.Seller, Arbiter: info.Arbiter,
		Amount: info.Amount, Denom: info.Asset, ExpiresAt: info.ExpiresAt,
		OnExpiry: info.OnExpiry, Terms: jobs.Terms(info.JobID),
	}, nil
}

// WorkToRuling maps a ruling to MsgReleaseEscrow or MsgRefundEscrow.
func WorkToRuling(info *WorkInfo) (*SettleEscrowParams, error) {
	if err := ValidateWork(info); err != nil {
		return nil, err
	}
	if info.Kind != "ruling" {
		return nil, refuse("invalid_payload", "kind must be ruling")
	}
	return SettlementToEscrow(info.Outcome, info.Arbiter, info.EscrowID)
}

// BoardToWork maps a board memo back to a work-scheme payload.
func BoardToWork(a BoardAction, network string) (*WorkInfo, error) {
	if err := requireNetwork(network); err != nil {
		return nil, err
	}
	if a.To != JobBoardAddress {
		return nil, refuse("invalid_payload", "board actions pay the job board address")
	}
	if a.Amount != ActionAmount || a.Denom != AssetUAETH {
		return nil, refuse("invalid_payload", "board actions send 1 uaeth")
	}
	if err := requireAddress("from", a.From); err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(a.Memo, jobs.PostPrefix):
		hash := strings.TrimPrefix(a.Memo, jobs.PostPrefix)
		if !hashRe.MatchString(hash) {
			return nil, refuse("invalid_payload", "post memo hash is malformed")
		}
		return &WorkInfo{Kind: "job", Network: network, Poster: a.From, SpecHash: hash}, nil
	case strings.HasPrefix(a.Memo, jobs.OfferPrefix):
		rest := strings.TrimPrefix(a.Memo, jobs.OfferPrefix)
		id, rest, ok := strings.Cut(rest, ":")
		if !ok || !jobIDRe.MatchString(id) {
			return nil, refuse("invalid_payload", "offer memo is malformed")
		}
		price, note, _ := strings.Cut(rest, ":")
		info := &WorkInfo{Kind: "offer", Network: network, JobID: id, Seller: a.From, Price: price, Note: note}
		return info, ValidateWork(info)
	case strings.HasPrefix(a.Memo, jobs.DeliverPrefix):
		rest := strings.TrimPrefix(a.Memo, jobs.DeliverPrefix)
		id, hash, ok := strings.Cut(rest, ":")
		if !ok {
			return nil, refuse("invalid_payload", "deliver memo is malformed")
		}
		info := &WorkInfo{Kind: "delivery", Network: network, JobID: id, Seller: a.From, WorkHash: hash}
		return info, ValidateWork(info)
	default:
		return nil, refuse("invalid_payload", "memo is not a job, offer or delivery")
	}
}

// SpecHash is the lowercase hex sha256 of spec bytes, as the board uses.
func SpecHash(spec []byte) string {
	sum := sha256.Sum256(spec)
	return hex.EncodeToString(sum[:])
}

// JobIDOf is the first 16 hex digits of a post transaction hash.
func JobIDOf(txHash string) (string, error) {
	id := jobs.IDOf(txHash)
	if id == "" {
		return "", refuse("invalid_payload", "tx hash is too short")
	}
	return id, nil
}

// FormatHireTerms is the escrow terms of a hire.
func FormatHireTerms(jobID string) (string, error) {
	if !jobIDRe.MatchString(jobID) {
		return "", refuse("invalid_payload", "jobId is 16 lowercase hex digits")
	}
	return jobs.Terms(jobID), nil
}

// MustJSON marshals v or panics; tests and vectors use it.
func MustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("marshal: %v", err))
	}
	return b
}
