package cli

import (
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/x/agentauth"
)

func init() { app.SetAddressPrefixes() }

func TestParseCoins(t *testing.T) {
	got, err := ParseCoins("")
	require.NoError(t, err)
	require.Nil(t, got)
	got, err = ParseCoins("5aeth")
	require.NoError(t, err)
	require.Equal(t, "5000000uaeth", got.String())
	got, err = ParseCoins("0.5AETH,3uusd")
	require.NoError(t, err)
	require.Equal(t, "500000uaeth,3uusd", got.String())
	for _, bad := range []string{"0uaeth", "0.0000001aeth", "nope"} {
		_, err := ParseCoins(bad)
		require.Error(t, err, bad)
	}
}

func TestGrantCappedMsg(t *testing.T) {
	granter := sdk.AccAddress(bytes32(1))
	grantee := sdk.AccAddress(bytes32(2)).String()
	exp := time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC).Unix()

	plain, err := GrantCappedMsg(granter, grantee, "5aeth", "", "", "", exp)
	require.NoError(t, err)
	auth, err := plain.GetAuthorization()
	require.NoError(t, err)
	_, ok := auth.(*banktypes.SendAuthorization)
	require.True(t, ok, "empty caps stay a SendAuthorization, got %T", auth)

	capped, err := GrantCappedMsg(granter, grantee, "5aeth", "0.5aeth", "2aeth", grantee, exp)
	require.NoError(t, err)
	auth, err = capped.GetAuthorization()
	require.NoError(t, err)
	got, ok := auth.(*agentauth.CappedSendAuthorization)
	require.True(t, ok)
	require.Equal(t, "5000000uaeth", got.SpendLimit.String())
	require.Equal(t, "500000uaeth", got.PerPaymentLimit.String())
	require.Equal(t, "2000000uaeth", got.DailyLimit.String())
	require.Equal(t, []string{grantee}, got.AllowList)
	require.Empty(t, got.SpentToday, "a new grant does not carry spent-today")
	require.Zero(t, got.Day)

	_, err = GrantCappedMsg(granter, grantee, "1aeth", "2aeth", "", "", exp)
	require.Error(t, err)
	_, err = GrantCappedMsg(granter, grantee, "1aeth", "", "", "", 0)
	require.Error(t, err)
}

func bytes32(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}
