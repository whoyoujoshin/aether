package main

import (
	"fmt"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/x402"
)

// POST /verify with requirements (and the client's echo) carrying
// extra.aether.bond, as a paywall with --bond-info states it: the
// requirements are accepted and the check moves on to the payment itself
// (here an empty one, so invalid_payload). The same request with
// extra.splits, which this facilitator must refuse, stops at
// invalid_payment_requirements. The full path with a signed payment is
// x402's TestVerifyAndSettleAcceptExtraAetherBond.
func TestVerifyTakesRequirementsCarryingExtraAetherBond(t *testing.T) {
	app.SetAddressPrefixes()
	h := newHandler(x402.NewFacilitator("aether-testnet-1", downChain{}))
	payTo := sdk.AccAddress("x402_test_payee_addr").String()
	body := func(extra string) string {
		req := fmt.Sprintf(`{"scheme":"exact","network":"cosmos:aether-testnet-1","amount":"500","asset":"uaeth","payTo":%q,"maxTimeoutSeconds":60,"extra":%s}`, payTo, extra)
		return `{"x402Version":2,"paymentPayload":{"x402Version":2,"accepted":` + req + `,"payload":{}},"paymentRequirements":` + req + `}`
	}
	const bond = `"aether":{"bond":{"status":"bonded","held":"25000000","denom":"uaeth","covered":"25000000","arbiters":["aether1arb"],"lockedThrough":1800000000,"takes":1,"taken":"2000000","asOf":1798459200}}`

	code, out := do(t, h, "POST", "/verify", body(`{"symbol":"AETH","decimals":6,`+bond+`}`))
	require.Equal(t, 200, code)
	require.Equal(t, x402.ReasonPayload, out["invalidReason"], "past the requirements, on to the payment")

	code, out = do(t, h, "POST", "/verify", body(`{"symbol":"AETH","decimals":6}`))
	require.Equal(t, 200, code)
	require.Equal(t, x402.ReasonPayload, out["invalidReason"], "the same answer as without it")

	code, out = do(t, h, "POST", "/verify", body(`{`+bond+`,"splits":[{"payTo":"aether1x","amount":"1"}]}`))
	require.Equal(t, 200, code)
	require.Equal(t, x402.ReasonRequirements, out["invalidReason"], "splits is still refused")
}
