package paywall

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAudit3_DropConnectionHeaders(t *testing.T) {
	h := http.Header{}
	h.Add("Connection", "keep-alive,  x-aether-payer ,,")
	h.Add("Connection", "X-One, connection, Proxy-Connection")
	h.Add("Proxy-Connection", "X-Two, Upgrade")
	h.Set("Keep-Alive", "timeout=5")
	h.Set("X-Aether-Payer", "liar")
	h.Set("X-One", "1")
	h.Set("X-Two", "2")
	h.Set("X-Kept", "3")
	h.Set("Upgrade", "websocket") // listed only in Proxy-Connection: not an upgrade request
	DropConnectionHeaders(h)
	require.Equal(t, http.Header{"X-Kept": {"3"}}, h)

	h = http.Header{"Connection": {"X-One, upgrade"}, "Upgrade": {"websocket"}, "X-One": {"1"}}
	DropConnectionHeaders(h)
	require.Equal(t, http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}}, h)

	h = http.Header{"Connection": {"Upgrade"}} // lists an upgrade it doesn't carry
	DropConnectionHeaders(h)
	require.Empty(t, h)

	DropConnectionHeaders(http.Header{}) // nothing to do
}
