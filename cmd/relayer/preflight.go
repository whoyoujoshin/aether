package main

// -preflight: read both chains before a handshake, sign nothing. It
// answers what docs/INJECTIVE-MAINNET.md step 0 asks of a counterparty's
// endpoints (the right chain, caught up, history kept, transactions
// indexed, IBC and transfers open, its gas price), and on Aether whether
// a path to that chain already exists, so a second handshake isn't run
// by mistake (each run opens a new client, connection and channel).

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"

	nodeservice "github.com/cosmos/cosmos-sdk/client/grpc/node"
	"github.com/cosmos/cosmos-sdk/types/query"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	connectiontypes "github.com/cosmos/ibc-go/v8/modules/core/03-connection/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"
	ibctm "github.com/cosmos/ibc-go/v8/modules/light-clients/07-tendermint"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/counterparty"
	"github.com/whoyoujoshin/aether/relayer"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/inflowcap"
)

// check is one line of the preflight report.
type check struct {
	chain  string
	name   string
	status string // "ok", "warn" or "FAIL"
	detail string
}

const (
	statusOK   = "ok"
	statusWarn = "warn"
	statusFail = "FAIL"
)

// Thresholds. A block older than maxTipAge means the endpoint is stuck
// or the chain halted; txScanBlocks is how far back to look for a block
// with transactions, to test the index with an exact query.
const (
	maxTipAge    = 2 * time.Minute
	txScanBlocks = 200
)

// preflight runs every check and returns them in report order. now is
// the wall clock (a parameter so the report's ages are testable).
func preflight(ctx context.Context, aether, cparty *relayer.Chain, cpartyGRPC grpc.ClientConnInterface, now time.Time) []check {
	var out []check
	add := func(c check) { out = append(out, c) }

	unbonding := time.Duration(0)
	for _, c := range chainChecks(ctx, cparty, now) {
		add(c)
	}
	if res, err := relayer.StakingUnbondingPeriod(cparty); err != nil {
		add(check{cparty.Name, "unbonding period", statusFail, err.Error()})
	} else {
		unbonding = res
		add(check{cparty.Name, "unbonding period", statusOK, fmt.Sprintf("%s, so Aether's client of it trusts for %s (two thirds)",
			roundDuration(res), roundDuration(res*2/3))})
	}
	add(historyCheck(ctx, cparty, now, unbonding*2/3))
	add(clientParamsCheck(ctx, cparty))
	add(transferParamsCheck(ctx, cparty))
	if cpartyGRPC == nil {
		add(check{cparty.Name, "grpc", statusFail, "no gRPC address given (-cparty-grpc): outbound needs it for accounts and gas"})
	} else {
		add(grpcCheck(ctx, cparty.Name, cpartyGRPC))
	}

	for _, c := range chainChecks(ctx, aether, now) {
		add(c)
	}
	for _, c := range existingPaths(ctx, aether, cparty.ChainID, now) {
		add(c)
	}
	return out
}

// chainChecks: the endpoint serves the chain it should, is caught up, and
// answers exact transaction searches (Helicase, inbound and outbound find
// packets that way; range searches time out on public nodes and aren't
// used).
func chainChecks(ctx context.Context, c *relayer.Chain, now time.Time) []check {
	node, err := c.ClientCtx.GetNode()
	if err != nil {
		return []check{{c.Name, "rpc", statusFail, err.Error()}}
	}
	st, err := node.Status(ctx)
	if err != nil {
		return []check{{c.Name, "rpc", statusFail, err.Error()}}
	}
	var out []check
	if st.NodeInfo.Network != c.ChainID {
		out = append(out, check{c.Name, "chain id", statusFail, fmt.Sprintf("the endpoint serves %q, not %q", st.NodeInfo.Network, c.ChainID)})
		return out
	}
	out = append(out, check{c.Name, "chain id", statusOK, c.ChainID})
	age := now.Sub(st.SyncInfo.LatestBlockTime)
	switch {
	case st.SyncInfo.CatchingUp:
		out = append(out, check{c.Name, "tip", statusFail, fmt.Sprintf("the node is catching up (at %d)", st.SyncInfo.LatestBlockHeight)})
	case age > maxTipAge:
		out = append(out, check{c.Name, "tip", statusFail, fmt.Sprintf("newest block %d is %s old", st.SyncInfo.LatestBlockHeight, roundDuration(age))})
	default:
		out = append(out, check{c.Name, "tip", statusOK, fmt.Sprintf("%d, %s old", st.SyncInfo.LatestBlockHeight, roundDuration(age))})
	}
	out = append(out, txIndexCheck(ctx, c, st.SyncInfo.LatestBlockHeight))
	return out
}

