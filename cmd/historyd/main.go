// Command historyd answers transaction searches for Aether's services from the
// PostgreSQL database an indexer node (aetherd with [tx_index] indexer =
// "psql") fills, so no service searches a validator's sentry or the public
// node. It serves cosmos.tx.v1beta1.Service/GetTxsEvent and GetTx over gRPC,
// checks every indexed block against the chain, and repairs gaps from its local
// node. See docs/HISTORY-INDEXER.md.
//
//	historyd schema | psql -d aether_history      # once, into an empty database
//	historyd serve --chain-id aether-1 --grpc-listen 10.0.0.5:9095
//	historyd check --chain-id aether-1            # state now; exit 1 if not serving
//	historyd reindex --chain-id aether-1 --from H --to H
//	historyd compare --history 10.0.0.5:9095 --node localhost:9090 --query "..." # same answers?
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/cometbft/cometbft/state/indexer/sink/psql"
	"github.com/cosmos/cosmos-sdk/codec"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/history"
)

const defaultDB = "host=/var/run/postgresql dbname=aether_history user=aether sslmode=disable"

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	cmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "schema":
		fmt.Print(history.Schema)
	case "serve":
		err = serve(args)
	case "check":
		err = check(args)
	case "reindex":
		err = reindex(args)
	case "compare":
		err = compare(args)
	default:
		err = fmt.Errorf("unknown command %q (serve, schema, check, reindex, compare)", cmd)
	}
	if err != nil {
		log.Fatal(err)
	}
}

type common struct {
	db, chainID, rpc string
}

func (c *common) register(fs *flag.FlagSet) {
	fs.StringVar(&c.db, "db", defaultDB, "PostgreSQL connection (lib/pq); the default uses the local socket with peer authentication, so no password")
	fs.StringVar(&c.chainID, "chain-id", "", "the chain the database and the local node hold (required)")
	fs.StringVar(&c.rpc, "rpc", "http://127.0.0.1:26657", "the indexer node's own RPC")
}

func (c *common) open() (*history.Store, *history.RPCChain, error) {
	if c.chainID == "" {
		return nil, nil, errors.New("--chain-id is required")
	}
	store, err := history.Open(c.db, c.chainID)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := store.Ping(ctx); err != nil {
		return nil, nil, fmt.Errorf("database: %w", err)
	}
	chain, err := history.NewRPCChain(c.rpc)
	if err != nil {
		return nil, nil, err
	}
	return store, chain, nil
}

