package jobcheck

import (
	"context"

	"github.com/whoyoujoshin/aether/jobs"
)

// Executor runs one check against a delivery. A non-nil error means the
// run could not be completed (pull failed, output overflow, docker
// itself failed); a finished check, including a timeout or a non-zero
// exit, is a Result with a nil error.
type Executor interface {
	Run(ctx context.Context, c jobs.Check, delivery []byte) (Result, error)
}
