package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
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

// grpc-gateway v1.16.0 lets a form-encoded POST reach a GET route, with
// X-HTTP-Method-Override or by its path fallback (GHSA-6gx8-r37x-4vw8).
// Through the API's router (as the SDK's Start mounts the gateway) such a
// request is refused, while GET and JSON POSTs route as before.
func TestRegisterAPIRoutes_RefusesFormPostsToTheGateway(t *testing.T) {
	app := newTestApp(t, dbm.NewMemDB())
	srv := api.New(client.Context{}, log.NewNopLogger(), nil)
	app.RegisterAPIRoutes(srv, config.APIConfig{})
	srv.Router.PathPrefix("/").Handler(srv.GRPCGatewayRouter)

	const path = "/cosmos/auth/v1beta1/params"
	do := func(h http.Handler, method, contentType, override string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(""))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if override != "" {
			req.Header.Set("X-HTTP-Method-Override", override)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	// The gateway alone routes both kinds of form POST to the GET route:
	// it answers as the GET does, not 501/405.
	get := do(srv.GRPCGatewayRouter, http.MethodGet, "", "")
	require.NotEqual(t, http.StatusNotImplemented, get)
	require.Equal(t, get, do(srv.GRPCGatewayRouter, http.MethodPost, "application/x-www-form-urlencoded", "GET"))
	require.Equal(t, get, do(srv.GRPCGatewayRouter, http.MethodPost, "application/x-www-form-urlencoded", ""))

	// Through the API's router both are refused, GET is unchanged, and a
	// JSON POST still reaches the gateway (no POST route here: 405/501, not 415).
	require.Equal(t, get, do(srv.Router, http.MethodGet, "", ""))
	require.Equal(t, http.StatusUnsupportedMediaType, do(srv.Router, http.MethodPost, "application/x-www-form-urlencoded", "GET"))
	require.Equal(t, http.StatusUnsupportedMediaType, do(srv.Router, http.MethodPost, "application/x-www-form-urlencoded; charset=utf-8", ""))
	require.NotEqual(t, http.StatusUnsupportedMediaType, do(srv.Router, http.MethodPost, "application/json", ""))
}