// txIndexCheck finds a recent block with transactions and asks the index
// for them by exact height.
func txIndexCheck(ctx context.Context, c *relayer.Chain, tip int64) check {
	node, err := c.ClientCtx.GetNode()
	if err != nil {
		return check{c.Name, "tx index", statusFail, err.Error()}
	}
	for h := tip; h > tip-txScanBlocks && h > 0; h-- {
		hh := h
		b, err := node.Block(ctx, &hh)
		if err != nil {
			return check{c.Name, "tx index", statusFail, fmt.Sprintf("block %d: %v", h, err)}
		}
		if len(b.Block.Data.Txs) == 0 {
			continue
		}
		page, per := 1, 1
		res, err := node.TxSearch(ctx, fmt.Sprintf("tx.height=%d", h), false, &page, &per, "asc")
		if err != nil {
			return check{c.Name, "tx index", statusFail, fmt.Sprintf("tx_search tx.height=%d: %v", h, err)}
		}
		if res.TotalCount == 0 {
			return check{c.Name, "tx index", statusFail, fmt.Sprintf("block %d has %d transactions, the index finds none: this node doesn't index transactions", h, len(b.Block.Data.Txs))}
		}
		return check{c.Name, "tx index", statusOK, fmt.Sprintf("tx_search tx.height=%d found %d", h, res.TotalCount)}
	}
	return check{c.Name, "tx index", statusWarn, fmt.Sprintf("no transactions in the last %d blocks to test the index with", txScanBlocks)}
}

// historyCheck: how far back the endpoint serves blocks and validator
// sets. Updating a client after an outage needs the validator set at its
// last trusted height, so an endpoint keeping less than the client's
// trusting period can strand it (the testnet's lesson: a pruned sentry
// couldn't serve the set Aether's client needed after a week down).
func historyCheck(ctx context.Context, c *relayer.Chain, now time.Time, trusting time.Duration) check {
	node, err := c.ClientCtx.GetNode()
	if err != nil {
		return check{c.Name, "history", statusFail, err.Error()}
	}
	st, err := node.Status(ctx)
	if err != nil {
		return check{c.Name, "history", statusFail, err.Error()}
	}
	earliest := st.SyncInfo.EarliestBlockHeight
	if earliest < 1 {
		earliest = 1
	}
	earliestTime := st.SyncInfo.EarliestBlockTime
	// The earliest block's own validator set may already be pruned on
	// some nodes; the next one is what a client update would ask for.
	probe := earliest + 1
	page, per := 1, 1
	if _, err := node.Validators(ctx, &probe, &page, &per); err != nil {
		// Some pruned nodes (Polkachu's Injective RPC, 2026-12-19) report
		// earliest_block_height 1 in /status while their store starts much
		// later; the error names the real lowest height, so read from there.
		lowest, ok := lowestHeightFromErr(err)
		if !ok || lowest <= earliest {
			return check{c.Name, "history", statusWarn, fmt.Sprintf("earliest block %d, but its validator set doesn't answer: %v", earliest, err)}
		}
		earliest, probe = lowest, lowest+1
		if _, err := node.Validators(ctx, &probe, &page, &per); err != nil {
			return check{c.Name, "history", statusWarn, fmt.Sprintf("status says block %d, but the store starts at %d and its validator set doesn't answer: %v", st.SyncInfo.EarliestBlockHeight, lowest, err)}
		}
		b, err := node.Block(ctx, &probe)
		if err != nil || b.Block == nil {
			return check{c.Name, "history", statusWarn, fmt.Sprintf("status says block %d, but the store starts at %d and block %d doesn't answer: %v", st.SyncInfo.EarliestBlockHeight, lowest, probe, err)}
		}
		earliestTime = b.Block.Time
	}
	kept := now.Sub(earliestTime)
	detail := fmt.Sprintf("from block %d (%s, %s back)", earliest, earliestTime.UTC().Format(time.RFC3339), roundDuration(kept))
	if earliest <= 1 {
		detail = "the whole chain (from block 1)"
	}
	if trusting > 0 && kept < trusting && earliest > 1 {
		return check{c.Name, "history", statusWarn, detail + fmt.Sprintf(": less than the %s a client of it trusts for; after an outage that long it may not be updatable from this endpoint", roundDuration(trusting))}
	}
	return check{c.Name, "history", statusOK, detail}
}

// lowestHeightRe matches CometBFT's "height N is not available, lowest
// height is M" (rpc/core/env.go getHeight).
var lowestHeightRe = regexp.MustCompile(`lowest height is (\d+)`)

