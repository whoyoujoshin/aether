// chaosload makes the load the resilience harness (scripts/rc/chaos)
// needs: a transaction history to search, and the searches themselves.
//
//	chaosload keys  -dir D -n 16                      make n ML-DSA accounts, print their addresses
//	chaosload spam  -dir D -grpc host:port -chain-id C -total 40000
//	                                                  bank sends from those accounts, round robin
//	chaosload flood -mode rpc  -target http://127.0.0.1:26657 -query "tx.height>0" -c 8 -duration 60s
//	chaosload flood -mode grpc -target 127.0.0.1:9090 -query "message.sender='aether1…'" -c 8 -duration 60s
//
// flood sends the same search from c workers until the duration ends and
// prints one JSON line a second (requests done, errors) and a JSON
// summary (latency percentiles) at the end. Mode rpc is CometBFT's
// /tx_search; mode grpc is the SDK's cosmos.tx.v1beta1.Service/GetTxsEvent,
// the call Aether's services and wallets make.
//
// It runs only against local devnets: it refuses a target that isn't a
// loopback address.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/whoyoujoshin/aether/app" // sets the aether bech32 prefix
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/wallet"
)

func main() {
	app.SetAddressPrefixes()
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: chaosload keys|spam|flood [flags]")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "keys":
		keys(os.Args[2:])
	case "spam":
		spam(os.Args[2:])
	case "flood":
		flood(os.Args[2:])
	default:
		fmt.Fprintln(os.Stderr, "usage: chaosload keys|spam|flood [flags]")
		os.Exit(2)
	}
}

// localOnly refuses anything but a loopback target: this tool exists to
// overload a node, and the only nodes it may overload are the devnet's.
func localOnly(target string) {
	host := target
	if u, err := url.Parse(target); err == nil && u.Host != "" {
		host = u.Host
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "localhost" {
		return
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		log.Fatalf("chaosload: %q isn't a loopback address; this tool runs only against local devnets", target)
	}
}

func openWallet(dir string) *wallet.Wallet {
	registry := codectypes.NewInterfaceRegistry()
	mldsa.RegisterInterfaces(registry)
	w, err := wallet.NewWallet("aetherd", "test", dir, codec.NewProtoCodec(registry))
	if err != nil {
		log.Fatalf("opening the keyring: %v", err)
	}
	return w
}

func keys(args []string) {
	fs := flag.NewFlagSet("keys", flag.ExitOnError)
	dir := fs.String("dir", "", "keyring directory (test backend)")
	n := fs.Int("n", 16, "accounts to make")
	_ = fs.Parse(args)
	w := openWallet(*dir)
	for i := 0; i < *n; i++ {
		a, _, err := w.CreateAccount(fmt.Sprintf("s%d", i))
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(a.Address)
	}
}

func spam(args []string) {
	fs := flag.NewFlagSet("spam", flag.ExitOnError)
	dir := fs.String("dir", "", "keyring directory made by `chaosload keys`")
	grpcAddr := fs.String("grpc", "127.0.0.1:9090", "node gRPC")
	chainID := fs.String("chain-id", "", "chain ID")
	total := fs.Int("total", 10000, "transactions to send in all")
	fee := fs.Int64("fee", 30, "fee per transaction, uaeth")
	gas := fs.Uint64("gas", 300000, "gas limit per transaction")
	pause := fs.Duration("pause", 0, "pause after each send, per account")
	_ = fs.Parse(args)
	localOnly(*grpcAddr)
	w := openWallet(*dir)
	accts, err := w.ListAccounts()
	if err != nil || len(accts) == 0 {
		log.Fatalf("no accounts in %s: %v", *dir, err)
	}
	c, err := wallet.NewClient(*grpcAddr)
	if err != nil {
		log.Fatal(err)
	}
	defer c.Close()
	var sent, refused atomic.Int64
	var wg sync.WaitGroup
	per := (*total + len(accts) - 1) / len(accts)
	start := time.Now()
	for i, a := range accts {
		wg.Add(1)
		go func(i int, a wallet.Account) {
			defer wg.Done()
			to := accts[(i+1)%len(accts)].Address
			num, seq, err := c.GetAccountInfo(a.Address)
			if err != nil {
				log.Printf("%s: %v", a.Name, err)
				return
			}
			for k := 0; k < per; {
				signed, err := w.BuildAndSignSendTx(a.Name, a.Address, to, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)), wallet.TxParams{
					ChainID: *chainID, AccountNumber: num, Sequence: seq, GasLimit: *gas,
					Fees: sdk.NewCoins(sdk.NewInt64Coin("uaeth", *fee)), Memo: fmt.Sprintf("chaos %d/%d", i, k),
				})
				if err != nil {
					log.Printf("%s: sign: %v", a.Name, err)
					return
				}
				r, err := c.BroadcastTx(signed)
				if err != nil || r.Code != 0 {
					// A full mempool or a sequence the node no longer
					// expects: wait for a block and ask again.
					refused.Add(1)
					time.Sleep(time.Second)
					if _, s, e := c.GetAccountInfo(a.Address); e == nil {
						seq = s
					}
					continue
				}
				seq++
				k++
				sent.Add(1)
				if *pause > 0 {
					time.Sleep(*pause)
				}
			}
		}(i, a)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	tick := time.NewTicker(10 * time.Second)
	for {
		select {
		case <-done:
			fmt.Printf("spam: %d sent, %d refused and retried, %.0f s\n", sent.Load(), refused.Load(), time.Since(start).Seconds())
			return
		case <-tick.C:
			fmt.Printf("spam: %d sent, %d refused\n", sent.Load(), refused.Load())
		}
	}
}

