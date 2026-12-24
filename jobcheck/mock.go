package jobcheck

import (
	"context"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
)

// Mock is an Executor for tests. If Handler is set it is called;
// otherwise a delivery containing "PASS" passes.
type Mock struct {
	Handler func(ctx context.Context, c jobs.Check, delivery []byte) (Result, error)
}

func (m Mock) Run(ctx context.Context, c jobs.Check, delivery []byte) (Result, error) {
	if m.Handler != nil {
		return m.Handler(ctx, c, delivery)
	}
	start := time.Now()
	ok := false
	for i := 0; i+4 <= len(delivery); i++ {
		if string(delivery[i:i+4]) == "PASS" {
			ok = true
			break
		}
	}
	out := []byte("mock\n")
	res := Result{
		Passed:      ok,
		OutputHash:  jobs.Hash(out),
		Output:      string(out),
		OutputBytes: len(out),
		Seconds:     time.Since(start).Seconds(),
	}
	if !ok {
		res.ExitCode = 1
	}
	return res, nil
}
