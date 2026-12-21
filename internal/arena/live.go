package arena

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/notary"
	"github.com/whoyoujoshin/aether/wallet"
)

// Live reads aether-1 through the public explorer, job board, Arbiter
// and Notary HTTP APIs. Optional gRPC looks up a transaction by hash.
// It never runs a CometBFT tx_search.
type Live struct {
	EP    Endpoints
	HTTP  *HTTP
	Cache *Cache

	grpcOnce sync.Once
	grpc     *wallet.Client
	grpcErr  error
}

func NewLive(ep Endpoints, cache *Cache) *Live {
	if ep.Explorer == "" {
		ep.Explorer = DefaultMainnet.Explorer
	}
	if ep.Jobs == "" {
		ep.Jobs = DefaultMainnet.Jobs
	}
	if ep.Arbiter == "" {
		ep.Arbiter = DefaultMainnet.Arbiter
	}
	if ep.Notary == "" {
		ep.Notary = DefaultMainnet.Notary
	}
	if ep.ChainID == "" {
		ep.ChainID = DefaultMainnet.ChainID
	}
	if ep.ArbiterAddr == "" {
		if a, ok := jobs.DefaultArbiter(ep.ChainID); ok {
			ep.ArbiterAddr = a.Address
		} else {
			ep.ArbiterAddr = DefaultMainnet.ArbiterAddr
		}
	}
	if ep.NotaryAddr == "" {
		if ks := notary.Known[ep.ChainID]; len(ks) > 0 {
			ep.NotaryAddr = ks[0]
		} else {
			ep.NotaryAddr = DefaultMainnet.NotaryAddr
		}
	}
	return &Live{EP: ep, HTTP: NewHTTP(cache), Cache: cache}
}

func (l *Live) Mode() string { return "live" }

func (l *Live) Close() {
	if l.grpc != nil {
		_ = l.grpc.Close()
	}
}

type jobListDTO struct {
	Jobs []struct {
		ID            string   `json:"id"`
		State         string   `json:"state"`
		Title         string   `json:"title"`
		Budget        string   `json:"budget"`
		DeliverWithin string   `json:"deliverWithin"`
		Tags          []string `json:"tags"`
		Poster        string   `json:"poster"`
		Offers        int      `json:"offers"`
		HiredSeller   string   `json:"hiredSeller"`
		Height        int64    `json:"height"`
		Time          string   `json:"time"`
	} `json:"jobs"`
}

type explorerJobsDTO struct {
	Jobs []struct {
		ID        string `json:"id"`
		State     string `json:"state"`
		Title     string `json:"title"`
		Budget    string `json:"budget"`
		Poster    string `json:"poster"`
		Height    int64  `json:"height"`
		Offers    int    `json:"offers"`
		Seller    string `json:"seller"`
		Amount    string `json:"amount"`
		Arbiter   string `json:"arbiter"`
		OnExpiry  string `json:"onExpiry"`
		EscrowID  uint64 `json:"escrowId"`
		Escrow    string `json:"escrow"`
		SettledBy string `json:"settledBy"`
	} `json:"jobs"`
}

type jobDetailDTO struct {
	ID       string       `json:"id"`
	Poster   string       `json:"poster"`
	SpecHash string       `json:"specHash"`
	TxHash   string       `json:"txHash"`
	Height   int64        `json:"height"`
	Time     string       `json:"time"`
	State    string       `json:"state"`
	Offers   []jobs.Offer `json:"offers"`
	Hire     *jobs.Hire   `json:"hire"`
	Spec     *struct {
		jobs.Spec
	} `json:"spec"`
	Escrow     *jobs.EscrowState `json:"escrow"`
	Deliveries []struct {
		Hash      string `json:"hash"`
		TxHash    string `json:"txHash"`
		Height    int64  `json:"height"`
		Available bool   `json:"available"`
	} `json:"deliveries"`
}

type rulingsListDTO struct {
	Rulings []struct {
		JobID     string `json:"jobId"`
		Verdict   string `json:"verdict"`
		Method    string `json:"method"`
		Status    string `json:"status"`
		TxHash    string `json:"txHash"`
		DecidedAt string `json:"decidedAt"`
	} `json:"rulings"`
}

