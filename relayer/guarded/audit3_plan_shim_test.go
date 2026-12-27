package guarded_test

import (
	"github.com/whoyoujoshin/aether/relayer/guarded"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/relayer"
)

// planForTest plans one cycle the way the standalone relayers do. (On
// 653d652 this file's one line is relayer.Plan, which is how the tests
// in this package are shown to fail there.)
func planForTest(src, dst *relayer.Chain, clientID, signer string, maxMsgs int, refreshAfter time.Duration) (*relayer.PlanResult, error) {
	b, err := guarded.PlanBatch(src, dst, clientID, signer, guarded.PlanOptions{MaxMsgs: maxMsgs, RefreshAfter: refreshAfter})
	if err != nil {
		return nil, err
	}
	return &b.PlanResult, nil
}

// sendForTest signs and sends msgs the way the standalone relayers do.
// (On 653d652: c.SignAndBroadcast.)
func sendForTest(c *relayer.Chain, msgs ...sdk.Msg) error {
	_, err := guarded.Send(c, 0, msgs...)
	return err
}
