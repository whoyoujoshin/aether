package directory

import (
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
