package guarded

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtmath "github.com/cometbft/cometbft/libs/math"
	cmttypes "github.com/cometbft/cometbft/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	clientutils "github.com/cosmos/ibc-go/v8/modules/core/02-client/client/utils"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	connectiontypes "github.com/cosmos/ibc-go/v8/modules/core/03-connection/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"
	ibctm "github.com/cosmos/ibc-go/v8/modules/light-clients/07-tendermint"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/whoyoujoshin/aether/relayer"
)

// The functions in this file follow package relayer's unexported ones of
// the same names (plan.go, packet.go, bisect.go, chain.go), reading a
// node's answer defensively. They live here, and not there, because
// aetherd links package relayer (Helicase), and this package ships to
// the standalone relayers without changing aetherd.

// trustedSigned reports whether trustLevel of trusted signed commit.
func trustedSigned(chainID string, trusted *cmttypes.ValidatorSet, commit *cmttypes.Commit, trustLevel cmtmath.Fraction) bool {
	if trusted == nil || commit == nil {
		return false
	}
	return trusted.VerifyCommitLightTrusting(chainID, commit, trustLevel) == nil
}

// pickUpdateHeight returns the height to update a client trusted at
// trusted to, given the other chain's tip: the tip if signedOK accepts
// it, otherwise the first of tip's halfway points down towards trusted
// that it accepts. trusted+1 is always acceptable (the trusted set
// signed it), so it ends there at worst. It asks signedOK at most about
// 64 times.
func pickUpdateHeight(trusted, tip int64, signedOK func(h int64) (bool, error)) (int64, error) {
	lo, h := trusted, tip
	for h > lo {
		ok, err := signedOK(h)
		if err != nil {
			return 0, err
		}
		if ok {
			return h, nil
		}
		next := lo + (h-lo)/2
		if next == lo && h > lo+1 {
			next = lo + 1
		}
		if next >= h {
			break
		}
		h = next
	}
	return 0, fmt.Errorf("no height after %d that the trusted validators signed", trusted)
}

func refreshThreshold(trustingPeriod, refreshAfter time.Duration) time.Duration {
	t := trustingPeriod / 3
	if refreshAfter > 0 && refreshAfter < t {
		return refreshAfter
	}
	return t
}

// needsRefresh reports whether dst's client is due an update with
// nothing to relay: its newest consensus state is older than the
// threshold. When that can't be read, it is.
func needsRefresh(dst *relayer.Chain, clientID string, cs *ibctm.ClientState, now time.Time, refreshAfter time.Duration) bool {
	res, err := clientutils.QueryConsensusStateABCI(dst.ClientCtx, clientID, cs.LatestHeight)
	if err != nil || res == nil || res.ConsensusState == nil {
		return true
	}
	var cons ibcexported.ConsensusState
	if err := dst.ClientCtx.InterfaceRegistry.UnpackAny(res.ConsensusState, &cons); err != nil {
		return true
	}
	tmCons, ok := cons.(*ibctm.ConsensusState)
	if !ok || tmCons == nil {
		return true
	}
	return now.Sub(tmCons.Timestamp) > refreshThreshold(cs.TrustingPeriod, refreshAfter)
}

func clientStateOf(dst *relayer.Chain, clientID string) (*ibctm.ClientState, error) {
	res, err := clientutils.QueryClientState(dst.ClientCtx, clientID, false)
	if err != nil {
		return nil, fmt.Errorf("%s: client %s: %w", dst.Name, clientID, err)
	}
	if res == nil || res.ClientState == nil {
		return nil, fmt.Errorf("%s: client %s: the node answered without a client state", dst.Name, clientID)
	}
	var cs ibcexported.ClientState
	if err := dst.ClientCtx.InterfaceRegistry.UnpackAny(res.ClientState, &cs); err != nil {
		return nil, err
	}
	tmCS, ok := cs.(*ibctm.ClientState)
	if !ok || tmCS == nil {
		return nil, fmt.Errorf("%s: client %s is %T, not 07-tendermint", dst.Name, clientID, cs)
	}
	return tmCS, nil
}

// openChannels is every open channel on a connection over the client.
func openChannels(ctx context.Context, dst *relayer.Chain, clientID string) ([]*channeltypes.IdentifiedChannel, error) {
	conns, err := connectiontypes.NewQueryClient(dst.ClientCtx).ClientConnections(ctx,
		&connectiontypes.QueryClientConnectionsRequest{ClientId: clientID})
	if err != nil {
		return nil, fmt.Errorf("%s: connections on client %s: %w", dst.Name, clientID, err)
	}
	var out []*channeltypes.IdentifiedChannel
	for _, conn := range conns.ConnectionPaths {
		res, err := channeltypes.NewQueryClient(dst.ClientCtx).ConnectionChannels(ctx,
			&channeltypes.QueryConnectionChannelsRequest{Connection: conn, Pagination: &query.PageRequest{Limit: 1000}})
		if err != nil {
			return nil, fmt.Errorf("%s: channels on %s: %w", dst.Name, conn, err)
		}
		for _, ch := range res.Channels {
			if ch != nil && ch.State == channeltypes.OPEN {
				out = append(out, ch)
			}
		}
	}
	return out, nil
}

