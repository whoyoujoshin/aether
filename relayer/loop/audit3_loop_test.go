package loop

import (
	"errors"
	"github.com/whoyoujoshin/aether/relayer/guarded"
	"testing"
	"time"

	"github.com/whoyoujoshin/aether/relayer"
)

// REL-3. A panic in a cycle is that cycle's error; the loop goes on.
func TestAudit3_REL3_APanickingCycleIsAnError(t *testing.T) {
	rep, _, err := safely(func() (*guarded.Report, time.Time, error) { panic("a node's answer") })
	if err == nil || rep != nil {
		t.Fatalf("rep=%v err=%v", rep, err)
	}
}

// REL-2/REL-4. What a cycle sent counts even when the cycle ends in an
// error, and a low balance makes the health check fail.
func TestAudit3_HealthShowsSkippedAndBalance(t *testing.T) {
	st := &Status{}
	rep := &guarded.Report{
		Batch:      &guarded.Batch{},
		Sent:       relayer.PlanResult{Update: true, Packets: 2},
		Skipped:    []guarded.Skipped{{Item: guarded.Item{Kind: guarded.KindPacket, Port: "transfer", Channel: "channel-0", Sequence: 7}, Reason: "refused"}},
		Balance:    "5uosmo",
		LowBalance: true,
	}
	st.Record(rep, time.Now().Add(48*time.Hour), errors.New("one message failed"))
	h := st.Snapshot()
	if h.Relayed.Packets != 2 || h.Relayed.Updates != 1 {
		t.Fatalf("what was sent before the error isn't counted: %+v", h)
	}
	if len(h.Skipped) != 1 || h.Balance != "5uosmo" || !h.LowBalance {
		t.Fatalf("%+v", h)
	}
	st.Record(rep, time.Now().Add(48*time.Hour), nil)
	if _, err := Assess(st.Snapshot(), time.Now(), time.Minute, time.Hour); err == nil {
		t.Fatal("a balance down to the reserve should fail the health check")
	}
}
