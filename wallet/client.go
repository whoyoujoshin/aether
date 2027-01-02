package wallet

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"

	abci "github.com/cometbft/cometbft/abci/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/whoyoujoshin/aether/x/pow"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// Client wraps a real gRPC connection to a specific Aether node,
// providing chain-query operations a wallet needs (balances, account
// sequence numbers). Deliberately separate from transaction
// construction/signing -- mirrors the real SDK's own client.Context
// split, and keeps the door open for offline signing workflows where
// no live connection exists at signing time.
type Client struct {
	conn       *grpc.ClientConn
	bankClient banktypes.QueryClient
	authClient authtypes.QueryClient
	// history is historyd, for the wide searches (history.go), or nil.
	history *grpc.ClientConn
}

// NewClient connects to a node's gRPC endpoint, e.g. "localhost:9090" for a
// plaintext devnet, or "grpc.example.com:443" for a TLS-terminated one (see
// GRPCCredentials).
func NewClient(grpcEndpoint string) (*Client, error) {
	conn, err := grpc.NewClient(grpcEndpoint, grpc.WithTransportCredentials(GRPCCredentials(grpcEndpoint)))
	if err != nil {
		return nil, err
	}
	c := &Client{
		conn:       conn,
		bankClient: banktypes.NewQueryClient(conn),
		authClient: authtypes.NewQueryClient(conn),
	}
	if err := c.useHistoryFromEnv(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%s: %w", HistoryEnv, err)
	}
	return c, nil
}

func (c *Client) Close() error {
	if c.history != nil {
		c.history.Close()
	}
	return c.conn.Close()
}

// GRPCCredentials picks TLS or plaintext transport credentials for a gRPC
// endpoint, so callers -- this package and cmd/explorer's own direct
// grpc.NewClient calls -- don't each have to duplicate the choice. Port 443
// is an unambiguous, zero-configuration signal for "this is TLS-terminated"
// (e.g. by a reverse proxy in front of the node's own plaintext gRPC): no
// one runs plaintext gRPC there, and it needs no new flag on any command
// that already takes an endpoint string. Anything else -- "localhost:9090",
// a bare IP:port, an internal hostname -- stays plaintext, matching every
// devnet and the seed's own gRPC port today.
func GRPCCredentials(grpcEndpoint string) credentials.TransportCredentials {
	if !strings.HasSuffix(grpcEndpoint, ":443") {
		return insecure.NewCredentials()
	}
	// ServerName must be the bare host: grpc.NewClient (unlike the older
	// grpc.Dial) doesn't split host:port for the default SNI/verification
	// name on its own -- leaving ServerName unset here sends the literal
	// "host:443" as SNI, which every real TLS server (Caddy included)
	// rejects outright (a reset connection, no cert served).
	host, _, err := net.SplitHostPort(grpcEndpoint)
	if err != nil {
		host = grpcEndpoint
	}
	return credentials.NewTLS(&tls.Config{ServerName: host})
}

// GetBalance returns every coin balance held by the given address.
func (c *Client) GetBalance(address string) (sdk.Coins, error) {
	resp, err := c.bankClient.AllBalances(context.Background(), &banktypes.QueryAllBalancesRequest{
		Address: address,
	})
	if err != nil {
		return nil, err
	}
	return resp.Balances, nil
}

// GetAccountInfo returns the account number and current sequence for
// an address -- both required to correctly sign a new transaction.
// Uses the AccountInfo query (common to all account types since SDK
// 0.47) rather than the older Account query, which would otherwise
// require unpacking a generic protobuf Any into a concrete account
// type -- a real, avoidable complication this newer endpoint sidesteps
// entirely.
func (c *Client) GetAccountInfo(address string) (accountNumber, sequence uint64, err error) {
	resp, err := c.authClient.AccountInfo(context.Background(), &authtypes.QueryAccountInfoRequest{
		Address: address,
	})
	if err != nil {
		return 0, 0, err
	}
	return resp.Info.AccountNumber, resp.Info.Sequence, nil
}

// accountExists is false only when the node says it has no account for
// address (NotFound); any other answer, an error included, counts as
// existing, so a node that can't answer still gets searched.
func (c *Client) accountExists(address string) bool {
	if c.authClient == nil {
		return true
	}
	_, _, err := c.GetAccountInfo(address)
	return status.Code(err) != codes.NotFound
}

