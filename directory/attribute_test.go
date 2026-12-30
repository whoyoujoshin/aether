package directory

import (
	"encoding/json"
	"os"
	"testing"

	sdkmath "cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/wallet"
)

func TestPaymentFits_SharedPayeeUsesHighestCoveredPrice(t *testing.T) {
	hello, pulse, address, arbiter := sdkmath.NewInt(1), sdkmath.NewInt(500), sdkmath.NewInt(1000), sdkmath.NewInt(20_000_000)
	siblings := []sdkmath.Int{hello, pulse, pulse, address, arbiter}

	require.True(t, PaymentFits(sdkmath.NewInt(1), hello, siblings), "a 1 uaeth payment is hello's")
	require.False(t, PaymentFits(sdkmath.NewInt(500), hello, siblings), "a 500 uaeth payment is not hello's")
	require.True(t, PaymentFits(sdkmath.NewInt(500), pulse, siblings))
	require.False(t, PaymentFits(sdkmath.NewInt(500), address, siblings))
	require.False(t, PaymentFits(sdkmath.NewInt(500), arbiter, siblings))
	require.True(t, PaymentFits(sdkmath.NewInt(1000), address, siblings))
	require.False(t, PaymentFits(sdkmath.NewInt(1000), pulse, siblings), "1000 covers address, the higher price")
	require.True(t, PaymentFits(sdkmath.NewInt(2), hello, siblings), "an overpay of hello still covers only hello")
}

func TestFilterPayments_SharedPayeeDropsSiblingPurchases(t *testing.T) {
	payee, alice := addr("payee"), addr("alice")
	paid := []wallet.IncomingPayment{
		pay(10, alice, "inv", 500, 0),
		pay(11, alice, "inv", 1, 0),
		pay(12, payee, "self", 500, 0),
	}
	hello := FilterPayments(paid, payee, wallet.BaseDenom, sdkmath.NewInt(1), []sdkmath.Int{sdkmath.NewInt(1), sdkmath.NewInt(500)}, false)
	require.Len(t, hello, 1)
	require.Equal(t, int64(11), hello[0].Height)

	pulse := FilterPayments(paid, payee, wallet.BaseDenom, sdkmath.NewInt(500), []sdkmath.Int{sdkmath.NewInt(1), sdkmath.NewInt(500)}, false)
	require.Len(t, pulse, 1)
	require.Equal(t, int64(10), pulse[0].Height)
}

func TestAssess_HelloDoesNotInheritASiblingServicesPayment(t *testing.T) {
	payee, alice := addr("payee"), addr("alice")
	paid := []wallet.IncomingPayment{pay(10, alice, "inv", 500, 0)}
	helloPaid := FilterPayments(paid, payee, wallet.BaseDenom, sdkmath.NewInt(1), []sdkmath.Int{sdkmath.NewInt(1), sdkmath.NewInt(500)}, false)
	rep := Assess("https://hello.example", payee, wallet.BaseDenom, helloPaid, nil, 1)
	require.Equal(t, 0, rep.Stats.Payments)
	require.True(t, rep.Stats.Volume.IsZero())
}

// The opener's 0.001 AETH to a payee it opened is not a sale, even when it
// matches the price (a seller found its listing at "2 payments, 2 payers"
// after one purchase).
func TestAssess_TheOpenersTransferIsNotAPurchase(t *testing.T) {
	payee, buyer := addr("payee"), addr("buyer")
	paid := []wallet.IncomingPayment{
		pay(10, OpenerAccount, "", 1000, 0),
		pay(20, buyer, "inv", 1000, 0),
	}
	rep := Assess("https://seller.example", payee, wallet.BaseDenom, paid, nil, 1)
	require.Equal(t, 1, rep.Stats.Payments)
	require.Equal(t, 1, rep.Stats.Payers)
	require.Equal(t, int64(1000), rep.Stats.Volume.Int64())

	shared := FilterPayments(paid, payee, wallet.BaseDenom, sdkmath.NewInt(1000), []sdkmath.Int{sdkmath.NewInt(1), sdkmath.NewInt(1000)}, false)
	require.Len(t, shared, 1)
	require.Equal(t, buyer, shared[0].From)
}

// The opener's account here is the one the TypeScript and Python clients
// skip (clients/testdata/opener.json).
func TestOpenerAccount_SharedVector(t *testing.T) {
	bz, err := os.ReadFile("../clients/testdata/opener.json")
	require.NoError(t, err)
	var v struct {
		Account string `json:"mainnetAccount"`
	}
	require.NoError(t, json.Unmarshal(bz, &v))
	require.Equal(t, OpenerAccount, v.Account)
}
