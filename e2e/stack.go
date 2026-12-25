package e2e

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/wallet"
)

func init() { app.SetAddressPrefixes() }

// Ports are the ephemeral listeners of one stack.
type Ports struct {
	RPC, P2P, GRPC                         int
	Facilitator, Paywall, Gateway, Metrics int
	Arbiter, Jobcheck, Jobboard            int
	Upstream, FailUpstream                 int
}

func allocPorts() Ports {
	return Ports{
		RPC: MustFreePort(), P2P: MustFreePort(), GRPC: MustFreePort(),
		Facilitator: MustFreePort(), Paywall: MustFreePort(), Gateway: MustFreePort(), Metrics: MustFreePort(),
		Arbiter: MustFreePort(), Jobcheck: MustFreePort(), Jobboard: MustFreePort(),
		Upstream: MustFreePort(), FailUpstream: MustFreePort(),
	}
}

// Stack is one running localnet and its off-chain services.
type Stack struct {
	Repo     string
	Work     string
	NodeHome string
	Bin      map[string]string
	Ports    Ports
	Accounts map[string]Account
	Wallet   *wallet.Wallet
	Client   *wallet.Client
	Procs    *Procs

	node, facilitator, paywall, gateway, arbiter, jobcheck, jobboard *Proc

	upstream, failUpstream *http.Server
	failMode               bool
	failMu                 sync.Mutex

	jobcheckPub string
	cleanupOnce sync.Once
	keepWork    bool
}

// Options control Start.
type Options struct {
	Work     string // empty: temp dir
	KeepWork bool
	Repo     string // empty: discover
}

// Start builds binaries, boots the chain and every service, and
// installs a signal handler that tears the stack down.
func Start(opts Options) (*Stack, error) {
	repo := opts.Repo
	if repo == "" {
		var err error
		repo, err = RepoRoot()
		if err != nil {
			return nil, err
		}
	}
	work := opts.Work
	if work == "" {
		var err error
		work, err = os.MkdirTemp("", "aether-e2e-*")
		if err != nil {
			return nil, err
		}
	} else if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, err
	}

	s := &Stack{
		Repo:     repo,
		Work:     work,
		NodeHome: filepath.Join(work, "node"),
		Ports:    allocPorts(),
		Accounts: map[string]Account{},
		Procs:    &Procs{},
		keepWork: opts.KeepWork,
	}
	s.installSignals()

	var err error
	s.Bin, err = buildAll(repo, filepath.Join(work, "bin"))
	if err != nil {
		s.Stop()
		return nil, err
	}
	s.Wallet, err = openKeyring(filepath.Join(work, "keyring"))
	if err != nil {
		s.Stop()
		return nil, err
	}
	if err := s.initChain(); err != nil {
		s.dumpLogs(os.Stderr)
		s.Stop()
		return nil, err
	}
	s.Client, err = wallet.NewClient(s.GRPC())
	if err != nil {
		s.Stop()
		return nil, err
	}
	if err := s.startNode(); err != nil {
		s.dumpLogs(os.Stderr)
		s.Stop()
		return nil, err
	}
	if err := s.startUpstreams(); err != nil {
		s.Stop()
		return nil, err
	}
	if err := s.startServices(); err != nil {
		s.dumpLogs(os.Stderr)
		s.Stop()
		return nil, err
	}
	return s, nil
}

func (s *Stack) dumpLogs(w io.Writer) {
	dir := filepath.Join(s.Work, "logs")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if len(b) > 3000 {
			b = b[len(b)-3000:]
		}
		fmt.Fprintf(w, "--- %s ---\n%s\n", e.Name(), b)
	}
}

func (s *Stack) installSignals() {
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-ch
		s.Stop()
		os.Exit(1)
	}()
}

// RPC is the node's CometBFT RPC URL.
func (s *Stack) RPC() string { return fmt.Sprintf("http://127.0.0.1:%d", s.Ports.RPC) }

// GRPC is host:port of the node's gRPC.
func (s *Stack) GRPC() string { return fmt.Sprintf("127.0.0.1:%d", s.Ports.GRPC) }

func (s *Stack) FacilitatorURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", s.Ports.Facilitator)
}
func (s *Stack) PaywallURL() string { return fmt.Sprintf("http://127.0.0.1:%d", s.Ports.Paywall) }
func (s *Stack) GatewayURL() string { return fmt.Sprintf("http://127.0.0.1:%d", s.Ports.Gateway) }
func (s *Stack) ArbiterURL() string { return fmt.Sprintf("http://127.0.0.1:%d", s.Ports.Arbiter) }
func (s *Stack) JobboardURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", s.Ports.Jobboard)
}

