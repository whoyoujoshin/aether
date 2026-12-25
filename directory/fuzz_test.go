package directory

import (
	"strings"
	"testing"
	"unicode/utf8"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/wallet"
)

func FuzzNormalizeURL(f *testing.F) {
	f.Add("https://Weather.Example/")
	f.Add("http://api.example:8402/v1")
	f.Add("https://u:p@x")
	f.Add("https://x/?a=1")
	f.Add("")
	f.Add("ftp://x")
	f.Fuzz(func(t *testing.T, raw string) {
		got, err := NormalizeURL(raw)
		if err != nil {
			return
		}
		if got == "" || strings.HasSuffix(got, "/") {
			t.Fatalf("normalized URL %q from %q", got, raw)
		}
		again, err := NormalizeURL(got)
		if err != nil || again != got {
			t.Fatalf("NormalizeURL not idempotent: %q -> %q (%v)", got, again, err)
		}
	})
}

func FuzzPaymentFits(f *testing.F) {
	f.Add(int64(500), int64(1), int64(500), int64(1000))
	f.Add(int64(1), int64(1), int64(500), int64(0))
	f.Fuzz(func(t *testing.T, amount, price, sibA, sibB int64) {
		if amount < 0 || price < 0 || sibA < 0 || sibB < 0 {
			return
		}
		a, p := sdkmath.NewInt(amount), sdkmath.NewInt(price)
		sibs := []sdkmath.Int{p, sdkmath.NewInt(sibA), sdkmath.NewInt(sibB)}
		got := PaymentFits(a, p, sibs)
		if !p.IsPositive() && got {
			t.Fatal("non-positive price fitted")
		}
		if p.IsPositive() && a.LT(p) && got {
			t.Fatal("underpayment fitted")
		}
		if got && !PaymentFits(a, p, sibs) {
			t.Fatal("PaymentFits not deterministic")
		}
	})
}

func FuzzAssess(f *testing.F) {
	f.Add("https://w.example", "payee", int64(10), int64(20_000), uint32(0), "inv")
	f.Fuzz(func(t *testing.T, url, payTo string, height, amount int64, code uint32, memo string) {
		if !utf8.ValidString(url) || !utf8.ValidString(payTo) || !utf8.ValidString(memo) {
			return
		}
		if amount < 0 {
			amount = 0
		}
		paid := []wallet.IncomingPayment{{
			Hash: "TX", Height: height, Code: code, From: "alice", Memo: memo,
			Amount: sdk.NewCoins(sdk.NewInt64Coin(wallet.BaseDenom, amount)),
		}}
		rep := Assess(url, payTo, wallet.BaseDenom, paid, nil, 1)
		if rep.Stats.Payments < 0 || rep.Stats.Payers < 0 {
			t.Fatal("negative stats")
		}
		if rep.Stats.Volume.IsNil() || rep.Stats.Volume.IsNegative() {
			t.Fatal("bad volume")
		}
	})
}
