package guarded

import (
	"context"
	"fmt"
	"github.com/whoyoujoshin/aether/relayer"
	"io"
	"net/http"
	"time"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	rpchttp "github.com/cometbft/cometbft/rpc/client/http"
	jsonrpcclient "github.com/cometbft/cometbft/rpc/jsonrpc/client"
	cmttypes "github.com/cometbft/cometbft/types"
	"google.golang.org/grpc"

	sdk "github.com/cosmos/cosmos-sdk/types"
	clientutils "github.com/cosmos/ibc-go/v8/modules/core/02-client/client/utils"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"
	ibctm "github.com/cosmos/ibc-go/v8/modules/light-clients/07-tendermint"
)

// Everything a node answers is untrusted input. The other chain's RPC is
// a public endpoint someone else runs; what it says is checked on chain
// by the light client before it can move anything, but before that it is
// parsed here, in this process: by a standalone relayer, or by Helicase
// inside aetherd. The functions in this file read a node defensively: an
// answer with a missing header, a validator set CometBFT's own
// constructor panics on, a page count that never ends, a body that never
// ends or never comes, is an error, never a crash or a hang.

const (
	// maxValidatorPages bounds how many pages of a validator set are read
	// (100 a page): no chain has 10,000 validators.
	maxValidatorPages = 100
	// rpcAttemptTimeout bounds one RPC request, body included.
	rpcAttemptTimeout = 30 * time.Second
	// rpcMaxBody bounds one RPC answer. The largest honest ones are a
	// header with a few hundred validators' signatures and a page of
	// transactions with their events: a few megabytes.
	rpcMaxBody = 64 << 20
	// grpcCallTimeout bounds one gRPC call (account lookups, simulation,
	// broadcast; gRPC bounds the answer's size itself, 4 MiB).
	grpcCallTimeout = 45 * time.Second
)

// recovered turns a panic into an error at a boundary where the input
// came from a node. Use as: defer recovered(&err, "planning").
func recovered(err *error, what string) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("%s: a node's answer could not be handled (recovered from a panic: %v)", what, r)
	}
}

// Guarded runs f, turning a panic in it into an error: the backstop for
// code that reads a node (Helicase's cycle inside aetherd).
func Guarded(what string, f func() error) (err error) {
	defer recovered(&err, what)
	return f()
}

// headerInfo is what a planner needs from a block's header.
type headerInfo struct {
	ChainID string
	Time    time.Time
}

// headerAt reads the header of c's block at height.
func headerAt(c *relayer.Chain, height int64) (headerInfo, error) {
	sh, err := signedHeaderAt(c, height)
	if err != nil {
		return headerInfo{}, err
	}
	return headerInfo{ChainID: sh.Header.ChainID, Time: sh.Header.Time}, nil
}

// signedHeaderAt reads c's header and commit at height; both are there
// in what it returns.
func signedHeaderAt(c *relayer.Chain, height int64) (*cmttypes.SignedHeader, error) {
	node, err := c.ClientCtx.GetNode()
	if err != nil {
		return nil, err
	}
	res, err := node.Commit(context.Background(), &height)
	if err != nil {
		return nil, fmt.Errorf("%s: header %d: %w", c.Name, height, err)
	}
	if res == nil || res.SignedHeader.Header == nil || res.SignedHeader.Commit == nil {
		return nil, fmt.Errorf("%s: header %d: the node answered without a header or commit", c.Name, height)
	}
	if res.SignedHeader.Header.Height != height || res.SignedHeader.Commit.Height != height {
		return nil, fmt.Errorf("%s: header %d: the node answered with height %d (commit %d)", c.Name, height,
			res.SignedHeader.Header.Height, res.SignedHeader.Commit.Height)
	}
	return &res.SignedHeader, nil
}

// checkedValidatorSet builds a validator set from what a node listed,
// refusing every list cmttypes.NewValidatorSet would panic on (a nil
// entry, a duplicate, a power that is zero, negative or overflows).
func checkedValidatorSet(vals []*cmttypes.Validator) (set *cmttypes.ValidatorSet, err error) {
	defer recovered(&err, "validator set")
	if len(vals) == 0 {
		return nil, fmt.Errorf("empty validator set")
	}
	seen := make(map[string]bool, len(vals))
	var total int64
	for i, v := range vals {
		if v == nil {
			return nil, fmt.Errorf("validator %d is null", i)
		}
		if err := v.ValidateBasic(); err != nil {
			return nil, fmt.Errorf("validator %d: %w", i, err)
		}
		if v.VotingPower <= 0 {
			return nil, fmt.Errorf("validator %d has voting power %d", i, v.VotingPower)
		}
		if seen[string(v.Address)] {
			return nil, fmt.Errorf("validator %X is listed twice", v.Address)
		}
		seen[string(v.Address)] = true
		if total += v.VotingPower; total > cmttypes.MaxTotalVotingPower {
			return nil, fmt.Errorf("total voting power exceeds %d", cmttypes.MaxTotalVotingPower)
		}
	}
	set = cmttypes.NewValidatorSet(vals)
	if set == nil || set.IsNilOrEmpty() {
		return nil, fmt.Errorf("empty validator set")
	}
	return set, nil
}

