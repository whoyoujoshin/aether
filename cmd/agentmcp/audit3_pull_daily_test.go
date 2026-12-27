package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
)

// audit3 WAL-6: an aether-pull allowance is an on-chain grant its seller
// can draw in full. It has to count against the rolling 24 h limit when
// it is granted, or N pull services take N times the per-transaction
// limit in a day.

// audit3PullSeller is pull-only seller number n, with its own payee and
// collector, at 0.02 AETH a request.
func audit3PullSeller(t *testing.T, f *fakeChain, n int) (srv *httptest.Server, pw *paywall.Paywall) {
	t.Helper()
	ledger, err := paywall.NewFileLedger("")
	require.NoError(t, err)
	g := &chainGrants{f: f, denom: "uaeth", collected: map[string]int64{}, grantAt: map[string]int64{}}
	pw, err = paywall.New(paywall.Config{
		PayTo:   sdk.AccAddress(fmt.Sprintf("audit3_pull_payee_%02d", n)).String(),
		Price:   math.NewInt(20_000),
		Network: chainID, Lookup: f.lookup,
		Pull: &paywall.PullConfig{Ledger: ledger, Collector: g, Grantee: sdk.AccAddress(fmt.Sprintf("audit3_pull_grantee%02d", n)).String(), Grants: g.get},
	})
	require.NoError(t, err)
	srv = httptest.NewServer(pw.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "answer")
	})))
	t.Cleanup(srv.Close)
	return srv, pw
}

func audit3Pull(t *testing.T, url, key, allowance string) (fetchPaidOutput, error) {
	t.Helper()
	_, out, err := toolFetchPaid(context.Background(), nil, fetchPaidInput{URL: url, MaxAmount: "0.05 AETH", IdempotencyKey: key,
		PullAllowance: allowance, TimeoutSeconds: 5})
	return out, err
}

// audit3Granted is what the allowances broadcast so far add up to.
func audit3Granted(t *testing.T, f *fakeChain) (total int64, grants int) {
	t.Helper()
	seen := map[string]bool{}
	for _, bz := range f.broadcasts {
		if seen[string(bz)] {
			continue
		}
		seen[string(bz)] = true
		total += grantLimit(t, bz)
		grants++
	}
	return total, grants
}

// Eight services, each asking for the largest allowance the
// per-transaction limit allows (1 AETH), against a 5 AETH daily limit.
func TestAudit3_Pull_AllowancesCountAgainstTheDailyLimit(t *testing.T) {
	f := setupAgent(t)
	f.autoInclude = true
	require.Equal(t, int64(1_000_000), perTxLimit)
	require.Equal(t, int64(5_000_000), dailyLimit)

	var refused error
	for n := 0; n < 8; n++ {
		srv, _ := audit3PullSeller(t, f, n)
		out, err := audit3Pull(t, srv.URL+"/q", fmt.Sprintf("k%d", n), "1 AETH")
		if err != nil {
			refused = err
			t.Logf("service %d: %v", n, err)
			continue
		}
		require.Equal(t, "paid", out.Status, out.Message)
	}
	granted, grants := audit3Granted(t, f)
	if granted > dailyLimit {
		t.Fatalf("%d allowances adding up to %s were granted in a day against a daily limit of %s; get_spending_status reports %s committed",
			grants, formatAeth(math.NewInt(granted)), formatAeth(math.NewInt(dailyLimit)), formatAeth(math.NewInt(spent(t))))
	}
	require.Equal(t, 5, grants, "five 1 AETH allowances fit a 5 AETH limit")
	requireCode(t, refused, codeDailyLimit)
	require.Equal(t, dailyLimit, spent(t), "what was granted is what is reported as committed")

	// With the limit used up by allowances, a plain payment waits too.
	_, err := send(t, "after", "0.1 AETH", "")
	requireCode(t, err, codeDailyLimit)
}

// grantLimit is the uaeth spend limit of the allowance in a broadcast
// transaction.
func grantLimit(t *testing.T, bz []byte) int64 {
	t.Helper()
	mg := grantIn(t, bz)
	var a banktypes.SendAuthorization
	require.NoError(t, proto.Unmarshal(mg.Grant.Authorization.Value, &a))
	return sdk.Coins(a.SpendLimit).AmountOf("uaeth").Int64()
}
