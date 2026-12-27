package x402gateway

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/paywall"
)

// GW-3: httputil.ReverseProxy drops the headers a client's Connection
// header lists after the gateway has set its own, so a buyer who names
// the seller's credential header, or X-Aether-Payer, removes what the
// gateway just put there.
func TestAudit3_BuyerStripsGatewayHeadersWithConnection(t *testing.T) {
	h := newHarness(t)
	up := newAudit3Upstream(t)
	h.audit3Endpoint("echo", up.srv.URL+"/v1/echo")
	resp := h.do(http.MethodPost, "/api/v1/endpoints", h.apiKey, EndpointInput{
		Slug: "bearer", Title: "bearer", UpstreamURL: up.srv.URL + "/v1/echo", PayToAETH: h.payTo, PriceUAETH: 10,
		Methods: []string{"GET"}, AuthHeader: "Authorization", AuthValue: "Bearer seller-key", RateLimit: 600,
	})
	resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	cases := map[string][]string{
		"the seller's credential":   {"Connection: X-Upstream-Auth"},
		"the payer":                 {"Connection: X-Aether-Payer"},
		"the payment":               {"Connection: X-Aether-Payment-Tx"},
		"all three in a list":       {"Connection: X-Upstream-Auth, X-Aether-Payer,X-Aether-Payment-Tx"},
		"lower case":                {"connection: x-upstream-auth, x-aether-payer, x-aether-payment-tx"},
		"upper case":                {"CONNECTION: X-UPSTREAM-AUTH, X-AETHER-PAYER"},
		"padded":                    {"Connection:   X-Upstream-Auth  ,\t X-Aether-Payer "},
		"after close":               {"Connection: close, X-Upstream-Auth, X-Aether-Payer"},
		"after keep-alive":          {"Connection: keep-alive, X-Upstream-Auth", "Keep-Alive: timeout=5"},
		"two Connection headers":    {"Connection: keep-alive", "Connection: X-Upstream-Auth", "Connection: X-Aether-Payer"},
		"beside Upgrade":            {"Connection: Upgrade, X-Upstream-Auth, X-Aether-Payer", "Upgrade: websocket"},
		"Proxy-Connection":          {"Proxy-Connection: X-Upstream-Auth, X-Aether-Payer"},
		"Keep-Alive naming headers": {"Keep-Alive: X-Upstream-Auth, X-Aether-Payer", "Connection: Keep-Alive"},
		"TE and Trailer":            {"TE: trailers", "Connection: TE, X-Upstream-Auth", "Trailer: X-Aether-Payer"},
		"a claimed payer as well":   {"X-Aether-Payer: liar", "X-Aether-Payment-Tx: liar", "Connection: X-Aether-Payer, X-Aether-Payment-Tx"},
	}
	for name, lines := range cases {
		t.Run(name, func(t *testing.T) {
			resp := audit3Raw(t, h.srv, "/g/echo/x", append([]string{audit3Paid(t, h)}, lines...)...)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			hits := up.take()
			require.Len(t, hits, 1)
			got := hits[0].header
			require.Equal(t, "secret-token", got.Get("X-Upstream-Auth"), "the buyer removed the seller's upstream credential")
			require.Equal(t, h.payTo, got.Get(headerPayer), "the buyer removed or replaced X-Aether-Payer")
			require.True(t, strings.HasPrefix(got.Get(headerPaymentTx), "sandbox-audit3-path-"), "the buyer removed or replaced X-Aether-Payment-Tx: %q", got.Get(headerPaymentTx))
			// The response direction is the gateway's own: the settlement
			// header is there whatever the request's Connection said.
			require.NotEmpty(t, resp.Header.Get(paywall.HeaderPaymentResponseV2))
		})
	}

	t.Run("Authorization as the credential header", func(t *testing.T) {
		resp := audit3Raw(t, h.srv, "/g/bearer/x", audit3Paid(t, h), "Authorization: Bearer buyers-own", "Connection: Authorization")
		require.Equal(t, http.StatusOK, resp.StatusCode)
		hits := up.take()
		require.Len(t, hits, 1)
		require.Equal(t, "Bearer seller-key", hits[0].header.Get("Authorization"))
	})

	t.Run("the response's settlement header", func(t *testing.T) {
		resp := audit3Raw(t, h.srv, "/g/echo/x", audit3Paid(t, h), "Connection: Payment-Response, Content-Security-Policy, X-Content-Type-Options")
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.NotEmpty(t, resp.Header.Get(paywall.HeaderPaymentResponseV2))
		require.Equal(t, "sandbox", resp.Header.Get("Content-Security-Policy"))
		require.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
		require.Len(t, up.take(), 1)
	})

	// Hop-by-hop still means hop-by-hop: what the buyer lists is the
	// buyer's to drop, and neither it nor the list goes upstream.
	t.Run("the buyer's own listed header stays behind", func(t *testing.T) {
		resp := audit3Raw(t, h.srv, "/g/echo/x", audit3Paid(t, h), "X-Buyer-Hop: 1", "X-Buyer-Kept: 2", "Connection: X-Buyer-Hop", "Upgrade: websocket")
		require.Equal(t, http.StatusOK, resp.StatusCode)
		hits := up.take()
		require.Len(t, hits, 1)
		got := hits[0].header
		require.Empty(t, got.Get("X-Buyer-Hop"))
		require.Equal(t, "2", got.Get("X-Buyer-Kept"))
		require.Empty(t, got.Get("Connection"))
		require.Empty(t, got.Get("Upgrade"))
		require.Empty(t, got.Get("Keep-Alive"))
		require.Equal(t, "secret-token", got.Get("X-Upstream-Auth"))
	})

	// A payment header the buyer lists is the buyer's loss, not a free call.
	t.Run("a listed payment header is no payment", func(t *testing.T) {
		resp := audit3Raw(t, h.srv, "/g/echo/x", audit3Paid(t, h), "Connection: Payment-Signature")
		require.Equal(t, http.StatusPaymentRequired, resp.StatusCode)
		require.Empty(t, up.take())
	})
}
