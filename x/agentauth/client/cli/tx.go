package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/client/tx"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	"github.com/spf13/cobra"

	"github.com/whoyoujoshin/aether/x/agentauth"
)

const (
	flagTotal      = "total"
	flagPerPayment = "per-payment"
	flagDaily      = "daily"
	flagAllowList  = "allow-list"
	flagExpiration = "expiration"
)

// NewTxCmd is `aetherd tx agentauth`.
func NewTxCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:                        "agentauth",
		Short:                      "Grants an agent a send allowance with optional per-payment and daily caps",
		DisableFlagParsing:         true,
		SuggestionsMinimumDistance: 2,
		RunE:                       client.ValidateCmd,
	}
	cmd.AddCommand(NewGrantCappedCmd())
	return cmd
}

// NewGrantCappedCmd is `aetherd tx agentauth grant-capped`.
func NewGrantCappedCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "grant-capped [agent]",
		Short: "Let [agent] send from this account, with optional per-payment and daily caps",
		Long: `Grant [agent] permission to send from the --from account until --expiration.

--total, --per-payment and --daily are coins. At least one is required.
"5aeth" is 5000000uaeth. With --per-payment and --daily both omitted, the
grant is an ordinary send allowance, the same as "tx authz grant send".

A day is a UTC calendar day and resets at 00:00 UTC. Granting the same
agent again replaces the grant and starts today's spending at zero.
Fees paid through a fee grant are not part of these caps.

The chain accepts this only once capped send grants are active. Until
then it refuses the transaction.

Read one back with:
  aetherd query authz grants [granter] [agent] /cosmos.bank.v1beta1.MsgSend`,
		Example: `aetherd tx agentauth grant-capped aether1agent... --total 5aeth --per-payment 0.5aeth --daily 2aeth --expiration 1893456000 --from owner`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clientCtx, err := client.GetClientTxContext(cmd)
			if err != nil {
				return err
			}
			total, _ := cmd.Flags().GetString(flagTotal)
			per, _ := cmd.Flags().GetString(flagPerPayment)
			daily, _ := cmd.Flags().GetString(flagDaily)
			allow, _ := cmd.Flags().GetString(flagAllowList)
			exp, _ := cmd.Flags().GetInt64(flagExpiration)
			msg, err := GrantCappedMsg(clientCtx.GetFromAddress(), args[0], total, per, daily, allow, exp)
			if err != nil {
				return err
			}
			return tx.GenerateOrBroadcastTxCLI(clientCtx, cmd.Flags(), msg)
		},
	}
	cmd.Flags().String(flagTotal, "", "total the agent may send, e.g. 5aeth (optional if a per-payment or daily cap is set)")
	cmd.Flags().String(flagPerPayment, "", "most one payment may be, e.g. 0.5aeth (optional)")
	cmd.Flags().String(flagDaily, "", "most the agent may send in one UTC day, e.g. 2aeth (optional)")
	cmd.Flags().String(flagAllowList, "", "comma-separated addresses the agent may pay (optional; empty means anyone)")
	cmd.Flags().Int64(flagExpiration, 0, "unix time the grant ends (required)")
	flags.AddTxFlagsToCmd(cmd)
	return cmd
}

// GrantCappedMsg builds the grant transaction. Empty per-payment and
// daily produce a plain send authorization.
func GrantCappedMsg(granter sdk.AccAddress, grantee, total, per, daily, allow string, expiration int64) (*authz.MsgGrant, error) {
	if expiration <= 0 {
		return nil, fmt.Errorf("--%s is required, as a unix time in the future", flagExpiration)
	}
	granteeAddr, err := sdk.AccAddressFromBech32(grantee)
	if err != nil {
		return nil, fmt.Errorf("agent: %w", err)
	}
	totalCoins, err := ParseCoins(total)
	if err != nil {
		return nil, fmt.Errorf("--%s: %w", flagTotal, err)
	}
	perCoins, err := ParseCoins(per)
	if err != nil {
		return nil, fmt.Errorf("--%s: %w", flagPerPayment, err)
	}
	dailyCoins, err := ParseCoins(daily)
	if err != nil {
		return nil, fmt.Errorf("--%s: %w", flagDaily, err)
	}
	var allowList []string
	for _, a := range strings.Split(allow, ",") {
		if a = strings.TrimSpace(a); a != "" {
			allowList = append(allowList, a)
		}
	}
	auth, err := agentauth.NewSendGrant(totalCoins, perCoins, dailyCoins, allowList)
	if err != nil {
		return nil, err
	}
	exp := time.Unix(expiration, 0).UTC()
	return authz.NewMsgGrant(granter, granteeAddr, auth, &exp)
}

// ParseCoins reads coins, also accepting whole or decimal AETH
// ("1.5aeth"), which it turns into uaeth. An empty string is no coins.
func ParseCoins(s string) (sdk.Coins, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	var out sdk.Coins
	for _, part := range strings.Split(s, ",") {
		dec, err := sdk.ParseDecCoin(strings.TrimSpace(part))
		if err != nil {
			return nil, err
		}
		if strings.EqualFold(dec.Denom, "aeth") {
			dec = sdk.NewDecCoinFromDec("uaeth", dec.Amount.MulInt64(1_000_000))
		}
		if !dec.Amount.IsInteger() {
			return nil, fmt.Errorf("%s isn't a whole number of %s", part, dec.Denom)
		}
		out = out.Add(sdk.NewCoin(dec.Denom, dec.Amount.TruncateInt()))
	}
	if out.IsZero() {
		return nil, fmt.Errorf("amount %q is zero", s)
	}
	return out, nil
}
