package jobcheck

import "time"

// Limits bound one check run. Zero values take the defaults below.
type Limits struct {
	// MaxOutputBytes is the most stdout plus stderr a run may produce.
	// Past it the container is killed and the run is an error (the
	// Arbiter then makes no ruling).
	MaxOutputBytes int
	// MaxDeliveryBytes is the longest delivery the runner accepts.
	MaxDeliveryBytes int
	// Memory is the container memory limit, e.g. "512m".
	Memory string
	// CPUs is the container CPU quota, e.g. "1".
	CPUs string
	// Pids is --pids-limit.
	Pids int
	// TmpBytes is the writable /tmp tmpfs size in bytes.
	TmpBytes int64
	// PullTimeout bounds pulling a pinned image.
	PullTimeout time.Duration
	// MaxSkew is how far a request's timestamp may be from the runner's clock.
	MaxSkew time.Duration
}

const (
	DefaultMaxOutputBytes   = 1 << 20 // 1 MiB of stdout+stderr
	DefaultMemory           = "512m"
	DefaultCPUs             = "1"
	DefaultPids             = 128
	DefaultTmpBytes         = 256 << 20 // 256 MiB, as docs/VERIFIED-WORK.md
	DefaultPullTimeout      = 5 * time.Minute
	DefaultMaxSkew          = 60 * time.Second
	DefaultMaxDeliveryBytes = 256 << 10 // jobs.MaxDeliveryBytes
	outputTail              = 4 << 10
)

func (l Limits) withDefaults() Limits {
	if l.MaxOutputBytes <= 0 {
		l.MaxOutputBytes = DefaultMaxOutputBytes
	}
	if l.MaxDeliveryBytes <= 0 {
		l.MaxDeliveryBytes = DefaultMaxDeliveryBytes
	}
	if l.Memory == "" {
		l.Memory = DefaultMemory
	}
	if l.CPUs == "" {
		l.CPUs = DefaultCPUs
	}
	if l.Pids <= 0 {
		l.Pids = DefaultPids
	}
	if l.TmpBytes <= 0 {
		l.TmpBytes = DefaultTmpBytes
	}
	if l.PullTimeout <= 0 {
		l.PullTimeout = DefaultPullTimeout
	}
	if l.MaxSkew <= 0 {
		l.MaxSkew = DefaultMaxSkew
	}
	return l
}
