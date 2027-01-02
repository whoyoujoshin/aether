package wallet

import (
	"context"
	"testing"

	"github.com/cosmos/cosmos-sdk/client/grpc/node"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// priceNode is a node's cosmos.base.node.v1beta1 service answering with
// its minimum-gas-prices, as aetherd does.
type priceNode struct {
	node.UnimplementedServiceServer
	prices string
}

func (n *priceNode) Config(context.Context, *node.ConfigRequest) (*node.ConfigResponse, error) {
	return &node.ConfigResponse{MinimumGasPrice: n.prices}, nil
}

func feeAt(t *testing.T, prices, denom string, s FeeSetting) (string, error) {
	t.Helper()
	c := bufClient(t, func(srv *grpc.Server) { node.RegisterServiceServer(srv, &priceNode{prices: prices}) })
	fee, err := c.Fee(context.Background(), s, 400_000, denom)
	return fee.String(), err
}

// A fee in USDC on aether-1: priced from the node's minimum for the
// voucher's denom (the decided 0.0005 per gas beside 0.0001uaeth, the
// operator's minimum-gas-prices line in docs/OPERATOR.md), with the same
// 0.001 ceiling on a price taken from the node as for any denom.
func TestFee_MainnetUSDC(t *testing.T) {
	usdc, ok, err := MainnetNetwork.USDC.Asset()
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, MainnetUSDCDenom, usdc.Denom)
	decided := "0.0001uaeth,0.0005" + usdc.Denom

	// The node's USDC minimum, not its uaeth one: 0.0005 x 400,000 gas =
	// 200 base units, 0.0002 USDC.
	fee, err := feeAt(t, decided, usdc.Denom, FeeSetting{})
	require.NoError(t, err)
	require.Equal(t, "200"+usdc.Denom, fee)
	fee, err = feeAt(t, decided, usdc.Denom, FeeSetting{GasPrice: "auto", Tip: 2})
	require.NoError(t, err)
	require.Equal(t, "400"+usdc.Denom, fee, "the tip multiplies it")
	// The same node, a fee in AETH: its uaeth minimum.
	fee, err = feeAt(t, decided, BaseDenom, FeeSetting{})
	require.NoError(t, err)
	require.Equal(t, "40uaeth", fee)

	// Exactly the ceiling passes; above it the wallet refuses rather than
	// pay, whatever the node's uaeth price is.
	fee, err = feeAt(t, "0.0001uaeth,0.001"+usdc.Denom, usdc.Denom, FeeSetting{})
	require.NoError(t, err)
	require.Equal(t, "400"+usdc.Denom, fee)
	for _, price := range []string{"0.001000000000000001", "0.002", "1"} {
		_, err = feeAt(t, "0.0001uaeth,"+price+usdc.Denom, usdc.Denom, FeeSetting{})
		var above *GasPriceAboveCeilingError
		require.ErrorAs(t, err, &above, price)
		require.Equal(t, usdc.Denom, above.Price.Denom)
		require.ErrorContains(t, err, GasPriceAboveCeilingCode)
	}
	// A hand-given price isn't the node's and isn't capped.
	fee, err = feeAt(t, decided, usdc.Denom, FeeSetting{GasPrice: "0.002" + usdc.Denom})
	require.NoError(t, err)
	require.Equal(t, "800"+usdc.Denom, fee)

	// A node that doesn't list the voucher takes no USDC fee: the wallet
	// pays that node in AETH instead.
	fee, err = feeAt(t, "0.0001uaeth", usdc.Denom, FeeSetting{})
	require.NoError(t, err)
	require.Equal(t, "40uaeth", fee)
}
