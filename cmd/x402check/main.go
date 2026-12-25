// Command x402check is a third-party conformance checker for Aether
// x402 v2 sellers, facilitators, gateways, and discovery catalogs.
//
//	x402check probe <url>
//	x402check discovery <base-url>
//	x402check receipt <file-or-header>
//	x402check suite --self-test
//
// Default output is a pass/fail table. --json prints a machine-readable
// report. Exit 0 on pass, 1 on a failed check, 2 on usage or I/O error.
//
// suite defaults to --self-test (in-process, no live payment). Checking
// a remote host needs --live. Paying it also needs --broadcast, --grpc,
// --keyring-dir and --from.
package main

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/crypto/mldsa65"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402/conformance"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stderr, usage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	switch args[0] {
	case "probe":
		return runProbe(permute(args[1:]), stdout, stderr)
	case "discovery":
		return runDiscovery(permute(args[1:]), stdout, stderr)
	case "receipt":
		return runReceipt(permute(args[1:]), stdin, stdout, stderr)
	case "suite":
		return runSuite(permute(args[1:]), stdout, stderr)
	default:
		fmt.Fprintf(stderr, "x402check: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

const usage = `usage:
  x402check probe <url> [--json] [--network cosmos:aether-1] [--live]
  x402check discovery <base-url> [--json] [--network cosmos:aether-1] [--pay-to addr] [--live]
  x402check receipt <file-or-header> [--json] [--pubkey key] [--authorization file] [--pay-to addr] [--grpc host:port] [--max-age 24h]
  x402check suite [--self-test] [--url seller] [--facilitator url] [--discovery base] [--json]
                  [--live] [--broadcast] [--grpc host:port] [--chain-id aether-1]
                  [--keyring-dir dir] [--keyring-backend file] [--from name]

`

func runProbe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the report as JSON")
	network := fs.String("network", "cosmos:aether-1", "expected CAIP-2 network")
	live := fs.Bool("live", false, "allow a non-loopback URL")
	timeout := fs.Duration("timeout", 20*time.Second, "HTTP timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: x402check probe <url>")
		return 2
	}
	rep := conformance.Probe(fs.Arg(0), conformance.ProbeOptions{
		Network: *network, Live: *live, Timeout: *timeout,
	})
	return writeReport(rep, *asJSON, stdout, stderr)
}

func runDiscovery(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("discovery", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the report as JSON")
	network := fs.String("network", "", "filter / expected network (default: first listed, else cosmos:aether-1)")
	payTo := fs.String("pay-to", "", "payTo filter (default: first listed)")
	live := fs.Bool("live", false, "allow a non-loopback URL")
	timeout := fs.Duration("timeout", 20*time.Second, "HTTP timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: x402check discovery <base-url>")
		return 2
	}
	rep := conformance.Discovery(fs.Arg(0), conformance.DiscoveryOptions{
		Network: *network, PayTo: *payTo, Live: *live, Timeout: *timeout,
	})
	return writeReport(rep, *asJSON, stdout, stderr)
}