// privateListen refuses an address that listens on every interface: historyd
// is for our services on the private network, never the public internet.
func privateListen(addr string, allowAny bool) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if allowAny {
		return nil
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		return fmt.Errorf("%s listens on every interface; give the private or loopback address (or --allow-any-address if a firewall stands in front)", addr)
	}
	return nil
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	var c common
	c.register(fs)
	listen := fs.String("grpc-listen", "127.0.0.1:9095", "gRPC address for our services: loopback or the private-network address")
	allowAny := fs.Bool("allow-any-address", false, "allow --grpc-listen on every interface")
	health := fs.String("health", "127.0.0.1:8099", "/healthz address (JSON; 503 while searches aren't served)")
	interval := fs.Duration("interval", 5*time.Second, "how often to check new blocks and repair gaps")
	maxLag := fs.Int64("max-lag", 30, "stop serving when the checked height is more than this behind the node")
	maxAge := fs.Duration("max-age", 2*time.Minute, "stop serving when the node's newest block is older than this")
	timeout := fs.Duration("timeout", 5*time.Second, "limit on each search (Postgres statement_timeout)")
	publicListen := fs.String("public-grpc-listen", "", "a second gRPC address for searches arriving from the public endpoint (the address Caddy routes grpc.aethchain.org's GetTxsEvent to); it has its own --public-max-searches, so the public can't use up the services' searches; empty: none")
	publicSearches := fs.Int("public-max-searches", 4, "searches allowed at once on --public-grpc-listen")
	maxPage := fs.Int64("max-page-bytes", history.DefaultMaxPageBytes, "stored results one search may load; a larger page is refused ResourceExhausted (a smaller limit gets through)")
	maxSearches := fs.Int("max-searches", 12, "searches allowed at once (the store keeps 16 database connections; the rest are the follower's); one more is refused Unavailable at once (0: no limit)")
	webhook := fs.String("discord-webhook", "", "Discord webhook for stop/resume notices; defaults to $HISTORYD_DISCORD_WEBHOOK (keep it out of unit files); empty: log only")
	_ = fs.Parse(args)
	if err := privateListen(*listen, *allowAny); err != nil {
		return err
	}
	if *publicListen != "" {
		if err := privateListen(*publicListen, *allowAny); err != nil {
			return err
		}
		if *publicSearches <= 0 {
			return errors.New("--public-max-searches must be at least 1")
		}
	}
	if *webhook == "" {
		*webhook = os.Getenv("HISTORYD_DISCORD_WEBHOOK")
	}

	store, chain, err := c.open()
	if err != nil {
		return err
	}
	defer store.Close()
	store.Timeout = *timeout
	store.MaxPageBytes = *maxPage
	sink, err := psql.NewEventSink(c.db, c.chainID)
	if err != nil {
		return fmt.Errorf("sink: %w", err)
	}
	defer sink.Stop() //nolint:errcheck // closing

	fol := history.NewFollower(store, chain, sink, c.chainID)
	fol.MaxLag, fol.MaxAge = *maxLag, *maxAge
	hc := &http.Client{Timeout: 15 * time.Second}
	fol.Notify = func(msg string) {
		log.Print(msg)
		if *webhook != "" {
			if err := postDiscord(hc, *webhook, msg); err != nil {
				log.Printf("discord: %v", err)
			}
		}
	}

	enc := app.MakeEncodingConfig()
	srv := history.NewServer(store, enc.TxConfig, chain)
	srv.Ready = fol.Ready
	srv.Through = fol.Checked
	srv.Limit(*maxSearches)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go fol.Run(ctx, *interval)

	newGRPC := func(s *history.Server) *grpc.Server {
		g := grpc.NewServer(
			grpc.ForceServerCodec(codec.NewProtoCodec(enc.InterfaceRegistry).GRPCCodec()),
			grpc.MaxRecvMsgSize(64<<10),
			grpc.MaxConcurrentStreams(64),
			grpc.ConnectionTimeout(10*time.Second),
			grpc.KeepaliveParams(keepalive.ServerParameters{MaxConnectionIdle: 10 * time.Minute}),
			grpc.StatsHandler(history.SlotStats()), // a slot is held until its answer is written
		)
		txtypes.RegisterServiceServer(g, s)
		go func() {
			<-ctx.Done()
			g.GracefulStop()
		}()
		return g
	}
	g := newGRPC(srv)
	lis, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	if *publicListen != "" {
		plis, err := net.Listen("tcp", *publicListen)
		if err != nil {
			return err
		}
		pg := newGRPC(srv.Separate(*publicSearches))
		go func() {
			if err := pg.Serve(plis); err != nil {
				log.Printf("public gRPC: %v", err)
			}
		}()
		log.Printf("historyd: public searches on %s, %d at once", *publicListen, *publicSearches)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		type out struct {
			history.Health
			DBBytes int64 `json:"db_bytes,omitempty"`
		}
		o := out{Health: fol.Health()}
		qctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		o.DBBytes, _ = store.Size(qctx)
		cancel()
		w.Header().Set("Content-Type", "application/json")
		if !o.OK {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(o)
	})
	hs := &http.Server{Addr: *health, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("health: %v", err)
		}
	}()
	defer hs.Close()

	log.Printf("historyd: %s, gRPC on %s, health on %s, node %s", c.chainID, *listen, *health, c.rpc)
	return g.Serve(lis)
}

func check(args []string) error {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	var c common
	c.register(fs)
	_ = fs.Parse(args)
	store, chain, err := c.open()
	if err != nil {
		return err
	}
	defer store.Close()
	fol := history.NewFollower(store, chain, nil, c.chainID) // nil sink: check only
	fol.Batch = 1 << 40
	ctx := context.Background()
	cycleErr := fol.Cycle(ctx)
	h := fol.Health()
	gaps, _ := store.Gaps(ctx, 50)
	size, _ := store.Size(ctx)
	out, _ := json.MarshalIndent(map[string]any{"health": h, "first_gaps": gaps, "db_bytes": size}, "", "  ")
	fmt.Println(string(out))
	if cycleErr != nil {
		return cycleErr
	}
	if !h.OK {
		os.Exit(1)
	}
	return nil
}

func reindex(args []string) error {
	fs := flag.NewFlagSet("reindex", flag.ExitOnError)
	var c common
	c.register(fs)
	from := fs.Int64("from", 0, "first height")
	to := fs.Int64("to", 0, "last height (default: --from)")
	_ = fs.Parse(args)
	if *from <= 0 {
		return errors.New("--from is required")
	}
	if *to == 0 {
		*to = *from
	}
	store, chain, err := c.open()
	if err != nil {
		return err
	}
	defer store.Close()
	sink, err := psql.NewEventSink(c.db, c.chainID)
	if err != nil {
		return err
	}
	defer sink.Stop() //nolint:errcheck // closing
	fol := history.NewFollower(store, chain, sink, c.chainID)
	ctx := context.Background()
	for h := *from; h <= *to; h++ {
		if err := fol.Repair(ctx, h); err != nil {
			return fmt.Errorf("height %d: %w", h, err)
		}
	}
	log.Printf("reindexed %d..%d", *from, *to)
	return nil
}

// postDiscord sends text to a Discord webhook, mentioning nobody.
func postDiscord(c *http.Client, url, text string) error {
	if len(text) > 1990 {
		text = text[:1990]
	}
	body, _ := json.Marshal(map[string]any{
		"content":          text,
		"allowed_mentions": map[string]any{"parse": []string{}},
	})
	resp, err := c.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}