func lowestHeightFromErr(err error) (int64, bool) {
	if err == nil {
		return 0, false
	}
	m := lowestHeightRe.FindStringSubmatch(err.Error())
	if m == nil {
		return 0, false
	}
	h, perr := strconv.ParseInt(m[1], 10, 64)
	return h, perr == nil && h > 0
}

func clientParamsCheck(ctx context.Context, c *relayer.Chain) check {
	res, err := clienttypes.NewQueryClient(c.ClientCtx).ClientParams(ctx, &clienttypes.QueryClientParamsRequest{})
	if err != nil {
		return check{c.Name, "ibc clients", statusFail, err.Error()}
	}
	for _, t := range res.Params.AllowedClients {
		if t == ibcexported.Tendermint || t == clienttypes.AllowAllClients {
			return check{c.Name, "ibc clients", statusOK, fmt.Sprintf("allowed: %v", res.Params.AllowedClients)}
		}
	}
	return check{c.Name, "ibc clients", statusFail, fmt.Sprintf("07-tendermint isn't allowed (allowed: %v)", res.Params.AllowedClients)}
}

func transferParamsCheck(ctx context.Context, c *relayer.Chain) check {
	res, err := transfertypes.NewQueryClient(c.ClientCtx).Params(ctx, &transfertypes.QueryParamsRequest{})
	if err != nil {
		return check{c.Name, "transfers", statusFail, err.Error()}
	}
	if res.Params == nil || !res.Params.SendEnabled || !res.Params.ReceiveEnabled {
		return check{c.Name, "transfers", statusFail, fmt.Sprintf("send or receive is off: %+v", res.Params)}
	}
	return check{c.Name, "transfers", statusOK, "sending and receiving on"}
}

// grpcCheck: outbound looks accounts up and simulates gas over gRPC. The
// node's minimum gas price, when it publishes one, is what
// -cparty-gas-prices must meet.
func grpcCheck(ctx context.Context, name string, conn grpc.ClientConnInterface) check {
	if _, err := authtypes.NewQueryClient(conn).Params(ctx, &authtypes.QueryParamsRequest{}); err != nil {
		return check{name, "grpc", statusFail, err.Error()}
	}
	cfg, err := nodeservice.NewServiceClient(conn).Config(ctx, &nodeservice.ConfigRequest{})
	if err != nil || cfg.MinimumGasPrice == "" {
		return check{name, "grpc", statusOK, "answers (the node doesn't publish its minimum gas price: read it from the chain's docs)"}
	}
	return check{name, "grpc", statusOK, "answers; this node's minimum gas price is " + cfg.MinimumGasPrice}
}

// existingPaths lists Aether's clients of the counterparty's chain ID and
// the open transfer channels over them, with what the inflow cap lets in
// on each. Any found means a handshake would open a second path.
func existingPaths(ctx context.Context, aether *relayer.Chain, cpartyChainID string, now time.Time) []check {
	var out []check
	var clients []string
	var next []byte
	for {
		res, err := clienttypes.NewQueryClient(aether.ClientCtx).ClientStates(ctx, &clienttypes.QueryClientStatesRequest{
			Pagination: &query.PageRequest{Key: next, Limit: 200},
		})
		if err != nil {
			return []check{{aether.Name, "existing paths", statusFail, err.Error()}}
		}
		for _, cs := range res.ClientStates {
			var state ibcexported.ClientState
			if err := aether.ClientCtx.InterfaceRegistry.UnpackAny(cs.ClientState, &state); err != nil {
				continue
			}
			if tm, ok := state.(*ibctm.ClientState); ok && tm.ChainId == cpartyChainID {
				clients = append(clients, cs.ClientId)
			}
		}
		if res.Pagination == nil || len(res.Pagination.NextKey) == 0 {
			break
		}
		next = res.Pagination.NextKey
	}
	if len(clients) == 0 {
		return []check{{aether.Name, "existing paths", statusOK, "no client of " + cpartyChainID + " yet: a handshake opens the first path"}}
	}

	caps := map[string][]string{}
	if res, err := inflowcap.NewQueryClient(aether.ClientCtx).Caps(ctx, &inflowcap.QueryCapsRequest{}); err == nil {
		for _, c := range res.Caps {
			caps[c.Entry.ChannelId] = append(caps[c.Entry.ChannelId], fmt.Sprintf("%s cap %s, room %s", c.Entry.Denom, c.Entry.Cap, c.Room))
		}
	}
	for _, id := range clients {
		expiry := "expiry unknown"
		if t, err := relayer.ClientExpiry(aether, id); err == nil {
			if t.Before(now) {
				expiry = "expired " + t.UTC().Format(time.RFC3339)
			} else {
				expiry = "trusted until " + t.UTC().Format(time.RFC3339)
			}
		}
		channels, err := transferChannelsOver(ctx, aether, id)
		if err != nil {
			out = append(out, check{aether.Name, "existing paths", statusWarn, fmt.Sprintf("%s follows %s (%s); its channels: %v", id, cpartyChainID, expiry, err)})
			continue
		}
		if len(channels) == 0 {
			out = append(out, check{aether.Name, "existing paths", statusWarn, fmt.Sprintf("%s follows %s (%s), with no open transfer channel", id, cpartyChainID, expiry)})
			continue
		}
		for _, ch := range channels {
			listed := "the inflow cap lets nothing in on it"
			if l := caps[ch.ChannelId]; len(l) > 0 {
				listed = fmt.Sprintf("the inflow cap lists %v", l)
			}
			out = append(out, check{aether.Name, "existing paths", statusWarn, fmt.Sprintf(
				"%s follows %s (%s): %s/%s on %s to %s on the other side; %s. A handshake would open a second path",
				id, cpartyChainID, expiry, ch.PortId, ch.ChannelId, ch.ConnectionHops[0], ch.Counterparty.ChannelId, listed)})
		}
	}
	return out
}

