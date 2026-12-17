package agentauth_test

import (
	"testing"
	"time"

	"cosmossdk.io/log"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/x/agentauth"
)

func init() { app.SetAddressPrefixes() }

func coins(denom string, amount int64) sdk.Coins {
	return sdk.NewCoins(sdk.NewInt64Coin(denom, amount))
}

func uaeth(n int64) sdk.Coins { return coins("uaeth", n) }

func addr(b byte) string { return sdk.AccAddress(bytesOf(b)).String() }

func bytesOf(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}

func ctxAt(t time.Time) sdk.Context {
	return sdk.NewContext(nil, cmtproto.Header{Time: t}, false, log.NewNopLogger())
}

func send(from, to string, amount sdk.Coins) *banktypes.MsgSend {
	return banktypes.NewMsgSend(sdk.MustAccAddressFromBech32(from), sdk.MustAccAddressFromBech32(to), amount)
}

func auth(total, per, daily sdk.Coins, allow ...string) *agentauth.CappedSendAuthorization {
	return &agentauth.CappedSendAuthorization{
		SpendLimit: total, PerPaymentLimit: per, DailyLimit: daily, AllowList: allow,
	}
}

func TestValidateBasic(t *testing.T) {
	ok := addr(1)
	cases := []struct {
		name string
		auth agentauth.CappedSendAuthorization
		err  error
	}{
		{"total only", *auth(uaeth(5), nil, nil), nil},
		{"per payment only", *auth(nil, uaeth(1), nil), nil},
		{"daily only", *auth(nil, nil, uaeth(2)), nil},
		{"per within daily within total", *auth(uaeth(5), uaeth(1), uaeth(2)), nil},
		{"equal caps", *auth(uaeth(2), uaeth(2), uaeth(2)), nil},
		{"no limit at all", agentauth.CappedSendAuthorization{}, sdkerrors.ErrInvalidRequest},
		{"per above daily", *auth(uaeth(5), uaeth(3), uaeth(2)), sdkerrors.ErrInvalidRequest},
		{"daily above total", *auth(uaeth(2), uaeth(1), uaeth(3)), sdkerrors.ErrInvalidRequest},
		{"per above total", *auth(uaeth(1), uaeth(2), nil), sdkerrors.ErrInvalidRequest},
		{"denom only in one limit is fine", *auth(uaeth(5), coins("uusd", 1), nil), nil},
		{"duplicate allow list", *auth(uaeth(1), nil, nil, ok, ok), sdkerrors.ErrInvalidRequest},
		{"bad allow list address", *auth(uaeth(1), nil, nil, "not-an-address"), sdkerrors.ErrInvalidAddress},
		{"duplicate denom", agentauth.CappedSendAuthorization{SpendLimit: sdk.Coins{
			sdk.NewInt64Coin("uaeth", 1), sdk.NewInt64Coin("uaeth", 2),
		}}, sdkerrors.ErrInvalidCoins},
	}
	for _, c := range cases {
		err := c.auth.ValidateBasic()
		if c.err == nil {
			require.NoError(t, err, c.name)
		} else {
			require.ErrorIs(t, err, c.err, c.name)
		}
	}
}

func TestNewSendGrant_EmptyCapsArePlain(t *testing.T) {
	plain, err := agentauth.NewSendGrant(uaeth(5), nil, nil, []string{addr(2)})
	require.NoError(t, err)
	_, ok := plain.(*banktypes.SendAuthorization)
	require.True(t, ok, "both new caps empty must stay a SendAuthorization, got %T", plain)

	capped, err := agentauth.NewSendGrant(uaeth(5), uaeth(1), nil, nil)
	require.NoError(t, err)
	_, ok = capped.(*agentauth.CappedSendAuthorization)
	require.True(t, ok)

	_, err = agentauth.NewSendGrant(nil, nil, nil, nil)
	require.Error(t, err)
}

