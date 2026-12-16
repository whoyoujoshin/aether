package wallet

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/client/grpc/cmtservice"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/cosmos/gogoproto/proto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/x/agentauth"
)

var (
	// ErrAuthzNotActive means the node doesn't serve x/authz at all:
	// it's below app.AuthzFeegrantActivationHeight (or an older binary).
	ErrAuthzNotActive = errors.New("x/authz is not active on this node yet")
	// ErrGrantNotFound means the granter hasn't granted the grantee
	// permission to send (or revoked it, or it was used up).
	ErrGrantNotFound = errors.New("no send grant found")
)

// SendGrant is what a grantee may spend from a granter's account via
// x/authz MsgExec.
type SendGrant struct {
	// Unlimited is true for a GenericAuthorization on MsgSend: no cap
	// beyond the granter's balance. Otherwise SpendLimit is the cap
	// remaining; the chain lowers it with every spend.
	Unlimited  bool
	SpendLimit sdk.Coins
	// AllowList, if non-empty, is the only recipients allowed.
	AllowList  []string
	Expiration *time.Time
	// Capped is a CappedSendAuthorization: per-payment and daily caps
	// on top of the total. With Capped false the fields below are empty
	// and this is a plain SendAuthorization (or an unlimited generic one).
	Capped     bool
	PerPayment sdk.Coins
	Daily      sdk.Coins
	// SpentToday and Day are the chain's counter, rolled to the latest
	// block by ApplyBlockTime: a stored day other than that block's day
	// is reported as nothing spent. RemainingToday is Daily minus that.
	// ResetsAt is the next 00:00 UTC.
	SpentToday     sdk.Coins
	Day            uint64
	RemainingToday sdk.Coins
	ResetsAt       *time.Time
}

// GetSendGrant returns the grantee's current permission to send from
// the granter's account, as stored on chain. The chain treats a grant
// past its Expiration as absent even before pruning it, so callers
// should check Expiration themselves.
func (c *Client) GetSendGrant(granter, grantee string) (*SendGrant, error) {
	resp, err := authz.NewQueryClient(c.conn).Grants(context.Background(), &authz.QueryGrantsRequest{
		Granter:    granter,
		Grantee:    grantee,
		MsgTypeUrl: sdk.MsgTypeURL(&banktypes.MsgSend{}),
	})
	if status.Code(err) == codes.Unimplemented {
		return nil, ErrAuthzNotActive
	}
	if err != nil {
		if status.Code(err) == codes.NotFound || strings.Contains(err.Error(), authz.ErrNoAuthorizationFound.Error()) {
			return nil, fmt.Errorf("%w from %s to %s", ErrGrantNotFound, granter, grantee)
		}
		return nil, err
	}
	if len(resp.Grants) == 0 || resp.Grants[0].Authorization == nil {
		return nil, fmt.Errorf("%w from %s to %s", ErrGrantNotFound, granter, grantee)
	}
	grant, err := decodeSendGrant(resp.Grants[0].Authorization, resp.Grants[0].Expiration)
	if err != nil {
		return nil, err
	}
	grant.ApplyBlockTime(c.latestBlockTime())
	return grant, nil
}

// latestBlockTime is the node's latest block, which is the clock the
// daily cap uses. If that query fails, the wall clock is the fallback
// so a grant can still be shown; the chain remains what enforces it.
func (c *Client) latestBlockTime() time.Time {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	latest, err := cmtservice.NewServiceClient(c.conn).GetLatestBlock(ctx, &cmtservice.GetLatestBlockRequest{})
	if err != nil || latest.SdkBlock == nil {
		return time.Now().UTC()
	}
	return latest.SdkBlock.Header.Time
}

// decodeSendGrant reads a SendAuthorization, or a GenericAuthorization
// (for MsgSend: that's the only way one comes back from a MsgSend
// query), into a SendGrant.
func decodeSendGrant(auth *codectypes.Any, expiration *time.Time) (*SendGrant, error) {
	out := &SendGrant{Expiration: expiration}
	switch auth.TypeUrl {
	case "/" + proto.MessageName(&banktypes.SendAuthorization{}):
		var a banktypes.SendAuthorization
		if err := proto.Unmarshal(auth.Value, &a); err != nil {
			return nil, fmt.Errorf("failed to decode send authorization: %w", err)
		}
		out.SpendLimit, out.AllowList = a.SpendLimit, a.AllowList
	case agentauth.AuthorizationURL:
		var a agentauth.CappedSendAuthorization
		if err := proto.Unmarshal(auth.Value, &a); err != nil {
			return nil, fmt.Errorf("failed to decode capped send authorization: %w", err)
		}
		out.Capped = true
		out.SpendLimit, out.AllowList = a.SpendLimit, a.AllowList
		out.PerPayment, out.Daily = a.PerPaymentLimit, a.DailyLimit
		out.SpentToday, out.Day = a.SpentToday, a.Day
	case "/" + proto.MessageName(&authz.GenericAuthorization{}):
		out.Unlimited = true
	default:
		return nil, fmt.Errorf("unsupported authorization type %s", auth.TypeUrl)
	}
	return out, nil
}

// ApplyBlockTime rolls the daily counter to blockTime. A stored day
// other than blockTime's UTC day counts as nothing spent, which is what
// the chain will do on the next payment. RemainingToday and ResetsAt
// (the next 00:00 UTC) are filled in when a daily limit is set.
func (g *SendGrant) ApplyBlockTime(blockTime time.Time) {
	if g == nil || blockTime.IsZero() || len(g.Daily) == 0 {
		return
	}
	today := uint64(blockTime.Unix() / 86400)
	if g.Day != today {
		g.SpentToday = nil
		g.Day = today
	}
	g.RemainingToday = agentauth.RemainingCoins(g.Daily, g.SpentToday)
	resets := time.Unix(int64(today+1)*86400, 0).UTC()
	g.ResetsAt = &resets
}

// DailyLeft is how much of denom the daily cap still allows. When
// ApplyBlockTime has run, that result is used. Otherwise now decides
// whether the stored counter is today's.
func (g SendGrant) DailyLeft(denom string, now time.Time) sdkmath.Int {
	capAmount := g.Daily.AmountOf(denom)
	if g.ResetsAt != nil {
		if !hasCoin(g.RemainingToday, denom) {
			return sdkmath.ZeroInt()
		}
		return g.RemainingToday.AmountOf(denom)
	}
	spent := sdkmath.ZeroInt()
	if g.Day == uint64(now.Unix()/86400) {
		spent = g.SpentToday.AmountOf(denom)
	}
	if spent.GTE(capAmount) {
		return sdkmath.ZeroInt()
	}
	return capAmount.Sub(spent)
}

func hasCoin(coins sdk.Coins, denom string) bool {
	for _, c := range coins {
		if c.Denom == denom {
			return true
		}
	}
	return false
}