type rulingDTO struct {
	Status     string          `json:"status"`
	Ruling     json.RawMessage `json:"ruling"`
	RulingJSON string          `json:"rulingJson"`
	Hash       string          `json:"rulingSha256"`
	Memo       string          `json:"memo"`
	TxHash     string          `json:"txHash"`
	Height     int64           `json:"height"`
	Note       string          `json:"note"`
}

type explorerTxDTO struct {
	Hash      string   `json:"hash"`
	Height    int64    `json:"height"`
	Code      uint32   `json:"code"`
	Memo      string   `json:"memo"`
	Timestamp string   `json:"timestamp"`
	Signer    string   `json:"signer"`
	MsgTypes  []string `json:"msgTypes"`
}

type notaryReceiptsDTO struct {
	Hash     string `json:"hash"`
	Receipts []struct {
		Status  string          `json:"status"`
		Receipt *notary.Receipt `json:"receipt"`
	} `json:"receipts"`
}

func (l *Live) Snapshot(ctx context.Context) ([]Match, error) {
	var list jobListDTO
	listURL := trimSlash(l.EP.Jobs) + "?state=all&limit=500"
	if err := l.HTTP.GetJSON(ctx, listURL, "jobs:list", listTTL, &list); err != nil {
		return nil, fmt.Errorf("job board: %w", err)
	}
	var explorer explorerJobsDTO
	_ = l.HTTP.GetJSON(ctx, trimSlash(l.EP.Explorer)+"/api/jobs", "explorer:jobs", listTTL, &explorer)
	ex := map[string]struct {
		Seller, Amount, Arbiter, OnExpiry, Escrow, SettledBy string
		EscrowID                                             uint64
	}{}
	for _, j := range explorer.Jobs {
		ex[j.ID] = struct {
			Seller, Amount, Arbiter, OnExpiry, Escrow, SettledBy string
			EscrowID                                             uint64
		}{j.Seller, j.Amount, j.Arbiter, j.OnExpiry, j.Escrow, j.SettledBy, j.EscrowID}
	}

	var rulings rulingsListDTO
	_ = l.HTTP.GetJSON(ctx, trimSlash(l.EP.Arbiter)+"/rulings", "arbiter:rulings", listTTL, &rulings)
	ruled := map[string]bool{}
	for _, r := range rulings.Rulings {
		ruled[r.JobID] = true
	}

	out := make([]Match, 0, len(list.Jobs))
	for _, j := range list.Jobs {
		m := Match{
			ID: j.ID, State: j.State, Title: j.Title, Budget: j.Budget,
			DeliverWithin: j.DeliverWithin, Tags: j.Tags, Poster: j.Poster,
			Height: j.Height, Time: j.Time, Offers: j.Offers, Seller: j.HiredSeller,
		}
		if e, ok := ex[j.ID]; ok {
			if e.Seller != "" {
				m.Seller = e.Seller
			}
			m.Amount, m.Arbiter, m.OnExpiry, m.EscrowID = e.Amount, e.Arbiter, e.OnExpiry, e.EscrowID
			m.Escrow, m.SettledBy = e.Escrow, e.SettledBy
		}
		m.AmountUaeth = amountUaeth(m.Amount, m.Budget)
		if ruled[j.ID] {
			if r, err := l.ruling(ctx, j.ID); err == nil {
				m.Ruling = r
			}
		}
		verdict := ""
		if m.Ruling != nil {
			verdict = m.Ruling.Verdict
		}
		m.Status = MatchStatus(m.State, m.Escrow, verdict)
		out = append(out, m)
	}
	return out, nil
}

