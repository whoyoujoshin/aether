package paywall

import (
	"encoding/hex"
	"net/http"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/x402"
)

// A Base payment is settled only after the upstream answers, so an answer
// that breaks the paywall's promise is answered 502 promise_broken and the
// authorization is never settled, as on every other scheme. The same
// authorization then buys the answer once the upstream keeps the promise.
func TestPromise_ABrokenAnswerIsNotSettledOnBase(t *testing.T) {
	var fac *fakeEVMFacilitator
	rig := newNarrowRig(t, func(c *Config) {
		c.Promise = quotePromise()
		fac = &fakeEVMFacilitator{used: map[string]bool{}}
		c.EVM = &EVMConfig{Network: x402.NetworkBaseSepolia, PayTo: evmPayee, Price: math.NewInt(1000), Facilitator: fac}
	})
	fac.now = func() time.Time { return rig.now }
	b, _ := hex.DecodeString(strings.Repeat("11", 32))
	h := &evmHarness{fac: fac, srv: rig.srv, now: rig.now, key: secp256k1.PrivKeyFromBytes(b), pw: rig.pw}
	header := h.sign(t, h.evmOffer(t))

	rig.answer = rig.aged(2 * time.Minute)
	resp, body := h.pay(t, header)
	require.Equal(t, http.StatusBadGateway, resp.StatusCode, body)
	_, ok := IsPromiseBroken(resp.StatusCode, []byte(body))
	require.True(t, ok, body)
	require.NotContains(t, body, "1.25", "the broken answer itself isn't sent")
	require.Equal(t, 0, fac.settled, "a broken answer is never settled on Base")
	require.Empty(t, resp.Header.Get(HeaderPaymentResponseV2))

	rig.answer = rig.fresh()
	resp, body = h.pay(t, header)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, rig.answer, body)
	require.Equal(t, 1, fac.settled)
}