// transferChannelsOver is every open transfer channel on a connection
// over clientID.
func transferChannelsOver(ctx context.Context, c *relayer.Chain, clientID string) ([]*channeltypes.IdentifiedChannel, error) {
	conns, err := connectiontypes.NewQueryClient(c.ClientCtx).ClientConnections(ctx, &connectiontypes.QueryClientConnectionsRequest{ClientId: clientID})
	if err != nil {
		// No connection on the client is reported as not found.
		return nil, nil //nolint:nilerr
	}
	var out []*channeltypes.IdentifiedChannel
	for _, conn := range conns.ConnectionPaths {
		res, err := channeltypes.NewQueryClient(c.ClientCtx).ConnectionChannels(ctx, &channeltypes.QueryConnectionChannelsRequest{
			Connection: conn, Pagination: &query.PageRequest{Limit: 1000},
		})
		if err != nil {
			return nil, fmt.Errorf("channels on %s: %w", conn, err)
		}
		for _, ch := range res.Channels {
			if ch.State == channeltypes.OPEN && ch.PortId == transfertypes.PortID {
				out = append(out, ch)
			}
		}
	}
	return out, nil
}

// printPreflight writes the report and returns an error if any check
// failed.
func printPreflight(checks []check) error {
	failed := 0
	for _, c := range checks {
		fmt.Printf("%-4s  %-12s  %-16s  %s\n", c.status, c.chain, c.name, c.detail)
		if c.status == statusFail {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d check(s) failed", failed)
	}
	fmt.Println("preflight passed: nothing above failed (read each warn before opening the path)")
	return nil
}

func roundDuration(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%.1f days", d.Hours()/24)
	case d >= time.Hour:
		return d.Round(time.Minute).String()
	default:
		return d.Round(time.Second).String()
	}
}

// runPreflight is -preflight: read-only chains on both sides (no keyring),
// the counterparty's gRPC dialed as outbound dials it.
func runPreflight(aetherRPC, aetherChainID, cpartyRPC, cpartyGRPC, cpartyChainID, cpartyBech32 string) {
	aetherEnc := app.MakeEncodingConfig()
	aether, err := relayer.NewReadOnlyChain("aether", aetherRPC, aetherChainID, aetherEnc.Codec, aetherEnc.TxConfig)
	if err != nil {
		log.Fatalf("aether: %v", err)
	}
	cpartyEnc := counterparty.MakeEncodingConfig(cpartyBech32)
	cparty, err := relayer.NewReadOnlyChain(cpartyChainID, cpartyRPC, cpartyChainID, cpartyEnc.Codec, cpartyEnc.TxConfig)
	if err != nil {
		log.Fatalf("counterparty: %v", err)
	}
	var conn grpc.ClientConnInterface
	if cpartyGRPC != "" {
		target := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(cpartyGRPC, "https://"), "http://"), "/")
		if strings.HasPrefix(cpartyGRPC, "https://") && !strings.Contains(target, ":") {
			target += ":443"
		}
		cc, err := grpc.NewClient(target, grpc.WithTransportCredentials(wallet.GRPCCredentials(target)))
		if err != nil {
			log.Fatalf("counterparty grpc %s: %v", cpartyGRPC, err)
		}
		defer cc.Close()
		conn = cc
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	fmt.Printf("preflight: aether %s at %s, %s at %s (gRPC %s)\n", aetherChainID, aetherRPC, cpartyChainID, cpartyRPC, cpartyGRPC)
	if err := printPreflight(preflight(ctx, aether, cparty, conn, time.Now())); err != nil {
		log.Fatal(err)
	}
}