func (l *Live) Match(ctx context.Context, id string) (*Match, error) {
	if !jobs.ValidID(id) {
		return nil, fmt.Errorf("a job id is 16 lowercase hex digits")
	}
	var d jobDetailDTO
	if err := l.HTTP.GetJSON(ctx, trimSlash(l.EP.Jobs)+"/"+id, "jobs:detail:"+id, detailTTL, &d); err != nil {
		if isNotFound(err) {
			return nil, err
		}
		return nil, err
	}
	m := Match{
		ID: d.ID, State: d.State, SpecHash: d.SpecHash, Poster: d.Poster,
		Height: d.Height, Time: d.Time, Offers: len(d.Offers), PostTx: d.TxHash,
	}
	if d.Spec != nil {
		m.Title, m.Budget, m.DeliverWithin, m.Tags = d.Spec.Title, d.Spec.Budget, d.Spec.DeliverWithin, d.Spec.Tags
		m.Description = d.Spec.Description
		m.Requirements = RequirementsOf(d.Spec.Description)
		if raw, _, err := d.Spec.Spec.Encode(); err == nil {
			m.SpecJSON = string(raw)
		}
	} else if d.SpecHash != "" {
		if b, err := l.HTTP.GetBytes(ctx, trimSlash(l.EP.Jobs)+"/blobs/"+d.SpecHash, "blob:"+d.SpecHash, blobTTL, jobs.MaxSpecBytes); err == nil && jobs.Hash(b) == d.SpecHash {
			m.SpecJSON = string(b)
			if sp, err := jobs.DecodeSpec(b); err == nil {
				m.Title, m.Budget, m.DeliverWithin, m.Tags = sp.Title, sp.Budget, sp.DeliverWithin, sp.Tags
				m.Description = sp.Description
				m.Requirements = RequirementsOf(sp.Description)
			}
		}
	}
	if d.Hire != nil {
		m.Seller, m.Amount, m.Arbiter, m.OnExpiry, m.EscrowID = d.Hire.Seller, d.Hire.Amount, d.Hire.Arbiter, d.Hire.OnExpiry, d.Hire.EscrowID
		m.HireTx = d.Hire.TxHash
	}
	if d.Escrow != nil {
		m.Escrow = d.Escrow.Status
		m.SettledBy = d.Escrow.By
	}
	for _, del := range d.Deliveries {
		item := Delivery{Hash: del.Hash, TxHash: del.TxHash, Height: del.Height, Available: del.Available}
		if del.Available && jobs.ValidHash(del.Hash) {
			if b, err := l.HTTP.GetBytes(ctx, trimSlash(l.EP.Jobs)+"/blobs/"+del.Hash, "blob:"+del.Hash, blobTTL, jobs.MaxDeliveryBytes); err == nil && jobs.Hash(b) == del.Hash {
				item.Content = string(b)
			}
		}
		m.Deliveries = append(m.Deliveries, item)
	}
	if r, err := l.ruling(ctx, id); err == nil {
		m.Ruling = r
	}
	if n := len(m.Deliveries); n > 0 {
		m.Notary = l.notaryProof(ctx, m.Deliveries[n-1].Hash)
	}
	if m.State == jobs.StateDelivered && m.Ruling == nil && m.Arbiter == l.EP.ArbiterAddr {
		m.CheckReady = l.arbiterCheck(ctx, id)
	}
	m.AmountUaeth = amountUaeth(m.Amount, m.Budget)
	verdict := ""
	if m.Ruling != nil {
		verdict = m.Ruling.Verdict
	}
	m.Status = MatchStatus(m.State, m.Escrow, verdict)
	return &m, nil
}

func (l *Live) ruling(ctx context.Context, jobID string) (*Ruling, error) {
	var d rulingDTO
	u := trimSlash(l.EP.Arbiter) + "/ruling?job=" + url.QueryEscape(jobID)
	if err := l.HTTP.GetJSON(ctx, u, "arbiter:ruling:"+jobID, rulingTTL, &d); err != nil {
		return nil, err
	}
	r := &Ruling{
		Status: d.Status, RulingJSON: d.RulingJSON, RulingSHA256: d.Hash,
		Memo: d.Memo, TxHash: d.TxHash, Height: d.Height, Note: d.Note,
	}
	if d.RulingJSON != "" {
		var doc RulingDoc
		if json.Unmarshal([]byte(d.RulingJSON), &doc) == nil {
			r.Ruling = &doc
			r.Verdict, r.Method, r.Model = doc.Verdict, doc.Method, doc.Model
		}
	} else if len(d.Ruling) > 0 {
		var doc RulingDoc
		if json.Unmarshal(d.Ruling, &doc) == nil {
			r.Ruling = &doc
			r.Verdict, r.Method, r.Model = doc.Verdict, doc.Method, doc.Model
		}
	}
	if r.Memo == "" && r.RulingSHA256 != "" {
		r.Memo = MemoFor(jobID, r.RulingSHA256)
	}
	return r, nil
}

