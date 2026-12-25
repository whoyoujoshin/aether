// Command jobcheckd is the isolated runner for checked jobs
// (docs/JOB-CHECK-RUNNER.md). It runs a job's pinned check in a
// locked-down container and returns a signed verdict. The hosted
// Arbiter calls it over HTTP; this process is meant to live on a
// separate VM so the Arbiter host never gets Docker.
//
//	jobcheckd init-key --key-file /var/lib/aether-jobcheck/sign.key
//	jobcheckd --listen 127.0.0.1:8503 --backend docker \
//	  --secret-file /etc/aether-jobcheck/hmac.secret \
//	  --key-file /var/lib/aether-jobcheck/sign.key
//
// It must run on its own dedicated server, NEVER on Tokyo, London, or
// sync4. systemd credentials "hmac" and "sign-key" are used when the
// matching --secret-file / --key-file flags are empty.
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
	"path/filepath"
	"syscall"
	"time"

	"github.com/whoyoujoshin/aether/internal/metrics"
	"github.com/whoyoujoshin/aether/jobcheck"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "init-key" {
		initKey(os.Args[2:])
		return
	}
	listen := flag.String("listen", "127.0.0.1:8503", "address to serve on (loopback, or a private interface the Arbiter can reach)")
	allowSharedHost := flag.Bool("allow-shared-host", false, "skip the Tokyo/London/sync4 refusal (tests and local development only; never on a production runner)")
	backend := flag.String("backend", "docker", `"docker" runs checks in a locked-down container; "mock" is for tests only`)
	allowMock := flag.Bool("allow-mock", false, "permit --backend mock (never on a production runner)")
	dockerBin := flag.String("docker", "docker", "docker CLI (rootless Docker: leave this and set DOCKER_HOST)")
	secretFile := flag.String("secret-file", "", "file holding the shared HMAC secret (at least 32 bytes)")
	keyFile := flag.String("key-file", "", "file holding the hex Ed25519 signing key")
	maxOutput := flag.Int("max-output-bytes", jobcheck.DefaultMaxOutputBytes, "most stdout+stderr a check may produce")
	tlsCert := flag.String("tls-cert", "", "TLS certificate (optional: or terminate TLS in front)")
	tlsKey := flag.String("tls-key", "", "TLS private key")
	metricsAddr := flag.String("metrics-addr", "", "loopback address for Prometheus /metrics (empty: off). A bare port binds 127.0.0.1")
	flag.Parse()

	if !*allowSharedHost {
		if err := jobcheck.RefuseSharedHost("", nil); err != nil {
			log.Fatal(err)
		}
	}

	secretPath := credentialOr(*secretFile, "hmac")
	keyPath := credentialOr(*keyFile, "sign-key")
	if secretPath == "" || keyPath == "" {
		log.Fatal("--secret-file and --key-file are required (or systemd credentials hmac and sign-key)")
	}
	secret, err := jobcheck.LoadSecret(secretPath)
	if err != nil {
		log.Fatal(err)
	}
	priv, err := jobcheck.LoadPrivateKey(keyPath)
	if err != nil {
		log.Fatalf("--key-file: %v", err)
	}

	lim := jobcheck.Limits{MaxOutputBytes: *maxOutput}
	var exec jobcheck.Executor
	switch *backend {
	case "docker":
		exec = jobcheck.Docker{Bin: *dockerBin, Limits: lim}
	case "mock":
		if !*allowMock {
			log.Fatal(`--backend mock needs --allow-mock (tests only)`)
		}
		exec = jobcheck.Mock{}
	default:
		log.Fatalf(`--backend %q: "docker" or "mock"`, *backend)
	}

	srv := &jobcheck.Server{Secret: secret, Key: priv, Exec: exec, Limits: lim, Log: log.Default()}
	handler := srv.Handler()
	if *metricsAddr != "" {
		jm := newJobcheckMetrics()
		handler = jm.wrap(handler)
		if _, err := metrics.Start(*metricsAddr, jm.reg.Handler()); err != nil {
			log.Fatalf("--metrics-addr: %v", err)
		}
		log.Printf("jobcheckd metrics on %s", *metricsAddr)
	}
	httpSrv := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(sctx)
	}()

	log.Printf("jobcheckd on %s backend %s runner %s", *listen, *backend, jobcheck.PublicKeyHex(priv))
	var serveErr error
	if *tlsCert != "" || *tlsKey != "" {
		if *tlsCert == "" || *tlsKey == "" {
			log.Fatal("--tls-cert and --tls-key must be set together")
		}
		serveErr = httpSrv.ListenAndServeTLS(*tlsCert, *tlsKey)
	} else {
		serveErr = httpSrv.ListenAndServe()
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		log.Fatal(serveErr)
	}
}

func credentialOr(flagPath, credName string) string {
	if flagPath != "" {
		return flagPath
	}
	d := os.Getenv("CREDENTIALS_DIRECTORY")
	if d == "" {
		return ""
	}
	p := filepath.Join(d, credName)
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

func initKey(args []string) {
	fs := flag.NewFlagSet("init-key", flag.ExitOnError)
	keyFile := fs.String("key-file", "", "where to write the hex Ed25519 private key (mode 0600)")
	_ = fs.Parse(args)
	if *keyFile == "" {
		log.Fatal("--key-file is required")
	}
	if err := jobcheck.RefuseSharedHost("", nil); err != nil {
		log.Fatal(err)
	}
	if _, err := os.Stat(*keyFile); err == nil {
		log.Fatalf("%s already exists", *keyFile)
	}
	if err := os.MkdirAll(filepath.Dir(*keyFile), 0o700); err != nil {
		log.Fatal(err)
	}
	pub, err := jobcheck.GenerateKey(*keyFile)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("jobcheckd public key: %s\n", pub)
	fmt.Println("Give this public key to the Arbiter as --job-check-pubkey. The private key never leaves this host.")
}
