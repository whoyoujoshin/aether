// Command receiptcheck verifies an Aether paid-response receipt or a
// standard x402 ML-DSA-65 offer-receipt and reports what it finds. It
// needs no private key.
//
//	receiptcheck receipt.json
//	receiptcheck --json receipt.b64
//	receiptcheck --grpc grpc.aethchain.org:443 receipt.json
//	receiptcheck --pubkey mldsa65.pub offer-receipt.json
//	receiptcheck dispute-bundle [--denial refund.json] receipt.json
//	receiptcheck verify-bundle bundle.json
//
// The input may be Aether receipt JSON, the X-PAYMENT-RECEIPT header,
// an x402 offer-receipt artifact, a compact JWS, a settlement header,
// or a 402 body. With no file, or "-", it reads stdin. --grpc applies
// the chain's stored-key rule for Aether ML-DSA-44 receipts and for an
// --authorization binding.
//
// Exit status: 0 if the artifact verifies, 1 if it does not, 2 on a
// usage or I/O error. A verified failed Aether call still exits 0: the
// report's failedPaidCall field is the finding.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa65"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/paywall/refunds"
	"github.com/whoyoujoshin/aether/wallet"
)

func init() { app.SetAddressPrefixes() }

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "dispute-bundle":
			return runDisputeBundle(args[1:], stdin, stdout, stderr)
		case "verify-bundle":
			return runVerifyBundle(args[1:], stdin, stdout, stderr)
		}
	}
	fs := flag.NewFlagSet("receiptcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	grpcEndpoint := fs.String("grpc", "", "node gRPC endpoint; if set, the payee's stored key is read from the chain")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	pubkey := fs.String("pubkey", "", "ML-DSA-65 public key: base64, base64url, or an AKP JWK file; used when the JWS header has no jwk, and must match jwk when both are present")
	authPath := fs.String("authorization", "", "Aether ML-DSA-44 binding of the ML-DSA-65 key to the payee (X-AETHER-OFFER-RECEIPT-KEY JSON or header)")
	payTo := fs.String("pay-to", "", "expected payee address when checking --authorization")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: receiptcheck [--json] [--grpc host:port] [--pubkey key] [--authorization file] [--pay-to addr] [receipt|-]\n")
		fmt.Fprintf(stderr, "       receiptcheck dispute-bundle [--grpc host:port] [--denial refund.json] [receipt.json|-]\n")
		fmt.Fprintf(stderr, "       receiptcheck verify-bundle [--grpc host:port] [bundle.json|-]\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	raw, err := readReceipt(fs.Args(), stdin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}

	opt := paywall.AssessOptions{PayTo: *payTo, Now: time.Now().Unix()}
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
	rep := paywall.AssessAnyBytes(context.Background(), raw, opt)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	} else {
		fmt.Fprint(stdout, paywall.FormatArtifactReport(rep))
	}
	if !rep.Valid {
		return 1
	}
	return 0
}

func runDisputeBundle(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("receiptcheck dispute-bundle", flag.ContinueOnError)
	fs.SetOutput(stderr)
	grpcEndpoint := fs.String("grpc", "", "node gRPC endpoint; if set, the payee's stored key is read from the chain")
	denialPath := fs.String("denial", "", "optional refund-denial JSON from POST /x402/refund")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	raw, err := readReceipt(fs.Args(), stdin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	var denial []byte
	if *denialPath != "" {
		denial, err = os.ReadFile(*denialPath)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	b, err := refunds.MakeBundle(context.Background(), dialKeys(*grpcEndpoint), raw, denial)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(b); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return 0
}

func runVerifyBundle(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("receiptcheck verify-bundle", flag.ContinueOnError)
	fs.SetOutput(stderr)
	grpcEndpoint := fs.String("grpc", "", "node gRPC endpoint; if set, the payee's stored key is read from the chain")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	raw, err := readReceipt(fs.Args(), stdin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	b, err := refunds.VerifyBundle(context.Background(), dialKeys(*grpcEndpoint), raw)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(b); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return 0
}

func dialKeys(grpcEndpoint string) wallet.AccountKeys {
	if grpcEndpoint == "" {
		return nil
	}
	return wallet.DialAccountKeys{Endpoint: grpcEndpoint}
}

func readReceipt(args []string, stdin io.Reader) ([]byte, error) {
	switch len(args) {
	case 0:
		return io.ReadAll(stdin)
	case 1:
		if args[0] == "-" {
			return io.ReadAll(stdin)
		}
		return os.ReadFile(args[0])
	default:
		return nil, fmt.Errorf("receiptcheck: one receipt file, or stdin")
	}
}

func loadPub(pathOrKey string) (*mldsa65.PublicKey, error) {
	raw := []byte(pathOrKey)
	if bz, err := os.ReadFile(pathOrKey); err == nil {
		raw = bz
	}
	raw = trimSpace(raw)
	if len(raw) > 0 && raw[0] == '{' {
		return mldsa65.ParseJWK(raw)
	}
	if b, err := base64.StdEncoding.DecodeString(string(raw)); err == nil {
		return mldsa65.ParsePublicKey(b)
	}
	if b, err := base64.RawURLEncoding.DecodeString(string(raw)); err == nil {
		return mldsa65.ParsePublicKey(b)
	}
	return nil, fmt.Errorf("receiptcheck: --pubkey is not an ML-DSA-65 key")
}

func loadAuthorization(path string) (*paywall.OfferReceiptAuthorization, error) {
	bz, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	bz = trimSpace(bz)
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

func trimSpace(b []byte) []byte {
	i, j := 0, len(b)
	for i < j && (b[i] == ' ' || b[i] == '\n' || b[i] == '\r' || b[i] == '\t') {
		i++
	}
	for j > i && (b[j-1] == ' ' || b[j-1] == '\n' || b[j-1] == '\r' || b[j-1] == '\t') {
		j--
	}
	return b[i:j]
}
