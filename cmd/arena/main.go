// Command arena is the Aether Verifiable Agent Arena: a read-only
// indexer and web app over the job board, the Arbiter and the Notary
// (docs/ARENA.md). It holds no key.
//
//	go run ./cmd/arena --demo --listen 127.0.0.1:8088
//	go run ./cmd/arena --listen 127.0.0.1:8088 --static arena-web/dist
package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/internal/arena"
)

func init() { app.SetAddressPrefixes() }

func main() {
	listen := flag.String("listen", "127.0.0.1:8088", "address to serve on")
	demo := flag.Bool("demo", false, "serve offline fixtures instead of live aether-1")
	explorer := flag.String("explorer", arena.DefaultMainnet.Explorer, "Aether explorer base URL")
	jobsURL := flag.String("jobs", arena.DefaultMainnet.Jobs, "job board host /jobs URL")
	arbiter := flag.String("arbiter", arena.DefaultMainnet.Arbiter, "Aether Arbiter base URL")
	notary := flag.String("notary", arena.DefaultMainnet.Notary, "Aether Notary base URL")
	rpc := flag.String("rpc", arena.DefaultMainnet.RPC, "CometBFT RPC (status only; never tx_search)")
	grpcEndpoint := flag.String("grpc", "", "optional node gRPC for transaction lookup by hash")
	chainID := flag.String("chain-id", arena.DefaultMainnet.ChainID, "chain ID")
	staticDir := flag.String("static", "", "arena-web build directory to serve beside the API")
	flag.Parse()

	cache := arena.NewCache()
	var src arena.Source
	if *demo {
		src = arena.NewDemo()
		log.Printf("arena demo mode (offline fixtures)")
	} else {
		live := arena.NewLive(arena.Endpoints{
			Explorer: *explorer, Jobs: *jobsURL, Arbiter: *arbiter, Notary: *notary,
			RPC: *rpc, GRPC: *grpcEndpoint, ChainID: *chainID,
		}, cache)
		defer live.Close()
		src = live
		log.Printf("arena live mode: explorer %s jobs %s arbiter %s notary %s", *explorer, *jobsURL, *arbiter, *notary)
	}

	api := arena.NewServer(src).Handler()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="8" fill="#0a0908"/><circle cx="16" cy="16" r="7" fill="#c0503a"/></svg>`))
	})
	if *staticDir != "" {
		if _, err := os.Stat(filepath.Join(*staticDir, "index.html")); err != nil {
			log.Fatalf("--static %s: %v", *staticDir, err)
		}
		mux.Handle("/", spaFallback(*staticDir, http.FileServer(http.Dir(*staticDir))))
	} else {
		mux.Handle("/", api)
	}

	srv := &http.Server{Addr: *listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	log.Printf("arena listening on %s", *listen)
	log.Fatal(srv.ListenAndServe())
}

type notFoundInterceptor struct {
	http.ResponseWriter
	notFound bool
}

func (w *notFoundInterceptor) WriteHeader(status int) {
	if status == http.StatusNotFound {
		w.notFound = true
		h := w.ResponseWriter.Header()
		h.Del("Content-Type")
		h.Del("X-Content-Type-Options")
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *notFoundInterceptor) Write(b []byte) (int, error) {
	if w.notFound {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

func spaFallback(staticDir string, fileServer http.Handler) http.Handler {
	indexPath := filepath.Join(staticDir, "index.html")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nfw := &notFoundInterceptor{ResponseWriter: w}
		fileServer.ServeHTTP(nfw, r)
		if !nfw.notFound {
			return
		}
		if path.Ext(r.URL.Path) != "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, indexPath)
	})
}
