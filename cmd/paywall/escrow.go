package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"
	"time"

	"cosmossdk.io/math"

	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

// The --escrow-* flags: escrowed calls (aether-escrow, paywall/escrow.go,
// docs/ESCROWED-CALLS.md). Off unless --escrow-arbiters is set.
type escrowFlagSet struct {
	arbiters, floor, calls, notary *string
	window, minWindow, slack       *time.Duration
	unsigned, refundAtExpiry       *bool
}

func addEscrowFlags(fs *flag.FlagSet) *escrowFlagSet {
	return &escrowFlagSet{
		arbiters:       fs.String("escrow-arbiters", "", "also offer escrowed calls (aether-escrow, docs/ESCROWED-CALLS.md): the one or two arbiter addresses, comma-separated, that may refund a call's escrow. An escrow naming anyone else isn't served. Needs --escrow-calls and --receipt-key"),
		window:         fs.Duration("escrow-window", paywall.DefaultEscrowWindow, "how long after a call its buyer may ask the arbiter: the escrow must run at least this long from when it is presented, and the seller is paid when it ends"),
		minWindow:      fs.Duration("escrow-min-window", paywall.MinEscrowWindow, "the least --escrow-window may be (lower it only on a devnet: a ruling needs a model call and a block)"),
		slack:          fs.Duration("escrow-slack", paywall.DefaultEscrowSlack, "how much longer than --escrow-window a presented escrow may still run"),
		floor:          fs.String("escrow-floor", "", `refuse to start with a --price below this, e.g. "20 AETH": a dispute costs the arbiter's price, so a call cheaper than that is never worth disputing (default: no floor)`),
		calls:          fs.String("escrow-calls", "", "directory keeping each escrowed call's record and response until its escrow settles; paywalls paid to the same address may share it"),
		notary:         fs.String("escrow-notary", "", "notary given each receipt's hash, e.g. http://127.0.0.1:8501 (cmd/notary's own port: this paywall pays nothing, so not a notary behind a paywall). Without one an arbiter can't tell an answer stored at serving time from one written later, and refunds a buyer who says it got nothing"),
		unsigned:       fs.Bool("escrow-unsigned", false, "offer escrowed calls without --receipt-key. Nothing then shows what was answered, so every dispute is refunded"),
		refundAtExpiry: fs.Bool("escrow-refund-at-expiry", false, "also serve an escrow that refunds the buyer at its deadline (default: only one that releases to --pay-to, so a seller that delivered needs nothing from the buyer)"),
	}
}

// config is the paywall's EscrowConfig from the flags, nil when the
// scheme is off.
func (f *escrowFlagSet) config(client *wallet.Client, parseSame func(flagName, s string) math.Int) (*paywall.EscrowConfig, error) {
	if *f.arbiters == "" {
		if *f.calls != "" || *f.notary != "" || *f.floor != "" || *f.unsigned || *f.refundAtExpiry {
			return nil, errors.New("the --escrow-* flags need --escrow-arbiters")
		}
		return nil, nil
	}
	if *f.calls == "" {
		return nil, errors.New("--escrow-arbiters needs --escrow-calls: the directory where each call's receipt and response are kept until its escrow settles")
	}
	c := &paywall.EscrowConfig{
		Window: *f.window, MinWindow: *f.minWindow, Slack: *f.slack,
		Unsigned: *f.unsigned, RefundAtExpiry: *f.refundAtExpiry,
		Lookup: client.Escrow,
	}
	for _, a := range strings.Split(*f.arbiters, ",") {
		if a = strings.TrimSpace(a); a != "" {
			c.Arbiters = append(c.Arbiters, a)
		}
	}
	if *f.floor != "" {
		c.Floor = parseSame("--escrow-floor", *f.floor)
	}
	var err error
	if c.Calls, err = paywall.OpenCallStore(*f.calls); err != nil {
		return nil, fmt.Errorf("--escrow-calls: %w", err)
	}
	if *f.notary != "" {
		u, err := url.Parse(*f.notary)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, fmt.Errorf("--escrow-notary %q: want the notary's http(s) URL", *f.notary)
		}
		c.Notary = paywall.HTTPNotary{URL: *f.notary}
	} else {
		log.Print("paywall: no --escrow-notary: receipts aren't notarized, so an arbiter refunds a buyer who says it got nothing unless the buyer's own copy of the receipt matches")
	}
	return c, nil
}

