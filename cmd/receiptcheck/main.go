// Command receiptcheck verifies an Aether paid-response receipt and
// reports the payment, the HTTP status, and whether the receipt is
// evidence of a paid call that failed. It needs no private key.
//
//	receiptcheck receipt.json
//	receiptcheck --json receipt.b64
//	receiptcheck --grpc grpc.aethchain.org:443 receipt.json
//
// The receipt may be JSON or the X-PAYMENT-RECEIPT header value. With
// no file, or "-", it reads stdin. --grpc applies the chain's stored-key
// rule, so a rotated payee's retired key is refused.
//
// Exit status: 0 if the receipt verifies, 1 if it does not, 2 on a usage
// or I/O error. A verified failed call still exits 0: the report's
// failedPaidCall field is the finding.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

func init() { app.SetAddressPrefixes() }

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("receiptcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	grpcEndpoint := fs.String("grpc", "", "node gRPC endpoint; if set, the payee's stored key is read from the chain")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: receiptcheck [--json] [--grpc host:port] [receipt.json|-]\n")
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

	var keys wallet.AccountKeys
	if *grpcEndpoint != "" {
		keys = wallet.DialAccountKeys{Endpoint: *grpcEndpoint}
	}
	rep := paywall.AssessReceiptBytes(context.Background(), keys, raw)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	} else {
		fmt.Fprint(stdout, paywall.FormatReceiptReport(rep))
	}
	if !rep.Valid {
		return 1
	}
	return 0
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