func TestAccept(t *testing.T) {
	from, to, other := addr(1), addr(2), addr(3)
	noon := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	eve := time.Date(2026, 12, 16, 23, 59, 59, 0, time.UTC)
	midnight := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	require.NotEqual(t, agentauth.UTCDay(eve), agentauth.UTCDay(midnight))

	base := auth(uaeth(5_000_000), uaeth(1_000_000), uaeth(2_000_000), to)
	day := agentauth.UTCDay(noon)

	cases := []struct {
		name      string
		auth      *agentauth.CappedSendAuthorization
		msg       sdk.Msg
		at        time.Time
		wantErr   error
		deleted   bool
		spent     int64
		remaining int64 // total left; -1 when there is no total cap
	}{
		{"under every cap", base, send(from, to, uaeth(400_000)), noon, nil, false, 400_000, 4_600_000},
		{"exactly the per-payment cap", base, send(from, to, uaeth(1_000_000)), noon, nil, false, 1_000_000, 4_000_000},
		{"over the per-payment cap", base, send(from, to, uaeth(1_000_001)), noon, agentauth.ErrPerPaymentExceeded, false, 0, 0},
		{"exactly the daily cap", auth(uaeth(5_000_000), uaeth(2_000_000), uaeth(2_000_000), to), send(from, to, uaeth(2_000_000)), noon, nil, false, 2_000_000, 3_000_000},
		{"over the daily cap", withSpent(base, day, 1_500_000), send(from, to, uaeth(600_000)), noon, agentauth.ErrDailyLimitExceeded, false, 0, 0},
		{"exactly the total, grant deleted", auth(uaeth(1_000_000), uaeth(1_000_000), uaeth(2_000_000), to), send(from, to, uaeth(1_000_000)), noon, nil, true, 0, 0},
		{"over the total", auth(uaeth(500_000), uaeth(1_000_000), uaeth(2_000_000)), send(from, to, uaeth(500_001)), noon, sdkerrors.ErrInsufficientFunds, false, 0, 0},
		{"stale day does not count", withSpent(base, day-1, 2_000_000), send(from, to, uaeth(1_000_000)), noon, nil, false, 1_000_000, 4_000_000},
		{"pre-filled spent today counts", withSpent(base, day, 1_500_000), send(from, to, uaeth(400_000)), noon, nil, false, 1_900_000, 4_600_000},
		{"23:59:59 still that day", withSpent(base, day, 1_500_000), send(from, to, uaeth(600_000)), eve, agentauth.ErrDailyLimitExceeded, false, 0, 0},
		{"00:00:00 is a new day", withSpent(base, agentauth.UTCDay(eve), 2_000_000), send(from, to, uaeth(1_000_000)), midnight, nil, false, 1_000_000, 4_000_000},
		{"allow list miss", base, send(from, other, uaeth(1)), noon, sdkerrors.ErrUnauthorized, false, 0, 0},
		{"no per-payment cap", auth(uaeth(5_000_000), nil, uaeth(3_000_000)), send(from, to, uaeth(2_500_000)), noon, nil, false, 2_500_000, 2_500_000},
		{"no daily cap", auth(uaeth(5_000_000), uaeth(1_000_000), nil), send(from, to, uaeth(1_000_000)), noon, nil, false, 0, 4_000_000},
		{"no total cap", auth(nil, uaeth(1_000_000), uaeth(2_000_000)), send(from, to, uaeth(1_000_000)), noon, nil, false, 1_000_000, -1},
		{"wrong message type", base, &banktypes.MsgMultiSend{}, noon, sdkerrors.ErrInvalidType, false, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp, err := c.auth.Accept(ctxAt(c.at), c.msg)
			if c.wantErr != nil {
				require.ErrorIs(t, err, c.wantErr)
				require.False(t, resp.Accept)
				return
			}
			require.NoError(t, err)
			require.True(t, resp.Accept)
			require.Equal(t, c.deleted, resp.Delete)
			if c.deleted {
				require.Nil(t, resp.Updated)
				return
			}
			got := resp.Updated.(*agentauth.CappedSendAuthorization)
			if c.remaining < 0 {
				require.Empty(t, got.SpendLimit)
			} else {
				require.Equal(t, uaeth(c.remaining).String(), got.SpendLimit.String())
			}
			if len(c.auth.DailyLimit) == 0 {
				require.Empty(t, got.SpentToday)
				require.Zero(t, got.Day)
			} else {
				require.Equal(t, uaeth(c.spent).String(), got.SpentToday.String())
				require.Equal(t, agentauth.UTCDay(c.at), got.Day)
			}
		})
	}
}

