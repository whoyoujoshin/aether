package wallet

import (
	"encoding/json"
	"testing"
	"time"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x/agentauth"
)

func TestCappedSendGrantMsg_RoundTrip(t *testing.T) {
	granter, grantee := sdk.AccAddress(bytes32(1)).String(), sdk.AccAddress(bytes32(2)).String()
	shop := sdk.AccAddress(bytes32(3)).String()
	exp := time.Date(2030, 6, 1, 0, 0, 0, 0, time.UTC)

	plain, err := CappedSendGrantMsg(granter, grantee, uaeth(5_000_000), nil, nil, []string{shop}, exp)
	require.NoError(t, err)
	auth, err := plain.GetAuthorization()
	require.NoError(t, err)
	_, ok := auth.(*banktypes.SendAuthorization)
	require.True(t, ok, "empty caps must be a plain SendAuthorization, got %T", auth)

	msg, err := CappedSendGrantMsg(granter, grantee, uaeth(5_000_000), uaeth(500_000), uaeth(2_000_000), []string{shop}, exp)
	require.NoError(t, err)
	any := msg.Grant.Authorization
	require.Equal(t, agentauth.AuthorizationURL, any.TypeUrl)

	got, err := decodeSendGrant(any, &exp)
	require.NoError(t, err)
	require.True(t, got.Capped)
	require.Equal(t, "5000000uaeth", got.SpendLimit.String())
	require.Equal(t, "500000uaeth", got.PerPayment.String())
	require.Equal(t, "2000000uaeth", got.Daily.String())
	require.Equal(t, []string{shop}, got.AllowList)
	require.Empty(t, got.SpentToday, "granting does not carry spent today")

	stale := time.Date(2026, 12, 16, 23, 0, 0, 0, time.UTC)
	got.Day = uint64(stale.Unix() / 86400)
	got.SpentToday = uaeth(2_000_000)
	next := time.Date(2026, 12, 17, 0, 30, 0, 0, time.UTC)
	got.ApplyBlockTime(next)
	require.Empty(t, got.SpentToday)
	require.Equal(t, "2000000uaeth", got.RemainingToday.String())
	require.Equal(t, time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC), got.ResetsAt.UTC())

	got.Day = uint64(next.Unix() / 86400)
	got.SpentToday = uaeth(500_000)
	got.ApplyBlockTime(next)
	require.Equal(t, "1500000uaeth", got.RemainingToday.String())
	require.Equal(t, "1500000", got.DailyLeft("uaeth", next).String())

	_, err = CappedSendGrantMsg(granter, grantee, uaeth(1_000_000), uaeth(2_000_000), nil, nil, exp)
	require.Error(t, err)
	_, err = SendGrantMsg(granter, grantee, sdk.NewCoins(), nil, exp)
	require.ErrorContains(t, err, "positive spend limit")
}

func TestGrantJSONCarriesCaps(t *testing.T) {
	exp := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	g := Grant{
		Granter: "a", Grantee: "b", Kind: "send", Capped: true,
		SpendLimit: uaeth(5), PerPayment: uaeth(1), Daily: uaeth(2),
		SpentToday: uaeth(1), Day: 20000, RemainingToday: uaeth(1), ResetsAt: &exp,
	}
	bz, err := json.Marshal(g)
	require.NoError(t, err)
	var back Grant
	require.NoError(t, json.Unmarshal(bz, &back))
	require.True(t, back.Capped)
	require.Equal(t, "1uaeth", back.PerPayment.String())
	require.Equal(t, "2uaeth", back.Daily.String())
	require.Equal(t, "1uaeth", back.RemainingToday.String())
	require.True(t, exp.Equal(back.ResetsAt.UTC()))

	block := exp.Add(-time.Hour)
	packed, err := codectypes.NewAnyWithValue(&agentauth.CappedSendAuthorization{
		SpendLimit: uaeth(5), PerPaymentLimit: uaeth(1), DailyLimit: uaeth(2),
		SpentToday: uaeth(1), Day: uint64(block.Unix() / 86400),
	})
	require.NoError(t, err)
	listed, err := grantsFrom([]*authz.GrantAuthorization{{
		Granter: g.Granter, Grantee: g.Grantee, Authorization: packed, Expiration: &exp,
	}}, block)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, "send", listed[0].Kind)
	require.True(t, listed[0].Capped)
	require.Equal(t, "1uaeth", listed[0].SpentToday.String())
	require.Equal(t, "1uaeth", listed[0].RemainingToday.String())
}

func uaeth(n int64) sdk.Coins { return sdk.NewCoins(sdk.NewInt64Coin("uaeth", n)) }

func bytes32(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}
