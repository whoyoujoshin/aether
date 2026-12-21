package arena

import (
	"context"

	"github.com/whoyoujoshin/aether/notary"
)

// Source is a live or demo indexer.
type Source interface {
	Mode() string
	Snapshot(ctx context.Context) ([]Match, error)
	Match(ctx context.Context, id string) (*Match, error)
	Tx(ctx context.Context, hash string) (*Tx, error)
	LookupNotary(ctx context.Context, hash, agent string) ([]notary.Receipt, error)
	TrustedNotary(addr string) bool
	ChainID() string
	DefaultArbiter() string
}

func (l *Live) ChainID() string        { return l.EP.ChainID }
func (l *Live) DefaultArbiter() string { return l.EP.ArbiterAddr }
