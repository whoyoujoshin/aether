package paywall

import (
	"encoding/hex"
	"testing"
	"unicode/utf8"
)

func FuzzMemoFor(f *testing.F) {
	f.Add("x402-AAAA")
	f.Add("")
	f.Fuzz(func(t *testing.T, invoice string) {
		got := MemoFor(invoice)
		if len(got) != 64 {
			t.Fatalf("memo length %d", len(got))
		}
		if _, err := hex.DecodeString(got); err != nil {
			t.Fatal(err)
		}
		if MemoFor(invoice) != got {
			t.Fatal("MemoFor not deterministic")
		}
	})
}

func FuzzParseInvoice(f *testing.F) {
	f.Add("x402-AAAA")
	f.Add("")
	f.Add("not-an-invoice")
	f.Fuzz(func(t *testing.T, s string) {
		p := &Paywall{secret: []byte("fuzz-secret-bytes")}
		_, _ = p.parseInvoice(s)
	})
}

func FuzzDecodeHeader(f *testing.F) {
	f.Add("")
	f.Add("e30=") // {}
	f.Add("!!!!")
	f.Fuzz(func(t *testing.T, header string) {
		var rec Receipt
		_ = DecodeHeader(header, &rec)
		_, _ = DecodeReceipt(header)
	})
}

func FuzzReceiptVerify(f *testing.F) {
	f.Add("cosmos:aether-1", "pay", "payer", "1", "GET", "h", "/", 200)
	f.Fuzz(func(t *testing.T, network, payTo, payer, amount, method, host, path string, status int) {
		if !utf8.ValidString(network + payTo + payer + amount + method + host + path) {
			return
		}
		r := Receipt{
			X402Version: X402Version, Network: network, PayTo: payTo, Payer: payer,
			Scheme: Scheme, Payment: "AB", Amount: amount, Method: method, Host: host, Path: path,
			RequestHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Status:      status, At: 1, Signer: "YQ==", Signature: "YQ==",
		}
		_ = r.wellFormed()
		_ = r.Verify()
	})
}

func FuzzServiceSlug(f *testing.F) {
	f.Add("Aether hello")
	f.Add("")
	f.Fuzz(func(t *testing.T, name string) {
		_ = ServiceSlug(name)
	})
}