// FormatHeightMetadataKey documents the standard Cosmos SDK gRPC
// metadata key used to pin a query to a specific historical height,
// for callers that need it (e.g. avoiding a race against the very
// latest, not-yet-finalized height). Not used internally by Client's
// own methods above, which query at the current/latest height by
// default -- exposed for callers building more advanced query flows.
const HeightMetadataKey = "x-cosmos-block-height"

// FormatHeight is a small convenience matching the string format the
// gRPC metadata key above expects.
func FormatHeight(height int64) string {
	return strconv.FormatInt(height, 10)
}

// Transaction is a simplified view of a real, on-chain transaction
// involving a given address -- either as sender or recipient.
type Transaction struct {
	Hash      string
	Height    int64
	Code      uint32
	Direction string // "sent" or "received"
	Amount    string
	Timestamp string
	Memo      string // set by the sender; untrusted
	// Counterparty is the other side of the transfer: who paid, or who
	// was paid. CounterpartyModule names it when it's a module account
	// ("pow" pays mining rewards), and is empty otherwise.
	Counterparty       string
	CounterpartyModule string
	// MsgType is the first message's short name ("MsgSend", "MsgGrant"),
	// for transactions that move no money of this address's own.
	MsgType string
}

// moduleAccountName names address when it's a module account a wallet
// sees money move to or from. Computed per call, not at package init:
// the bech32 prefix is only set once the program starts.
func moduleAccountName(address string) string {
	// "transfer" is IBC's: a token from another chain (USDC from Injective)
	// is minted there and paid out on arrival, and burned there when sent
	// back. AETH to and from another chain moves through a channel's
	// escrow account instead, which is not a module account.
	for _, name := range []string{"pow", "treasury", "fee_collector", "governance", "transfer"} {
		if authtypes.NewModuleAddress(name).String() == address {
			return name
		}
	}
	return ""
}

// payoutEvent is a validator's reward owed in a transaction and paid by
// that block's EndBlock (x/pow/batched_payouts.go).
const payoutEvent = pow.EventTypePayout

// historyLine reads a transaction's transfer events from
// address's side: what it received, or else what it sent, and from or to
// whom. queryDirection is the history query that found the transaction.
//
// A transaction can move money to address more than once. A miner's own
// MsgSubmitPoW pays it the miner's reward and, while it is a validator,
// its validator share too, both from pow: those are added up, so the find
// shows as 4.575 AETH rather than whichever transfer came last (0.325).
// Received money wins over the fee the same transaction paid: a miner
// submitting a find is both its signer and a recipient of the reward, and
// the reward is the useful line. From x/pow's PayoutBatchHeight a
// validator's reward above its bond floor is paid by EndBlock instead of
// in the transaction: the transaction's pow_payout events name each one
// and count as received here, as the transfer used to.
//
// Sent: the last transfer from address, as before (after the fee to the
// fee collector, so an ordinary send shows its amount, not its fee). A
// transaction address signed that moves none of its money (an x/authz
// MsgExec spending a granter's balance) shows its first transfer.
func historyLine(address, queryDirection string, events []abci.Event) (amount, direction, counterparty string) {
	direction = queryDirection
	var received sdk.Coins
	var receivedFrom, sentAmount, sentTo, firstTransfer, firstRecipient string
	unparsed := false
	for _, event := range events {
		payout := event.Type == payoutEvent
		if event.Type != "transfer" && !payout {
			continue
		}
		var eventSender, eventRecipient, eventAmount string
		for _, attr := range event.Attributes {
			switch attr.Key {
			case "sender":
				eventSender = attr.Value
			case "recipient":
				eventRecipient = attr.Value
			case "amount":
				eventAmount = attr.Value
			}
		}
		if payout && eventRecipient != address {
			continue // another validator's payout: not a transfer of address's
		}
		if firstTransfer == "" {
			firstTransfer, firstRecipient = eventAmount, eventRecipient
		}
		switch address {
		case eventRecipient:
			if receivedFrom == "" {
				receivedFrom = eventSender
			}
			coins, err := sdk.ParseCoinsNormalized(eventAmount)
			if err != nil {
				unparsed = true
				amount = eventAmount // keep the raw last one, as before
				continue
			}
			received = received.Add(coins...)
		case eventSender:
			sentAmount, sentTo = eventAmount, eventRecipient
		}
	}
	switch {
	case !received.IsZero() || unparsed:
		if !unparsed {
			amount = received.String()
		}
		return amount, "received", receivedFrom
	case sentAmount != "":
		return sentAmount, "sent", sentTo
	case direction == "sent":
		return firstTransfer, direction, firstRecipient
	}
	return "", direction, ""
}

