package dstplan

import (
	"errors"
	"fmt"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/bech32"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	ibctm "github.com/cosmos/ibc-go/v8/modules/light-clients/07-tendermint"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/relayer"
	"github.com/whoyoujoshin/aether/relayer/guarded"
)

func addr(t *testing.T, hrp string) string {
	t.Helper()
	s, err := bech32.ConvertAndEncode(hrp, make([]byte, 20))
	require.NoError(t, err)
	return s
}

// The failure seen on Tokyo: an update whose signer is the destination's
// address fails ValidateBasic's signer check under the default prefix,
// and passes it once the destination's prefix is in force.
func TestUpdateSignedForTheDestinationNeedsItsPrefix(t *testing.T) {
	for _, hrp := range []string{"osmo", "inj", "aether"} {
		sdk.GetConfig().SetBech32PrefixForAccount("cosmos", "cosmospub")
		msg, err := clienttypes.NewMsgUpdateClient("07-tendermint-0", &ibctm.Header{}, addr(t, hrp))
		require.NoError(t, err)
		require.ErrorContains(t, msg.ValidateBasic(), "address", hrp)

		// With the prefix in force the signer passes; the empty header
		// is what the message is refused for now.
		UsePrefix(&relayer.Chain{Bech32Prefix: hrp})
		err = msg.ValidateBasic()
		require.ErrorContains(t, err, "header", hrp)
		require.NotContains(t, err.Error(), "address", hrp)
	}
}

// Plan and the runner's PlanFunc set the destination's prefix before
// planning starts: here the chains have no node, so planning fails at
// once, and the prefix is already the destination's.
func TestPlanSetsTheDestinationPrefixFirst(t *testing.T) {
	sdk.GetConfig().SetBech32PrefixForAccount("cosmos", "cosmospub")
	src := &relayer.Chain{Name: "aether", Bech32Prefix: "aether"}
	dst := &relayer.Chain{Name: "osmosis", Bech32Prefix: "osmo"}
	_, err := Plan(src, dst, "07-tendermint-0", addr(t, "osmo"), guarded.PlanOptions{MaxMsgs: 1})
	require.Error(t, err)
	require.Equal(t, "osmo", sdk.GetConfig().GetBech32AccountAddrPrefix())

	sdk.GetConfig().SetBech32PrefixForAccount("cosmos", "cosmospub")
	r := &guarded.Runner{Src: dst, Dst: &relayer.Chain{Name: "aether", Bech32Prefix: "aether"}, ClientID: "07-tendermint-1"}
	_, err = For(r)(guarded.PlanOptions{MaxMsgs: 1})
	require.Error(t, err)
	require.Equal(t, "aether", sdk.GetConfig().GetBech32AccountAddrPrefix())
}

func TestUsePrefixLeavesAnEmptyOrEqualPrefix(t *testing.T) {
	sdk.GetConfig().SetBech32PrefixForAccount("aether", "aetherpub")
	UsePrefix(nil)
	UsePrefix(&relayer.Chain{})
	UsePrefix(&relayer.Chain{Bech32Prefix: "aether"})
	require.Equal(t, "aether", sdk.GetConfig().GetBech32AccountAddrPrefix())
}

// LogSends reports each landed transaction's gas limit and fee, passes
// the result through unchanged, and says nothing about a failed send.
func TestLogSendsReportsGasAndFee(t *testing.T) {
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	fee := sdk.NewCoins(sdk.NewInt64Coin("uosmo", 7339))
	fail := false
	r := &guarded.Runner{SendFunc: func(maxGas uint64, msgs ...sdk.Msg) (*guarded.Sent, error) {
		require.Equal(t, uint64(10_000_000), maxGas)
		if fail {
			return nil, &guarded.SendError{Stage: "gas", Err: errors.New("above the ceiling")}
		}
		return &guarded.Sent{Gas: 146775, Fee: fee}, nil
	}}
	LogSends(r, logf)

	sent, err := r.SendFunc(10_000_000, &clienttypes.MsgUpdateClient{})
	require.NoError(t, err)
	require.Equal(t, uint64(146775), sent.Gas)
	require.Equal(t, []string{"landed: 1 message(s), gas limit 146775, fee 7339uosmo"}, lines)

	fail = true
	_, err = r.SendFunc(10_000_000, &clienttypes.MsgUpdateClient{})
	require.ErrorContains(t, err, "above the ceiling")
	require.Len(t, lines, 1)
}
