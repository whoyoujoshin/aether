package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"cosmossdk.io/log"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/server/api"
	"github.com/cosmos/cosmos-sdk/server/config"
	"github.com/stretchr/testify/require"
)

// An enabled REST API must route the standard queries. Before
// RegisterAPIRoutes was filled in, every path answered 501 (the gRPC
// gateway's answer for a route nobody registered), which is how the public
// node's API looked on 2026-12-15.
func TestRegisterAPIRoutes_RoutesStandardQueries(t *testing.T) {
	app := newTestApp(t, dbm.NewMemDB())
	srv := api.New(client.Context{}, log.NewNopLogger(), nil)
	app.RegisterAPIRoutes(srv, config.APIConfig{})

	status := func(path string) int {
		rec := httptest.NewRecorder()
		srv.GRPCGatewayRouter.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code
	}
	unrouted := status("/no/such/route")
	require.Equal(t, http.StatusNotImplemented, unrouted, "an unregistered path")
	for _, p := range []string{
		"/cosmos/bank/v1beta1/balances/aether1p394pgt25pugrt8sr5lhn47x4nkpn8hde7kg62az2p3epv56nsys07ah8x",
		"/cosmos/auth/v1beta1/params",
		"/cosmos/base/tendermint/v1beta1/node_info",
		"/cosmos/base/node/v1beta1/config",
		"/cosmos/tx/v1beta1/txs/EE6BE69E098125ACE04A3039A6D8993A04F1985718EBEEF2714944B5407CF779",
	} {
		require.NotEqual(t, unrouted, status(p), "%s isn't routed", p)
	}
}