func runReceipt(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("receipt", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the report as JSON")
	pubkey := fs.String("pubkey", "", "ML-DSA-65 public key: base64, base64url, or an AKP JWK file")
	authPath := fs.String("authorization", "", "Aether ML-DSA-44 binding of the ML-DSA-65 key")
	payTo := fs.String("pay-to", "", "expected payee when checking --authorization")
	grpcEndpoint := fs.String("grpc", "", "node gRPC endpoint for the payee's stored key")
	maxAge := fs.Duration("max-age", 0, "refuse an x402 receipt older than this (0: no age bound)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(stderr, "usage: x402check receipt <file-or-header>")
		return 2
	}
	input := ""
	if fs.NArg() == 1 {
		input = fs.Arg(0)
	}
	var stdinBytes []byte
	if input == "" || input == "-" {
		var err error
		stdinBytes, err = io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	opt := conformance.ReceiptOptions{PayTo: *payTo, MaxAge: *maxAge, Now: time.Now()}
	if *grpcEndpoint != "" {
		opt.Keys = wallet.DialAccountKeys{Endpoint: *grpcEndpoint}
	}
	if *pubkey != "" {
		pub, err := loadPub(*pubkey)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		opt.Pub = pub
	}
	if *authPath != "" {
		a, err := loadAuthorization(*authPath)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		opt.Authorization = a
	}
	rep := conformance.Receipt(input, stdinBytes, opt)
	return writeReport(rep, *asJSON, stdout, stderr)
}

func runSuite(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("suite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the report as JSON")
	selfTest := fs.Bool("self-test", false, "run against an in-process mock (default when no target is given)")
	seller := fs.String("url", "", "seller URL to probe and, with --broadcast, pay")
	facilitator := fs.String("facilitator", "", "facilitator base URL")
	discovery := fs.String("discovery", "", "discovery catalog base URL")
	network := fs.String("network", "cosmos:aether-1", "expected CAIP-2 network")
	live := fs.Bool("live", false, "allow a non-loopback target")
	broadcast := fs.Bool("broadcast", false, "sign and settle payments (never implied)")
	grpcEndpoint := fs.String("grpc", "", "node gRPC for account number, sequence, and height")
	chainID := fs.String("chain-id", "aether-1", "chain id payments are signed for")
	keyringDir := fs.String("keyring-dir", "", "keyring directory of the payer")
	keyringBackend := fs.String("keyring-backend", "file", "keyring backend: file or test")
	from := fs.String("from", "", "payer key name in the keyring")
	timeout := fs.Duration("timeout", 90*time.Second, "HTTP timeout (settle waits for a block)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	opt := conformance.SuiteOptions{
		SelfTest:       *selfTest,
		URL:            *seller,
		Facilitator:    *facilitator,
		Discovery:      *discovery,
		Network:        *network,
		Live:           *live,
		Broadcast:      *broadcast,
		GRPC:           *grpcEndpoint,
		ChainID:        *chainID,
		KeyringDir:     *keyringDir,
		KeyringBackend: *keyringBackend,
		From:           *from,
		Timeout:        *timeout,
	}
	if !opt.SelfTest && opt.URL == "" && opt.Facilitator == "" && opt.Discovery == "" {
		opt.SelfTest = true
	}
	if opt.Broadcast && opt.SelfTest {
		// self-test pays the mock with an ephemeral key; --broadcast is redundant
	}
	if opt.Broadcast && !opt.SelfTest && (opt.GRPC == "" || opt.KeyringDir == "" || opt.From == "") {
		fmt.Fprintln(stderr, "x402check suite --broadcast needs --grpc, --keyring-dir and --from")
		return 2
	}
	rep := conformance.Suite(opt)
	return writeReport(rep, *asJSON, stdout, stderr)
}

// permute moves flags ahead of positional arguments so
// `probe <url> --json` works the same as `probe --json <url>`.
func permute(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") && takesValue(a) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func takesValue(flag string) bool {
	name := strings.TrimLeft(flag, "-")
	switch name {
	case "json", "live", "self-test", "broadcast", "help", "h":
		return false
	default:
		return true
	}
}

func writeReport(rep conformance.Report, asJSON bool, stdout, stderr io.Writer) int {
	var err error
	if asJSON {
		err = rep.WriteJSON(stdout)
	} else {
		err = rep.WriteTable(stdout)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if !rep.OK {
		return 1
	}
	return 0
}

func loadPub(pathOrKey string) (*mldsa65.PublicKey, error) {
	raw := []byte(pathOrKey)
	if bz, err := os.ReadFile(pathOrKey); err == nil {
		raw = bz
	}
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) > 0 && raw[0] == '{' {
		return mldsa65.ParseJWK(raw)
	}
	if b, err := base64.StdEncoding.DecodeString(string(raw)); err == nil {
		return mldsa65.ParsePublicKey(b)
	}
	if b, err := base64.RawURLEncoding.DecodeString(string(raw)); err == nil {
		return mldsa65.ParsePublicKey(b)
	}
	return nil, fmt.Errorf("x402check: --pubkey is not an ML-DSA-65 key")
}

func loadAuthorization(path string) (*paywall.OfferReceiptAuthorization, error) {
	bz, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	bz = []byte(strings.TrimSpace(string(bz)))
	var a paywall.OfferReceiptAuthorization
	if len(bz) > 0 && bz[0] == '{' {
		if err := json.Unmarshal(bz, &a); err != nil {
			return nil, err
		}
		return &a, nil
	}
	if err := paywall.DecodeHeader(string(bz), &a); err != nil {
		return nil, err
	}
	return &a, nil
}