func TestAccept_MultiDenom(t *testing.T) {
	from, to := addr(1), addr(2)
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	a := &agentauth.CappedSendAuthorization{
		SpendLimit:      sdk.NewCoins(sdk.NewInt64Coin("uaeth", 5), sdk.NewInt64Coin("uusd", 9)),
		PerPaymentLimit: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 3), sdk.NewInt64Coin("uusd", 4)),
		DailyLimit:      sdk.NewCoins(sdk.NewInt64Coin("uaeth", 4), sdk.NewInt64Coin("uusd", 7)),
	}
	both := sdk.NewCoins(sdk.NewInt64Coin("uaeth", 2), sdk.NewInt64Coin("uusd", 3))
	resp, err := a.Accept(ctxAt(at), send(from, to, both))
	require.NoError(t, err)
	got := resp.Updated.(*agentauth.CappedSendAuthorization)
	require.Equal(t, "2uaeth,3uusd", got.SpentToday.String())
	require.Equal(t, "3uaeth,6uusd", got.SpendLimit.String())

	_, err = a.Accept(ctxAt(at), send(from, to, coins("stake", 1)))
	require.ErrorIs(t, err, agentauth.ErrDenomNotAllowed)
	require.ErrorContains(t, err, "denom stake is not covered by this allowance")
}

func TestAccept_EventsAndGas(t *testing.T) {
	from, to := addr(1), addr(2)
	at := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	a := auth(uaeth(10), uaeth(4), uaeth(6), to, addr(9))
	ctx := ctxAt(at)
	before := ctx.GasMeter().GasConsumed()
	resp, err := a.Accept(ctx, send(from, to, uaeth(3)))
	require.NoError(t, err)
	// The match is the first allow-list entry, so one charge of 10.
	require.Equal(t, before+10, ctx.GasMeter().GasConsumed())
	var found bool
	for _, e := range ctx.EventManager().Events() {
		if e.Type != "capped_send_accepted" {
			continue
		}
		found = true
		attr := map[string]string{}
		for _, a := range e.Attributes {
			attr[string(a.Key)] = string(a.Value)
		}
		require.Equal(t, from, attr["granter"])
		require.Equal(t, to, attr["recipient"])
		require.Equal(t, "3uaeth", attr["amount"])
		require.Equal(t, "3uaeth", attr["spent_today"])
		require.Equal(t, "3uaeth", attr["remaining_today"])
		require.Equal(t, "7uaeth", attr["remaining_total"])
	}
	require.True(t, found)
	require.Equal(t, "3uaeth", resp.Updated.(*agentauth.CappedSendAuthorization).SpentToday.String())

	// A miss charges every entry.
	ctx = ctxAt(at)
	_, err = a.Accept(ctx, send(from, addr(4), uaeth(1)))
	require.ErrorIs(t, err, sdkerrors.ErrUnauthorized)
	require.ErrorContains(t, err, "cannot send to")
	require.Equal(t, uint64(20), ctx.GasMeter().GasConsumed())
}

func TestAuthorizationURL(t *testing.T) {
	require.Equal(t, agentauth.AuthorizationURL, sdk.MsgTypeURL(&agentauth.CappedSendAuthorization{}))
	require.Equal(t, "/cosmos.bank.v1beta1.MsgSend", (&agentauth.CappedSendAuthorization{}).MsgTypeURL())
	var _ authz.Authorization = &agentauth.CappedSendAuthorization{}
}

func withSpent(a *agentauth.CappedSendAuthorization, day uint64, spent int64) *agentauth.CappedSendAuthorization {
	cp := *a
	cp.Day = day
	cp.SpentToday = uaeth(spent)
	return &cp
}