func commitmentSeqs(states []*channeltypes.PacketState) []uint64 {
	seqs := make([]uint64, 0, len(states))
	for _, s := range states {
		if s != nil {
			seqs = append(seqs, s.Sequence)
		}
	}
	return seqs
}

// packetFromEvent rebuilds a packet from the attributes of the first
// eventType event.
func packetFromEvent(events []abci.Event, eventType string) (channeltypes.Packet, error) {
	get := func(key string) (string, error) {
		return relayer.EventAttr(events, eventType, key)
	}
	var (
		p   channeltypes.Packet
		err error
		v   string
	)
	if v, err = get(channeltypes.AttributeKeyDataHex); err != nil {
		return p, err
	}
	if p.Data, err = hex.DecodeString(v); err != nil {
		return p, err
	}
	if v, err = get(channeltypes.AttributeKeySequence); err != nil {
		return p, err
	}
	if p.Sequence, err = strconv.ParseUint(v, 10, 64); err != nil {
		return p, err
	}
	if v, err = get(channeltypes.AttributeKeyTimeoutHeight); err != nil {
		return p, err
	}
	if p.TimeoutHeight, err = clienttypes.ParseHeight(v); err != nil {
		return p, err
	}
	if v, err = get(channeltypes.AttributeKeyTimeoutTimestamp); err != nil {
		return p, err
	}
	if p.TimeoutTimestamp, err = strconv.ParseUint(v, 10, 64); err != nil {
		return p, err
	}
	for _, f := range []struct {
		key string
		dst *string
	}{
		{channeltypes.AttributeKeySrcPort, &p.SourcePort},
		{channeltypes.AttributeKeySrcChannel, &p.SourceChannel},
		{channeltypes.AttributeKeyDstPort, &p.DestinationPort},
		{channeltypes.AttributeKeyDstChannel, &p.DestinationChannel},
	} {
		if *f.dst, err = get(f.key); err != nil {
			return p, err
		}
	}
	return p, nil
}

// findEvent searches c's transaction index for the newest transaction
// with an eventType event carrying every one of attrs, and returns that
// event.
func findEvent(c *relayer.Chain, eventType string, attrs map[string]string) (abci.Event, error) {
	node, err := c.ClientCtx.GetNode()
	if err != nil {
		return abci.Event{}, err
	}
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		keys = append(keys, k)
	}
	sortStrings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s.%s='%s'", eventType, k, attrs[k]))
	}
	q := strings.Join(parts, " AND ")
	page, perPage := 1, 10
	res, err := node.TxSearch(context.Background(), q, false, &page, &perPage, "desc")
	if err != nil {
		return abci.Event{}, fmt.Errorf("%s: searching %s: %w", c.Name, q, err)
	}
	if res != nil {
		for _, tx := range res.Txs {
			if tx == nil || tx.TxResult.Code != 0 {
				continue
			}
			if ev, ok := matchEvent(tx.TxResult.Events, eventType, attrs); ok {
				return ev, nil
			}
		}
	}
	return abci.Event{}, fmt.Errorf("%s: no transaction with %s", c.Name, q)
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// grpcDial turns a gRPC address into a dial target and transport
// credentials, as package relayer's does: "https://host[:port]" and any
// "host:443" use TLS; "http://host:port" and any other "host:port" stay
// plaintext.
func grpcDial(addr string) (string, credentials.TransportCredentials) {
	tlsCreds := credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	switch {
	case strings.HasPrefix(addr, "https://"):
		host := strings.TrimSuffix(strings.TrimPrefix(addr, "https://"), "/")
		if _, _, err := net.SplitHostPort(host); err != nil {
			host = net.JoinHostPort(host, "443")
		}
		return host, tlsCreds
	case strings.HasPrefix(addr, "http://"):
		return strings.TrimSuffix(strings.TrimPrefix(addr, "http://"), "/"), insecure.NewCredentials()
	case strings.HasSuffix(addr, ":443"):
		return addr, tlsCreds
	default:
		return addr, insecure.NewCredentials()
	}
}

// waitForTx waits for the transaction with hash to land on c and
// returns its events; a transaction that failed in its block is an
// error.
func waitForTx(c *relayer.Chain, hash string) ([]abci.Event, error) {
	hashBytes, err := hex.DecodeString(hash)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		res, err := c.ClientCtx.Client.Tx(context.Background(), hashBytes, false)
		if err == nil && res != nil {
			if res.TxResult.Code != 0 {
				return nil, fmt.Errorf("%s: tx %s failed in block: code %d: %s", c.Name, hash, res.TxResult.Code, res.TxResult.Log)
			}
			return res.TxResult.Events, nil
		}
		time.Sleep(time.Second)
	}
	return nil, fmt.Errorf("%s: tx %s did not land within 30s", c.Name, hash)
}

// setGlobalPrefix sets the SDK's global account prefix to c's, as every
// signing call in package relayer does first.
func setGlobalPrefix(c *relayer.Chain) {
	cfg := sdk.GetConfig()
	cfg.SetBech32PrefixForAccount(c.Bech32Prefix, c.Bech32Prefix+"pub")
}