// refundCall is `paywall refund-call`: the payee refunds an escrow that
// pays it and that its paywall won't serve (locked with the wrong
// arbiter, terms or deadline). Run where the payee's key is.
func refundCall(args []string) {
	fs := flag.NewFlagSet("refund-call", flag.ExitOnError)
	id := fs.Uint64("escrow", 0, "the escrow's id (the paywall's log names it)")
	key := fs.String("key", "", "the payee's key name")
	keyringDir := fs.String("keyring-dir", "", "keyring directory holding --key")
	keyringBackend := fs.String("keyring-backend", "file", "keyring backend")
	grpcEndpoint := fs.String("grpc", "localhost:9090", "node gRPC endpoint")
	chainID := fs.String("chain-id", "aether-1", "chain ID")
	calls := fs.String("escrow-calls", "", "the paywall's --escrow-calls directory, if this machine has it: an escrow it served is not refunded")
	force := fs.Bool("force", false, "refund even an escrow that isn't an escrowed call, or one the call store shows served")
	fees := wallet.FeeFlags(fs)
	_ = fs.Parse(args)
	if *id == 0 || *key == "" {
		log.Fatal("usage: paywall refund-call --escrow <id> --key <payee key> --keyring-dir <dir> [--grpc host:port] [--chain-id id]")
	}
	if err := fees.Validate(); err != nil {
		log.Fatal(err)
	}
	w := openKeyring(*keyringDir, *keyringBackend, "--key")
	acc, err := w.GetAccount(*key)
	if err != nil {
		log.Fatalf("--key %q: %v", *key, err)
	}
	client, err := newChainClient(*grpcEndpoint)
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	e, err := client.Escrow(ctx, *id)
	if errors.Is(err, wallet.ErrEscrowNotFound) {
		log.Fatalf("escrow %d isn't open: it is settled already, or never existed", *id)
	}
	if err != nil {
		log.Fatal(err)
	}
	if e.Payee != acc.Address {
		log.Fatalf("escrow %d pays %s, not %s: only its payee (or its arbiter) may refund it", *id, e.Payee, acc.Address)
	}
	if !paywall.IsCallTerms(e.Terms) && !*force {
		log.Fatalf("escrow %d isn't an escrowed call (its terms are %q). A hire or a bond is not refunded with this command; --force if you mean it", *id, e.Terms)
	}
	if *calls != "" && !*force {
		store, err := paywall.OpenCallStore(*calls)
		if err != nil {
			log.Fatal(err)
		}
		if rec, err := store.Get(*id); err != nil {
			log.Fatal(err)
		} else if rec != nil && rec.Serving != 0 && time.Since(time.Unix(rec.Serving, 0)) < paywall.PaidRequestTimeout {
			log.Fatalf("escrow %d is paying for a call this service is answering right now (since %s): wait for it; --force if you mean it", *id, time.Unix(rec.Serving, 0).UTC().Format(time.RFC3339))
		} else if rec != nil && rec.Status != 0 && !paywall.Unserved(rec.Status) {
			// Status 0 is a call that began and never finished (the
			// record is written before the upstream is asked).
			log.Fatalf("escrow %d paid for a call this service answered (HTTP %d, receipt %s): refunding it gives the answer away; --force if you mean it", *id, rec.Status, rec.ReceiptHash)
		}
	}
	number, sequence, err := client.GetAccountInfo(acc.Address)
	if err != nil {
		log.Fatalf("reading %s: %v", acc.Address, err)
	}
	msg := &escrow.MsgRefundEscrow{Sender: acc.Address, Id: *id}
	params := wallet.TxParams{ChainID: *chainID, AccountNumber: number, Sequence: sequence, GasLimit: 400_000, Memo: "refund of a call escrow this service did not serve"}
	if params.Fees, err = client.Fee(ctx, *fees, params.GasLimit, wallet.BaseDenom); err != nil {
		log.Fatal(err)
	}
	signed, err := w.BuildAndSignMsgTx(*key, msg, params)
	if err != nil {
		log.Fatal(err)
	}
	res, err := client.BroadcastTx(signed)
	if err != nil {
		log.Fatal(err)
	}
	if res.Code != 0 {
		log.Fatalf("the node refused the refund (code %d): %s", res.Code, res.RawLog)
	}
	fmt.Fprintf(os.Stdout, "refunding escrow %d (%s) to %s: transaction %s\n", *id, e.Amount, e.Payer, wallet.TxHash(signed))
}
