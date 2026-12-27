package helicase

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"cosmossdk.io/log"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/relayer/guarded"
)

// REL-3, the backstop: whatever panics under a cycle, Run goes on to the
// next one and the node lives. (go w.Run(...) in cmd/aetherd has nothing
// above it to recover.)
func TestAudit3_REL3_Helicase_RunSurvivesAPanickingCycle(t *testing.T) {
	var cycles atomic.Int32
	w := &Worker{cfg: Config{Interval: 5 * time.Millisecond}, logger: log.NewNopLogger(),
		batch: [][]byte{[]byte("stale")}, batchTip: 100}
	w.plan = func() (*guarded.Batch, error) {
		cycles.Add(1)
		var m map[string]int
		m["a node's answer"] = 1 // panics
		return nil, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	require.Eventually(t, func() bool { return cycles.Load() >= 3 }, 5*time.Second, 5*time.Millisecond,
		"Run stopped cycling after a panic")
	cancel()
	<-done
	require.Nil(t, w.RelayTxs(100), "a batch from before the failure must not be proposed")
}

// A planner that returns nothing, and an encoder that panics, are
// failures of the cycle too.
func TestAudit3_REL3_Helicase_OddPlannerAnswers(t *testing.T) {
	w := &Worker{logger: log.NewNopLogger()}
	w.plan = func() (*guarded.Batch, error) { return nil, nil }
	w.safeCycle()
	require.Nil(t, w.RelayTxs(1))
}

// The address planned messages name is the one app.EncodeHelicaseTx
// gives them (app.HelicaseAddress; app/audit3 tests hold the two equal).
func TestAudit3_SignerIsTheHelicaseModuleAddress(t *testing.T) {
	require.Equal(t, authtypes.NewModuleAddress("helicase").String(), Signer())
}
