package x402

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// A paywall may state its payee's bonds in an Aether offer as
// extra.aether.bond (paywall/bondinfo.go). The exact scheme reads no such
// key: requirements carrying it, a client echoing it in "accepted", or
// only one side carrying it (the bond changed between the 402 and the
// payment) all verify and settle as before. Unlike extra.splits, it asks
// nothing of the facilitator.
func TestVerifyAndSettleAcceptExtraAetherBond(t *testing.T) {
	s := newSigner(t)
	chain := &fakeChain{number: 7, sequence: 3, height: 100}
	f := NewFacilitator(testChain, chain)
	ctx := context.Background()
	tx := s.sign(t, []sdk.Msg{send(s.addr, payTo, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500)))}, 7, 3, 0)

	// As it arrives over HTTP: decoded JSON, not Go structs.
	withBond := func(bond string) PaymentRequirements {
		req := requirement()
		require.NoError(t, json.Unmarshal([]byte(`{"symbol":"AETH","decimals":6,"aether":{"bond":`+bond+`}}`), &req.Extra))
		return req
	}
	bonded := withBond(`{"status":"bonded","held":"25000000","denom":"uaeth","covered":"25000000","arbiters":["aether1arb"],"lockedThrough":1800000000,"takes":1,"taken":"2000000","asOf":1798459200}`)
	none := withBond(`{"status":"no bond","held":"0","denom":"uaeth","arbiters":[],"takes":0,"asOf":1798459500}`)
	plain := requirement()

	for name, c := range map[string]struct{ accepted, req PaymentRequirements }{
		"both carry it":                 {bonded, bonded},
		"only the client's echo":        {bonded, plain},
		"only the server's requirement": {plain, bonded},
		"the bond changed in between":   {bonded, none},
	} {
		got := f.Verify(ctx, payloadFor(c.accepted, tx), c.req)
		require.Equal(t, VerifyResponse{IsValid: true, Payer: s.addr}, got, name)
	}

	// And it settles: the settlement id rides in the same extra.
	f.PollInterval = time.Millisecond
	settled := f.Settle(ctx, payloadFor(bonded, tx), WithSettlementID(bonded, "settle-1"))
	require.True(t, settled.Success, settled.ErrorReason)
	require.Equal(t, s.addr, settled.Payer)
}