// GetTransactionHistory returns real, on-chain transactions involving
// the given address, most recent first. Queries both directions
// (sender and recipient) separately -- CometBFT's tx-search query
// language does not cleanly support "sender OR recipient" in a
// single query -- then merges and sorts the results.
func (c *Client) GetTransactionHistory(address string, limit uint64) ([]Transaction, error) {
	txClient := txtypes.NewServiceClient(c.conn)
	// An address the chain has no account for has never sent, received
	// or been paid anything (a credit creates the account, and accounts
	// are never removed), so its history is empty. Answer at once: the
	// slab walk below would otherwise read every slab of all three
	// searches for nothing, about 240 queries, which is what a new
	// agent's first look at its history costs.
	if !c.accountExists(address) {
		return []Transaction{}, nil
	}
	tip, err := c.GetLatestHeight()
	if err != nil {
		return nil, fmt.Errorf("failed to read the latest height: %w", err)
	}

	queries := []struct {
		query     string
		direction string
	}{
		{fmt.Sprintf("message.sender='%s'", address), "sent"},
		{fmt.Sprintf("transfer.recipient='%s'", address), "received"},
		// A validator's reward above its bond floor, paid by EndBlock
		// from x/pow's PayoutBatchHeight (no transfer in the find's
		// transaction): the find's pow_payout event names it.
		{fmt.Sprintf("%s.recipient='%s'", payoutEvent, address), "received"},
	}
	// The three searches are independent, so they run at once: each is a
	// walk of up to recentMaxQueries slabs, and one after another they
	// made an account with little history wait for all three walks.
	// Results are merged below in this order, as before, so the
	// deduplication keeps the same entry.
	type found struct {
		resps []*sdk.TxResponse
		txs   []*txtypes.Tx
		err   error
	}
	results := make([]found, len(queries))
	var wg sync.WaitGroup
	for i, q := range queries {
		wg.Add(1)
		go func(i int, query string) {
			defer wg.Done()
			// Bounded by height slabs: an unbounded "newest N" makes the
			// node load the address's whole history (RecentTxs).
			r, t, err := RecentTxs(context.Background(), c.wideSearcher(), query, tip, int(limit))
			results[i] = found{r, t, err}
		}(i, q.query)
	}
	wg.Wait()

	var all []Transaction
	for qi, q := range queries {
		resps, txs, err := results[qi].resps, results[qi].txs, results[qi].err
		if err != nil {
			return nil, fmt.Errorf("failed to query %s transactions: %w", q.direction, err)
		}

		for i, txResp := range resps {
			amount, direction, counterparty := historyLine(address, q.direction, txResp.Events)
			if direction == "received" {
				// A lone find's top-up, paid by its block's EndBlock.
				amount = withFindTopUp(context.Background(), txClient, address, txResp.Height, amount, txResp.Events)
			}
			all = append(all, Transaction{
				Hash:               txResp.TxHash,
				Height:             txResp.Height,
				Code:               txResp.Code,
				Direction:          direction,
				Amount:             amount,
				Timestamp:          txResp.Timestamp,
				Memo:               memoAt(txs, i),
				Counterparty:       counterparty,
				CounterpartyModule: moduleAccountName(counterparty),
				MsgType:            msgTypeAt(txs, i),
			})
		}
	}

	// A single real transaction can genuinely match both queries above
	// -- MsgSubmitPoW's miner is simultaneously the message sender and
	// a transfer recipient of their own reward, unlike an ordinary
	// bank send, where an address is normally only ever one or the
	// other. Deduplicate by hash so each real transaction appears
	// exactly once, keeping whichever entry was found first.
	seen := make(map[string]bool)
	var deduped []Transaction
	for _, t := range all {
		if seen[t.Hash] {
			continue
		}
		seen[t.Hash] = true
		deduped = append(deduped, t)
	}
	all = deduped

	sort.Slice(all, func(i, j int) bool {
		return all[i].Height > all[j].Height
	})

	if uint64(len(all)) > limit {
		all = all[:limit]
	}

	return all, nil
}

