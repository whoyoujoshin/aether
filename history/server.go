package history

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/client"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/gogoproto/proto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// DefaultLimit is a page's size when the request names none, as the SDK's.
	DefaultLimit = 100
	// MaxLimit caps a page, as CometBFT's tx_search caps per_page.
	MaxLimit = 100
	// MaxOffset caps how deep paging goes (page × limit).
	MaxOffset = 200_000
)

// TimeSource gives a block's header time when historyd hasn't recorded it yet
// (the follower records every block it checks; this covers the newest few).
type TimeSource interface {
	BlockTime(ctx context.Context, height int64) (time.Time, error)
}

// Server answers cosmos.tx.v1beta1.Service/GetTxsEvent and GetTx from the
// history database. Every other method of the service is Unimplemented.
type Server struct {
	txtypes.UnimplementedServiceServer

	Store        *Store
	TxConfig     client.TxConfig
	Times        TimeSource
	ContainsKeys map[string]bool
	// Ready reports why searches can't be served right now (gaps, lag), or
	// nil. Callers get Unavailable and fall back to their own node.
	Ready func() error

	// slots, when set by Limit, caps the searches running at once; one more
	// is refused Unavailable at once instead of waiting, so a burst from the
	// public endpoint can't pile up behind the database.
	slots chan struct{}
}

// Limit allows at most n searches (GetTxsEvent and GetTx together) at once;
// n <= 0 means no limit.
func (s *Server) Limit(n int) {
	if n <= 0 {
		s.slots = nil
		return
	}
	s.slots = make(chan struct{}, n)
}

// acquire takes a slot or refuses Unavailable; the returned func gives it back.
func (s *Server) acquire() (func(), error) {
	if s.slots == nil {
		return func() {}, nil
	}
	select {
	case s.slots <- struct{}{}:
		return func() { <-s.slots }, nil
	default:
		return nil, status.Errorf(codes.Unavailable, "busy: %d searches already running, try again shortly", cap(s.slots))
	}
}

// NewServer builds a server with the default CONTAINS keys.
func NewServer(store *Store, txConfig client.TxConfig, times TimeSource) *Server {
	keys := map[string]bool{}
	for _, k := range DefaultContainsKeys {
		keys[k] = true
	}
	return &Server{Store: store, TxConfig: txConfig, Times: times, ContainsKeys: keys}
}

func (s *Server) ready() error {
	if s.Ready == nil {
		return nil
	}
	if err := s.Ready(); err != nil {
		return status.Error(codes.Unavailable, err.Error())
	}
	return nil
}

// GetTxsEvent implements the search. Total is a lower bound: the rows returned
// so far plus one when more follow (counting every match is what this service
// exists to avoid). Paging callers stop when a page is short or
// page×limit ≥ Total, which this keeps correct.
func (s *Server) GetTxsEvent(ctx context.Context, req *txtypes.GetTxsEventRequest) (*txtypes.GetTxsEventResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request cannot be nil")
	}
	plan, err := Parse(req.Query, s.ContainsKeys)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.ready(); err != nil {
		return nil, err
	}
	release, err := s.acquire()
	if err != nil {
		return nil, err
	}
	defer release()
	page, limit := int(req.Page), int(req.Limit)
	if page <= 0 {
		page = 1
	}
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	offset := (page - 1) * limit
	if offset > MaxOffset {
		return nil, status.Errorf(codes.InvalidArgument, "history: page %d is past %d results; narrow the query by tx.height", page, MaxOffset)
	}
	desc := req.OrderBy == txtypes.OrderBy_ORDER_BY_DESC
	rows, more, err := s.Store.Search(ctx, plan, desc, limit, offset)
	if err != nil {
		return nil, searchErr(err)
	}
	resps, txs, err := s.responses(ctx, rows)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	total := uint64(offset + len(rows))
	if more {
		total++
	}
	return &txtypes.GetTxsEventResponse{Txs: txs, TxResponses: resps, Total: total}, nil
}