func (s *Stack) startUpstreams() error {
	okMux := http.NewServeMux()
	okMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.failMu.Lock()
		fail := s.failMode
		s.failMu.Unlock()
		if fail {
			http.Error(w, "upstream failed", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"service":"e2e"}`))
	})
	s.upstream = &http.Server{Addr: fmt.Sprintf("127.0.0.1:%d", s.Ports.Upstream), Handler: okMux}
	go func() { _ = s.upstream.ListenAndServe() }()

	failMux := http.NewServeMux()
	failMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "seller upstream failed", http.StatusInternalServerError)
	})
	s.failUpstream = &http.Server{Addr: fmt.Sprintf("127.0.0.1:%d", s.Ports.FailUpstream), Handler: failMux}
	go func() { _ = s.failUpstream.ListenAndServe() }()

	if err := waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/", s.Ports.Upstream), 5*time.Second); err != nil {
		return err
	}
	return nil
}

// SetUpstreamFail makes the paywall's upstream answer 502.
func (s *Stack) SetUpstreamFail(fail bool) {
	s.failMu.Lock()
	s.failMode = fail
	s.failMu.Unlock()
}

func (s *Stack) startServices() error {
	if err := s.startFacilitator(); err != nil {
		return err
	}
	if err := s.startPaywall(); err != nil {
		return err
	}
	if err := s.startGateway(); err != nil {
		return err
	}
	if err := s.startJobboard(); err != nil {
		return err
	}
	if err := s.startJobcheck(); err != nil {
		return err
	}
	if err := s.startArbiter(); err != nil {
		return err
	}
	return nil
}

func (s *Stack) startFacilitator() error {
	claims := filepath.Join(s.Work, "facilitator-claims")
	if err := os.MkdirAll(claims, 0o700); err != nil {
		return err
	}
	p, err := s.Procs.Start("facilitator", s.Bin["facilitator"], filepath.Join(s.Work, "logs", "facilitator.log"), nil,
		"--listen", fmt.Sprintf("127.0.0.1:%d", s.Ports.Facilitator),
		"--grpc", s.GRPC(),
		"--chain-id", chainID,
		"--claims-dir", claims,
		"--require-claims",
		"--rate-per-min", "0",
	)
	if err != nil {
		return err
	}
	s.facilitator = p
	return waitHTTP(s.FacilitatorURL()+"/healthz", 20*time.Second)
}

func (s *Stack) startPaywall() error {
	claims := filepath.Join(s.Work, "paywall-claims")
	if err := os.MkdirAll(claims, 0o700); err != nil {
		return err
	}
	p, err := s.Procs.Start("paywall", s.Bin["paywall"], filepath.Join(s.Work, "logs", "paywall.log"), nil,
		"--listen", fmt.Sprintf("127.0.0.1:%d", s.Ports.Paywall),
		"--upstream", fmt.Sprintf("http://127.0.0.1:%d", s.Ports.Upstream),
		"--pay-to", s.Accounts["payee"].Address,
		"--price", "0.001 AETH",
		"--grpc", s.GRPC(),
		"--chain-id", chainID,
		"--name", "e2e-paywall",
		"--public-url", s.PaywallURL(),
		"--settlement-claims", claims,
		"--receipt-key", "payee",
		"--keyring-dir", filepath.Join(s.Work, "keyring"),
		"--keyring-backend", "test",
	)
	if err != nil {
		return err
	}
	s.paywall = p
	return waitHTTP(s.PaywallURL()+"/", 20*time.Second)
}

func (s *Stack) startGateway() error {
	data := filepath.Join(s.Work, "gateway")
	p, err := s.Procs.Start("x402gateway", s.Bin["x402gateway"], filepath.Join(s.Work, "logs", "x402gateway.log"), nil,
		"--listen", fmt.Sprintf("127.0.0.1:%d", s.Ports.Gateway),
		"--metrics-listen", fmt.Sprintf("127.0.0.1:%d", s.Ports.Metrics),
		"--data", data,
		"--public-url", "http://"+gatewayHost,
		"--gateway-host", gatewayHost,
		"--console-host", consoleHost,
		"--grpc", s.GRPC(),
		"--chain-id", chainID,
		"--allow-private",
	)
	if err != nil {
		return err
	}
	s.gateway = p
	return waitHTTPHost(s.GatewayURL()+"/healthz", gatewayHost, 20*time.Second)
}

func (s *Stack) startJobboard() error {
	p, err := s.Procs.Start("jobboard", s.Bin["jobboard"], filepath.Join(s.Work, "logs", "jobboard.log"), nil,
		"--listen", fmt.Sprintf("127.0.0.1:%d", s.Ports.Jobboard),
		"--grpc", s.GRPC(),
		"--dir", filepath.Join(s.Work, "jobs"),
		"--chain-id", chainID,
	)
	if err != nil {
		return err
	}
	s.jobboard = p
	return waitHTTP(s.JobboardURL()+"/jobs/healthz", 20*time.Second)
}

func (s *Stack) startJobcheck() error {
	dir := filepath.Join(s.Work, "jobcheck")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	secret := filepath.Join(dir, "hmac.secret")
	if err := os.WriteFile(secret, []byte("e2e-jobcheck-hmac-secret-32bytes!!"), 0o600); err != nil {
		return err
	}
	keyFile := filepath.Join(dir, "sign.key")
	out, err := runCmd(s.Bin["jobcheckd"], "init-key", "--key-file", keyFile)
	if err != nil {
		return fmt.Errorf("jobcheckd init-key: %w\n%s", err, out)
	}
	pub := ""
	for _, line := range splitLines(out) {
		const pfx = "jobcheckd public key: "
		if len(line) > len(pfx) && line[:len(pfx)] == pfx {
			pub = line[len(pfx):]
		}
	}
	if pub == "" {
		return fmt.Errorf("jobcheckd init-key printed no public key:\n%s", out)
	}
	s.jobcheckPub = pub
	p, err := s.Procs.Start("jobcheckd", s.Bin["jobcheckd"], filepath.Join(s.Work, "logs", "jobcheckd.log"), nil,
		"--listen", fmt.Sprintf("127.0.0.1:%d", s.Ports.Jobcheck),
		"--backend", "mock",
		"--allow-mock",
		"--allow-shared-host",
		"--secret-file", secret,
		"--key-file", keyFile,
	)
	if err != nil {
		return err
	}
	s.jobcheck = p
	return waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/healthz", s.Ports.Jobcheck), 15*time.Second)
}

func (s *Stack) startArbiter() error {
	p, err := s.Procs.Start("arbiter", s.Bin["arbiter"], filepath.Join(s.Work, "logs", "arbiter.log"), nil,
		"--listen", fmt.Sprintf("127.0.0.1:%d", s.Ports.Arbiter),
		"--grpc", s.GRPC(),
		"--chain-id", chainID,
		"--keyring-dir", filepath.Join(s.Work, "keyring"),
		"--keyring-backend", "test",
		"--key", "arbiter",
		"--dir", filepath.Join(s.Work, "rulings"),
		"--job-board", s.JobboardURL()+"/jobs",
		"--public-url", s.ArbiterURL(),
		"--no-judge",
		"--job-checks", "runner",
		"--job-check-runner", fmt.Sprintf("http://127.0.0.1:%d", s.Ports.Jobcheck),
		"--job-check-secret-file", filepath.Join(s.Work, "jobcheck", "hmac.secret"),
		"--job-check-pubkey", s.jobcheckPub,
		"--gas-price", minGasPrice,
	)
	if err != nil {
		return err
	}
	s.arbiter = p
	return waitHTTP(s.ArbiterURL()+"/help", 20*time.Second)
}

// RestartPaywall SIGKILLs the paywall and starts it again on the same
// port and durable claims directory.
func (s *Stack) RestartPaywall() error {
	if err := s.paywall.Kill(); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	return s.startPaywall()
}

// RestartFacilitator SIGKILLs the facilitator and starts it again with
// the same durable --claims-dir.
func (s *Stack) RestartFacilitator() error {
	if err := s.facilitator.Kill(); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	return s.startFacilitator()
}

// Stop kills every child, closes the node client, and removes the work
// directory unless KeepWork was set.
func (s *Stack) Stop() {
	s.cleanupOnce.Do(func() {
		if s.upstream != nil {
			_ = s.upstream.Close()
		}
		if s.failUpstream != nil {
			_ = s.failUpstream.Close()
		}
		if s.Procs != nil {
			s.Procs.StopAll()
		}
		if s.Client != nil {
			_ = s.Client.Close()
		}
		if !s.keepWork && s.Work != "" {
			_ = os.RemoveAll(s.Work)
		}
	})
}

// TrackedPorts returns every TCP port the stack bound.
func (s *Stack) TrackedPorts() []int {
	p := s.Ports
	return []int{p.RPC, p.P2P, p.GRPC, p.Facilitator, p.Paywall, p.Gateway, p.Metrics, p.Arbiter, p.Jobcheck, p.Jobboard, p.Upstream, p.FailUpstream}
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