// validatorSetAt reads c's validator set at height, a bounded number of
// pages, and checks it before building it.
func validatorSetAt(c *relayer.Chain, height int64) (*cmttypes.ValidatorSet, error) {
	node, err := c.ClientCtx.GetNode()
	if err != nil {
		return nil, err
	}
	var vals []*cmttypes.Validator
	complete := false
	for page := 1; page <= maxValidatorPages; page++ {
		perPage := 100
		res, err := node.Validators(context.Background(), &height, &page, &perPage)
		if err != nil {
			return nil, fmt.Errorf("%s: validators at %d: %w", c.Name, height, err)
		}
		if res == nil || len(res.Validators) == 0 {
			break // an empty page ends it, whatever total the node claims
		}
		vals = append(vals, res.Validators...)
		if len(vals) >= res.Total {
			complete = true
			break
		}
	}
	if !complete {
		return nil, fmt.Errorf("%s: validators at %d: the node listed %d and never completed the set", c.Name, height, len(vals))
	}
	set, err := checkedValidatorSet(vals)
	if err != nil {
		return nil, fmt.Errorf("%s: validators at %d: %w", c.Name, height, err)
	}
	return set, nil
}

func validatorSetProtoAt(c *relayer.Chain, height int64) (*cmtproto.ValidatorSet, *cmttypes.ValidatorSet, error) {
	set, err := validatorSetAt(c, height)
	if err != nil {
		return nil, nil, err
	}
	p, err := set.ToProto()
	if err != nil {
		return nil, nil, fmt.Errorf("%s: validators at %d: %w", c.Name, height, err)
	}
	return p, set, nil
}

// tendermintHeaderAt is ibc-go's QueryTendermintHeader for one height,
// reading the node defensively: a 07-tendermint header (signed header
// and the validator set that signed it) for c's block at height.
func tendermintHeaderAt(c *relayer.Chain, height int64) (ibctm.Header, *cmttypes.Commit, error) {
	sh, err := signedHeaderAt(c, height)
	if err != nil {
		return ibctm.Header{}, nil, err
	}
	vals, _, err := validatorSetProtoAt(c, height)
	if err != nil {
		return ibctm.Header{}, nil, err
	}
	return ibctm.Header{SignedHeader: sh.ToProto(), ValidatorSet: vals}, sh.Commit, nil
}

// ClientUpdate builds a MsgUpdateClient moving dst's client clientID
// (which tracks src) towards src's current tip, and returns the height
// it moves it to: the height every proof for this step must be queried
// at. The message names signer. It is UpdateClientMsg reading both nodes defensively: nothing a
// node answers makes it panic or loop.
func ClientUpdate(src, dst *relayer.Chain, clientID, signer string) (msg sdk.Msg, at clienttypes.Height, err error) {
	defer recovered(&err, "client update")
	csResp, err := clientutils.QueryClientState(dst.ClientCtx, clientID, false)
	if err != nil {
		return nil, clienttypes.Height{}, fmt.Errorf("%s: querying client %s: %w", dst.Name, clientID, err)
	}
	if csResp == nil || csResp.ClientState == nil {
		return nil, clienttypes.Height{}, fmt.Errorf("%s: client %s: the node answered without a client state", dst.Name, clientID)
	}
	var cs ibcexported.ClientState
	if err := dst.ClientCtx.InterfaceRegistry.UnpackAny(csResp.ClientState, &cs); err != nil {
		return nil, clienttypes.Height{}, err
	}
	tmCS, ok := cs.(*ibctm.ClientState)
	if !ok {
		return nil, clienttypes.Height{}, fmt.Errorf("%s: client %s is %T, not 07-tendermint", dst.Name, clientID, cs)
	}
	trusted := tmCS.LatestHeight

	height, err := src.LatestHeight()
	if err != nil {
		return nil, clienttypes.Height{}, fmt.Errorf("%s: %w", src.Name, err)
	}
	if uint64(height) <= trusted.RevisionHeight {
		return nil, clienttypes.Height{}, fmt.Errorf("%s: tip %d not past %s's trusted height %s", src.Name, height, clientID, trusted)
	}
	header, tipCommit, err := tendermintHeaderAt(src, height)
	if err != nil {
		return nil, clienttypes.Height{}, err
	}

	// The trusted validators are the set that signed the block after the
	// trusted height: 07-tendermint checks them against the trusted
	// consensus state's NextValidatorsHash.
	trustedVals, trustedSet, err := validatorSetProtoAt(src, int64(trusted.RevisionHeight)+1)
	if err != nil {
		return nil, clienttypes.Height{}, err
	}

	// If the trusted set can't vouch for the tip, update to the highest
	// height it can (bisect.go).
	trustLevel := tmCS.TrustLevel.ToTendermint()
	pick, err := pickUpdateHeight(int64(trusted.RevisionHeight), height, func(h int64) (ok bool, err error) {
		defer recovered(&err, "checking a commit")
		commit := tipCommit
		if h != height {
			sh, err := signedHeaderAt(src, h)
			if err != nil {
				return false, err
			}
			commit = sh.Commit
		}
		return trustedSigned(tmCS.ChainId, trustedSet, commit, trustLevel), nil
	})
	if err != nil {
		return nil, clienttypes.Height{}, fmt.Errorf("%s: client %s: %w", src.Name, clientID, err)
	}
	if pick != height {
		height = pick
		if header, _, err = tendermintHeaderAt(src, height); err != nil {
			return nil, clienttypes.Height{}, err
		}
	}

	header.TrustedHeight = trusted
	header.TrustedValidators = trustedVals
	if err := header.ValidateBasic(); err != nil {
		return nil, clienttypes.Height{}, fmt.Errorf("%s: header %d is not one a client would take: %w", src.Name, height, err)
	}
	update, err := clienttypes.NewMsgUpdateClient(clientID, &header, signer)
	if err != nil {
		return nil, clienttypes.Height{}, err
	}
	return update, clienttypes.NewHeight(clienttypes.ParseChainID(tmCS.ChainId), uint64(height)), nil
}

