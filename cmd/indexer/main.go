// Command indexer walks an Aether node's blocks and serves historical
// analytics: payments, job history, seller bonds and daily rollups.
// It never calls tx_search. See docs/INDEXER.md.
//
//	indexer --rpc http://127.0.0.1:26657 --db /var/lib/aether/indexer.db --listen 127.0.0.1:8100 --chain-id aether-1
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/indexer/api"
	"github.com/whoyoujoshin/aether/indexer/store"
	"github.com/whoyoujoshin/aether/indexer/sync"
)

func init() {
	app.SetAddressPrefixes()
}

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("indexer", flag.ContinueOnError)
	rpcAddr := fs.String("rpc", "http://127.0.0.1:26657", "CometBFT RPC of an archive or sentry node (never a validator)")
	dbPath := fs.String("db", "indexer.db", "SQLite database path")
	listen := fs.String("listen", "127.0.0.1:8100", "HTTP listen address")
	chainID := fs.String("chain-id", "", "chain the node must serve (required)")
	start := fs.Int64("start-height", 1, "first height to index when the database is empty")
	batch := fs.Int("batch", 50, "heights indexed per cycle while catching up")
	poll := fs.Duration("poll", 2*time.Second, "wait between cycles once caught up")
	rate := fs.Int("rate", 120, "API requests per minute per IP")
	burst := fs.Int("burst", 40, "API burst per IP")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *chainID == "" {
		return errors.New("--chain-id is required")
	}

	st, err := store.OpenSQLite(*dbPath)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer st.Close()

	chain, err := sync.NewRPCChain(*rpcAddr)
	if err != nil {
		return fmt.Errorf("rpc: %w", err)
	}

	hub := api.NewHub()
	syncer := sync.New(st, chain, *chainID)
	syncer.StartHeight = *start
	syncer.Batch = *batch
	syncer.Poll = *poll
	syncer.Listen = hub.Publish

	srvAPI := api.New(st, syncer, hub, *chainID)
	srvAPI.Limit = api.NewLimiter(*rate, *burst)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go syncer.Run(ctx)

	hs := &http.Server{
		Addr:              *listen,
		Handler:           srvAPI.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = hs.Shutdown(shut)
	}()

	log.Printf("indexer: chain %s, rpc %s, db %s, http %s", *chainID, *rpcAddr, *dbPath, *listen)
	err = hs.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