func flood(args []string) {
	fs := flag.NewFlagSet("flood", flag.ExitOnError)
	mode := fs.String("mode", "rpc", "rpc (CometBFT /tx_search) or grpc (GetTxsEvent)")
	target := fs.String("target", "http://127.0.0.1:26657", "RPC URL or gRPC host:port")
	q := fs.String("query", "tx.height>0", "the search")
	conc := fs.Int("c", 8, "workers")
	dur := fs.Duration("duration", 60*time.Second, "how long")
	perPage := fs.Int("per-page", 30, "page size asked for")
	timeout := fs.Duration("timeout", 120*time.Second, "per-request timeout")
	_ = fs.Parse(args)
	localOnly(*target)

	var conn *grpc.ClientConn
	if *mode == "grpc" {
		var err error
		conn, err = grpc.NewClient(*target, grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(256<<20)))
		if err != nil {
			log.Fatal(err)
		}
		defer conn.Close()
	}
	httpc := &http.Client{Timeout: *timeout, Transport: &http.Transport{MaxIdleConnsPerHost: *conc, MaxConnsPerHost: 0}}
	one := func(ctx context.Context) (int, error) {
		if *mode == "grpc" {
			r, err := txtypes.NewServiceClient(conn).GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{
				Query: *q, Page: 1, Limit: uint64(*perPage), OrderBy: txtypes.OrderBy_ORDER_BY_DESC,
				Pagination: &query.PageRequest{Limit: uint64(*perPage)},
			})
			if err != nil {
				return 0, err
			}
			return r.Size(), nil
		}
		u := fmt.Sprintf("%s/tx_search?query=%s&per_page=%d&page=1&order_by=%s", strings.TrimRight(*target, "/"),
			url.QueryEscape(`"`+*q+`"`), *perPage, url.QueryEscape(`"desc"`))
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		resp, err := httpc.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		n, _ := io.Copy(io.Discard, resp.Body)
		if resp.StatusCode != 200 {
			return int(n), fmt.Errorf("http %d", resp.StatusCode)
		}
		return int(n), nil
	}

	var mu sync.Mutex
	var lat []float64
	var okN, errN, bytes atomic.Int64
	var lastErr atomic.Value
	deadline := time.Now().Add(*dur)
	var wg sync.WaitGroup
	for i := 0; i < *conc; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(deadline) {
				ctx, cancel := context.WithTimeout(context.Background(), *timeout)
				t0 := time.Now()
				n, err := one(ctx)
				cancel()
				if err != nil {
					errN.Add(1)
					lastErr.Store(err.Error())
					time.Sleep(200 * time.Millisecond)
					continue
				}
				okN.Add(1)
				bytes.Add(int64(n))
				mu.Lock()
				lat = append(lat, time.Since(t0).Seconds())
				mu.Unlock()
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	tick := time.NewTicker(time.Second)
	enc := json.NewEncoder(os.Stdout)
loop:
	for {
		select {
		case <-done:
			break loop
		case t := <-tick.C:
			_ = enc.Encode(map[string]any{"t": t.UTC().Format(time.RFC3339), "ok": okN.Load(), "err": errN.Load()})
		}
	}
	sort.Float64s(lat)
	pct := func(p float64) float64 {
		if len(lat) == 0 {
			return 0
		}
		return lat[int(float64(len(lat)-1)*p)]
	}
	le, _ := lastErr.Load().(string)
	if len(le) > 200 {
		le = le[:200]
	}
	_ = enc.Encode(map[string]any{"summary": true, "mode": *mode, "query": *q, "workers": *conc, "seconds": dur.Seconds(),
		"ok": okN.Load(), "err": errN.Load(), "bytes": bytes.Load(), "p50_s": pct(0.5), "p95_s": pct(0.95), "max_s": pct(1), "last_error": le})
}