// boundedTransport bounds one HTTP request to a node: how long it may
// take, body included, and how large its answer may be. Without it a
// node that accepts a connection and never answers holds a cycle for
// ever, and one that answers without end fills the process's memory.
type boundedTransport struct {
	base    http.RoundTripper
	timeout time.Duration
	maxBody int64
}

func (t boundedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(req.Context(), t.timeout)
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &boundedBody{rc: resp.Body, left: t.maxBody, cancel: cancel}
	return resp, nil
}

type boundedBody struct {
	rc     io.ReadCloser
	left   int64
	cancel context.CancelFunc
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, fmt.Errorf("the node's answer is larger than %d bytes", int64(rpcMaxBody))
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.rc.Read(p)
	b.left -= int64(n)
	return n, err
}

func (b *boundedBody) Close() error {
	err := b.rc.Close()
	b.cancel()
	return err
}

// boundedRPC is an RPC client for rpcAddr whose every request is bounded
// in time and size; with retry, a request the gateway refused is retried
// as NewChain's are (retry.go).
func boundedRPC(rpcAddr string, retry bool) (*rpchttp.HTTP, error) {
	httpClient, err := jsonrpcclient.DefaultHTTPClient(rpcAddr)
	if err != nil {
		return nil, err
	}
	var rt http.RoundTripper = boundedTransport{base: httpClient.Transport, timeout: rpcAttemptTimeout, maxBody: rpcMaxBody}
	if retry {
		rt = retryTransport{base: rt, waits: retryWaits}
	}
	httpClient.Transport = rt
	return rpchttp.NewWithClient(rpcAddr, "/websocket", httpClient)
}

// Bound replaces c's RPC client (and its gRPC connection, if grpcAddr is
// given) with ones whose every request is bounded in time and in the
// size of the answer. A relayer calls it on each chain right after
// NewChain or NewReadOnlyChain.
func Bound(c *relayer.Chain, rpcAddr, grpcAddr string) error {
	retry := c.ClientCtx.GRPCClient != nil // NewChain's chains retry; read-only ones never did
	rpcClient, err := boundedRPC(rpcAddr, retry)
	if err != nil {
		return fmt.Errorf("%s: rpc %s: %w", c.Name, rpcAddr, err)
	}
	c.ClientCtx = c.ClientCtx.WithClient(rpcClient)
	if grpcAddr == "" {
		return nil
	}
	target, creds := grpcDial(grpcAddr)
	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(creds),
		grpc.WithChainUnaryInterceptor(retryUnary(retryWaits), timeoutUnary(grpcCallTimeout))) // each try has its own deadline
	if err != nil {
		return fmt.Errorf("%s: dialing grpc %s: %w", c.Name, grpcAddr, err)
	}
	c.ClientCtx = c.ClientCtx.WithGRPCClient(conn)
	return nil
}

// timeoutUnary gives every gRPC call without a deadline one.
func timeoutUnary(d time.Duration) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if _, ok := ctx.Deadline(); !ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, d)
			defer cancel()
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