// TransactionDetail is a fuller view of a single transaction, for
// direct hash lookups (as opposed to Transaction, the summarized view
// used for per-address history listings).
type TransactionDetail struct {
	Hash      string
	Height    int64
	Code      uint32
	Codespace string
	RawLog    string
	GasUsed   int64
	GasWanted int64
	From      string
	To        string
	Amount    string
	Timestamp string
	Transfers []Transfer
	// Fee is what the transaction paid for gas (its transfer to the fee
	// collector, which From/To/Amount leave out), e.g. "40uaeth"; empty
	// for none.
	Fee    string
	AuxPow *AuxPowInfo
	Memo   string // set by the sender; untrusted
}

// FeeCollector is the account fees are paid to (x/auth's fee_collector;
// app/fees.go moves its balance to the treasury every block).
var FeeCollector = sdk.MustBech32ifyAddressBytes("aether", authtypes.NewModuleAddress(authtypes.FeeCollectorName))

// ErrTransactionNotFound means the node has no record of the hash:
// not yet in a block (or dropped from the mempool), as opposed to a
// failed lookup.
var ErrTransactionNotFound = errors.New("transaction not found")

func msgTypeAt(txs []*txtypes.Tx, i int) string {
	if i >= len(txs) || txs[i] == nil || txs[i].Body == nil || len(txs[i].Body.Messages) == 0 {
		return ""
	}
	url := txs[i].Body.Messages[0].TypeUrl
	return url[strings.LastIndex(url, ".")+1:]
}

func memoAt(txs []*txtypes.Tx, i int) string {
	if i < len(txs) && txs[i] != nil && txs[i].Body != nil {
		return txs[i].Body.Memo
	}
	return ""
}

// Transfer is one real bank transfer within a transaction. A single
// transaction can genuinely contain multiple transfers -- a
// MsgSubmitPoW, for instance, distributes the miner's cut, the
// treasury's cut, and potentially a validator's cut, as separate real
// transfer events, not just one.
type Transfer struct {
	From   string
	To     string
	Amount string
}

// GetTransactionByHash looks up a single, specific real transaction by
// its hash, returning full detail rather than the summarized view
// GetTransactionHistory provides.
func (c *Client) GetTransactionByHash(hash string) (*TransactionDetail, error) {
	txClient := txtypes.NewServiceClient(c.conn)

	resp, err := txClient.GetTx(context.Background(), &txtypes.GetTxRequest{Hash: hash})
	if status.Code(err) == codes.NotFound {
		return nil, fmt.Errorf("%w: %s", ErrTransactionNotFound, hash)
	}
	if err != nil {
		return nil, err
	}

	detail := &TransactionDetail{
		Hash:      resp.TxResponse.TxHash,
		Height:    resp.TxResponse.Height,
		Code:      resp.TxResponse.Code,
		Codespace: resp.TxResponse.Codespace,
		RawLog:    resp.TxResponse.RawLog,
		GasUsed:   resp.TxResponse.GasUsed,
		GasWanted: resp.TxResponse.GasWanted,
		Timestamp: resp.TxResponse.Timestamp,
	}

	for _, event := range resp.TxResponse.Events {
		if event.Type == "transfer" {
			var t Transfer
			for _, attr := range event.Attributes {
				switch attr.Key {
				case "sender":
					t.From = attr.Value
				case "recipient":
					t.To = attr.Value
				case "amount":
					t.Amount = attr.Value
				}
			}
			detail.Transfers = append(detail.Transfers, t)
		}
	}

	summarizeTransfers(detail)

	if resp.Tx != nil && resp.Tx.Body != nil {
		detail.Memo = resp.Tx.Body.Memo
		for _, anyMsg := range resp.Tx.Body.Messages {
			if anyMsg.TypeUrl != "/aether.pow.v1.MsgSubmitPoW" {
				continue
			}
			var msg pow.MsgSubmitPoW
			if err := proto.Unmarshal(anyMsg.Value, &msg); err != nil {
				continue
			}
			if auxPow, ok := msg.Submission.(*pow.MsgSubmitPoW_AuxPow); ok {
				detail.AuxPow = &AuxPowInfo{
					ParentHeaderBase64: base64.StdEncoding.EncodeToString(auxPow.AuxPow.ParentHeader),
					CoinbaseTxBase64:   base64.StdEncoding.EncodeToString(auxPow.AuxPow.CoinbaseTx),
					AuxBlockHashBase64: base64.StdEncoding.EncodeToString(auxPow.AuxPow.AuxBlockHash),
				}
			}
		}
	}
	return detail, nil
}