// GetTx looks a transaction up by hash.
func (s *Server) GetTx(ctx context.Context, req *txtypes.GetTxRequest) (*txtypes.GetTxResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request cannot be nil")
	}
	if len(req.Hash) == 0 {
		return nil, status.Error(codes.InvalidArgument, "tx hash cannot be empty")
	}
	if _, err := hex.DecodeString(req.Hash); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	release, err := s.acquire()
	if err != nil {
		return nil, err
	}
	defer release()
	rows, _, err := s.Store.Search(ctx, Plan{Hash: strings.ToUpper(req.Hash)}, false, 1, 0)
	if err != nil {
		return nil, searchErr(err)
	}
	if len(rows) == 0 {
		// Not served from here doesn't mean it doesn't exist: the newest block
		// may not be written yet. Callers treat NotFound as "ask again later".
		return nil, status.Errorf(codes.NotFound, "tx not found: %s", req.Hash)
	}
	resps, txs, err := s.responses(ctx, rows)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &txtypes.GetTxResponse{Tx: txs[0], TxResponse: resps[0]}, nil
}

func searchErr(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		strings.Contains(err.Error(), "statement timeout") {
		return status.Error(codes.DeadlineExceeded, "history: search took too long; narrow it by tx.height")
	}
	return status.Error(codes.Unavailable, "history: "+err.Error())
}

// responses builds the SDK's TxResponse for each row, as x/auth/tx's
// mkTxResult does for a kv node: the decoded tx packed in an Any, the result,
// and the block's header time in RFC 3339.
func (s *Server) responses(ctx context.Context, rows []Row) ([]*sdk.TxResponse, []*txtypes.Tx, error) {
	heights := make([]int64, 0, len(rows))
	seen := map[int64]bool{}
	for _, r := range rows {
		if !seen[r.Height] {
			seen[r.Height] = true
			heights = append(heights, r.Height)
		}
	}
	times, err := s.Store.BlockTimes(ctx, heights)
	if err != nil {
		return nil, nil, err
	}
	resps := make([]*sdk.TxResponse, len(rows))
	txs := make([]*txtypes.Tx, len(rows))
	for i, r := range rows {
		var txr abci.TxResult
		if err := proto.Unmarshal(r.Result, &txr); err != nil {
			return nil, nil, fmt.Errorf("height %d index %d: %w", r.Height, r.Index, err)
		}
		t, ok := times[r.Height]
		if !ok {
			if s.Times == nil {
				return nil, nil, fmt.Errorf("no block time for height %d", r.Height)
			}
			if t, err = s.Times.BlockTime(ctx, r.Height); err != nil {
				return nil, nil, fmt.Errorf("block time %d: %w", r.Height, err)
			}
		}
		resTx := &coretypes.ResultTx{
			Hash:     cmttypes.Tx(txr.Tx).Hash(),
			Height:   txr.Height,
			Index:    txr.Index,
			TxResult: txr.Result,
			Tx:       txr.Tx,
		}
		decoded, err := s.TxConfig.TxDecoder()(txr.Tx)
		if err != nil {
			return nil, nil, fmt.Errorf("decode tx at %d/%d: %w", r.Height, r.Index, err)
		}
		withAny, ok := decoded.(interface{ AsAny() *codectypes.Any })
		if !ok {
			return nil, nil, fmt.Errorf("decoded tx %T has no AsAny", decoded)
		}
		anyTx := withAny.AsAny()
		protoTx, ok := anyTx.GetCachedValue().(*txtypes.Tx)
		if !ok {
			return nil, nil, fmt.Errorf("expected %T, got %T", txtypes.Tx{}, anyTx.GetCachedValue())
		}
		resps[i] = sdk.NewResponseResultTx(resTx, anyTx, t.Format(time.RFC3339))
		txs[i] = protoTx
	}
	return resps, txs, nil
}