func (l *Live) notaryProof(ctx context.Context, hash string) *NotaryProof {
	p := &NotaryProof{Hash: hash}
	if !jobs.ValidHash(hash) {
		return p
	}
	var d notaryReceiptsDTO
	u := trimSlash(l.EP.Notary) + "/receipt?hash=" + url.QueryEscape(hash)
	if err := l.HTTP.GetJSON(ctx, u, "notary:receipt:"+hash, rulingTTL, &d); err != nil {
		return p
	}
	for _, it := range d.Receipts {
		if it.Receipt != nil {
			p.Receipts = append(p.Receipts, *it.Receipt)
		}
	}
	p.Present = len(p.Receipts) > 0
	return p
}

func (l *Live) arbiterCheck(ctx context.Context, jobID string) *CheckReady {
	u := trimSlash(l.EP.Arbiter) + "/check?job=" + url.QueryEscape(jobID)
	var raw map[string]any
	if err := l.HTTP.GetJSON(ctx, u, "arbiter:check:"+jobID, detailTTL, &raw); err != nil {
		return &CheckReady{Message: err.Error()}
	}
	out := &CheckReady{}
	if v, ok := raw["ready"].(bool); ok {
		out.Ready = v
	}
	if v, ok := raw["method"].(string); ok {
		out.Method = v
	}
	if errObj, ok := raw["error"].(map[string]any); ok {
		if c, ok := errObj["code"].(string); ok {
			out.Code = c
		}
		if m, ok := errObj["message"].(string); ok {
			out.Message = m
		}
	}
	return out
}

func (l *Live) Tx(ctx context.Context, hash string) (*Tx, error) {
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return nil, fmt.Errorf("missing tx hash")
	}
	if tx, err := l.txGRPC(hash); err == nil {
		return tx, nil
	}
	var d explorerTxDTO
	u := trimSlash(l.EP.Explorer) + "/api/tx?hash=" + url.QueryEscape(hash)
	if err := l.HTTP.GetJSON(ctx, u, "tx:"+strings.ToLower(hash), txTTL, &d); err != nil {
		return nil, err
	}
	return &Tx{Hash: d.Hash, Height: d.Height, Code: d.Code, Memo: d.Memo, Timestamp: d.Timestamp, Signer: d.Signer, MsgTypes: d.MsgTypes}, nil
}

func (l *Live) txGRPC(hash string) (*Tx, error) {
	if l.EP.GRPC == "" {
		return nil, fmt.Errorf("no grpc")
	}
	l.grpcOnce.Do(func() {
		l.grpc, l.grpcErr = wallet.NewClient(l.EP.GRPC)
	})
	if l.grpcErr != nil {
		return nil, l.grpcErr
	}
	d, err := l.grpc.GetTransactionByHash(hash)
	if err != nil {
		return nil, err
	}
	return &Tx{Hash: d.Hash, Height: d.Height, Code: d.Code, Memo: d.Memo, Timestamp: d.Timestamp}, nil
}

func (l *Live) LookupNotary(ctx context.Context, hash, agent string) ([]notary.Receipt, error) {
	u := trimSlash(l.EP.Notary) + "/receipt?hash=" + url.QueryEscape(hash)
	if agent != "" {
		u += "&agent=" + url.QueryEscape(agent)
	}
	var d notaryReceiptsDTO
	if err := l.HTTP.GetJSON(ctx, u, "", 0, &d); err != nil {
		return nil, err
	}
	var out []notary.Receipt
	for _, it := range d.Receipts {
		if it.Receipt != nil {
			out = append(out, *it.Receipt)
		}
	}
	return out, nil
}

func (l *Live) TrustedNotary(addr string) bool {
	if l.EP.NotaryAddr != "" && addr == l.EP.NotaryAddr {
		return true
	}
	return notary.IsKnown(l.EP.ChainID, addr)
}