// AuxPowInfo surfaces the AuxPoW-specific fields of a MsgSubmitPoW
// transaction, when present -- for full transparency on the
// explorer's transaction detail page, rather than only showing the
// generic transfer/gas/status fields that apply to any transaction.
type AuxPowInfo struct {
	ParentHeaderBase64 string
	CoinbaseTxBase64   string
	AuxBlockHashBase64 string
}

// RecentTransaction is a chain-wide (not address-scoped) summary of a
// real transaction, for a "recent activity" feed.
type RecentTransaction struct {
	Hash      string
	Height    int64
	Code      uint32
	MsgType   string // e.g. "MsgSubmitPoW", extracted from the first message's type URL
	Timestamp string
}

// msgTypeFromURL turns a proto type URL like
// "/aether.pow.v1.MsgSubmitPoW" into just "MsgSubmitPoW" -- the part
// an explorer's viewer actually wants to read, not the full package
// path.
func msgTypeFromURL(typeURL string) string {
	idx := strings.LastIndex(typeURL, ".")
	if idx == -1 || idx == len(typeURL)-1 {
		return typeURL
	}
	return typeURL[idx+1:]
}

// GetRecentTransactions returns the most recent real transactions
// chain-wide, newest first -- not scoped to any one address. It reads
// height slabs back from the tip (RecentTxs): a single "tx.height>0"
// search made the node load every transaction on the chain.
func (c *Client) GetRecentTransactions(limit uint64) ([]RecentTransaction, error) {
	tip, err := c.GetLatestHeight()
	if err != nil {
		return nil, fmt.Errorf("failed to read the latest height: %w", err)
	}
	resps, decoded, err := RecentTxs(context.Background(), c.wideSearcher(), "", tip, int(limit))
	if err != nil {
		return nil, fmt.Errorf("failed to query recent transactions: %w", err)
	}
	resp := &txtypes.GetTxsEventResponse{TxResponses: resps, Txs: decoded}

	txs := make([]RecentTransaction, 0, len(resp.TxResponses))
	for i, txResp := range resp.TxResponses {
		msgType := ""
		if i < len(resp.Txs) && resp.Txs[i] != nil && resp.Txs[i].Body != nil && len(resp.Txs[i].Body.Messages) > 0 {
			msgType = msgTypeFromURL(resp.Txs[i].Body.Messages[0].TypeUrl)
		}
		txs = append(txs, RecentTransaction{
			Hash:      txResp.TxHash,
			Height:    txResp.Height,
			Code:      txResp.Code,
			MsgType:   msgType,
			Timestamp: txResp.Timestamp,
		})
	}

	return txs, nil
}

// summarizeTransfers sets d's From, To, Amount and Fee from its Transfers.
func summarizeTransfers(d *TransactionDetail) {
	// From/To/Amount stay as a simple summary (the first real transfer
	// found), matching this struct's original, narrower shape -- but
	// Transfers holds the complete, honest picture for anything with
	// more than one real transfer, like a MsgSubmitPoW's miner and
	// treasury cuts. The fee's transfer to the fee collector comes
	// first in the events and is not the payment: it is Fee instead.
	summarized := false
	for _, t := range d.Transfers {
		if t.To == FeeCollector {
			if d.Fee == "" {
				d.Fee = t.Amount
			}
			continue
		}
		if !summarized {
			d.From, d.To, d.Amount = t.From, t.To, t.Amount
			summarized = true
		}
	}
}
